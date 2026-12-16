package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/ar4mirez/berth/internal/assets"
	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/ops"
)

// composeAssets picks the compose.yml (and image) berth runs with:
//   - normally, its own embedded copy, written to <state>/berth/ first if needed (BERTH_IMAGE_DIR
//     overrides the image dir);
//   - under --read-only, where nothing may be written: that copy if it's already there, else the state
//     root's compose.yml (a ccenv checkout's own), else the copy's path anyway (compose will say it's
//     missing).
//
// berth reports whether the set is berth's own, which is when the CLAUDE_ENV_IMAGE* variables apply.
func (a *App) composeAssets() (assets.Set, bool, error) {
	root := a.State.Home.Path
	if a.State.ReadOnly {
		set, err := assets.Embedded(root)
		if err != nil || assets.Materialized(a.Host.FS, root) {
			return set, err == nil, err
		}
		if legacy := path.Join(root, "compose.yml"); a.isFile(legacy) {
			return assets.Set{Compose: legacy}, false, nil
		}
		return set, true, nil
	}
	set, err := assets.Materialize(a.Host.FS, root)
	if err != nil {
		return assets.Set{}, false, err
	}
	if dir := a.Getenv("BERTH_IMAGE_DIR"); dir != "" {
		if set, err = assets.Override(a.Host.FS, set, dir); err != nil {
			return assets.Set{}, false, err
		}
	}
	return set, true, nil
}

// rootlessPodman reports whether a's host runs a rootless Podman (#57): its orgs then run with
// --userns=keep-id. Asked once per App.
func (a *App) rootlessPodman(ctx context.Context) bool {
	return a.Host.Rootless(ctx)
}

// compose is ccenv's compose(): create the bind-mount sources Docker would otherwise create
// root-owned (home-config, quarantine: 0700), then run `docker compose -f <compose.yml> --env-file
// <org.env> args...` with BIND_ADDR, ORG, ORG_DIR, HOST_UID and HOST_GID set, on berth's stdio.
//
// Under --read-only the directories are not created. Only `up` needs them to exist, and up doesn't
// run under --read-only.
func (a *App) compose(ctx context.Context, o string, args ...string) error {
	dir := path.Join(a.Orgs.Dir, o)
	if !a.State.ReadOnly {
		for _, sub := range []string{"home-config", "quarantine"} {
			p := path.Join(dir, sub)
			if a.isDir(p) {
				continue
			}
			if err := a.Host.FS.MkdirAll(p, 0o700); err != nil {
				return err
			}
			if err := a.Host.FS.Chmod(p, 0o700); err != nil {
				return err
			}
		}
	}
	set, own, err := a.composeAssets()
	if err != nil {
		return err
	}
	// Evaluated in ccenv's order: BIND_ADDR="$(resolve_bind)" first, then HOST_UID/HOST_GID.
	bind := a.bindOrWarn(ctx, o)
	uid, _ := a.capture(ctx, false, "id", "-u")
	gid, _ := a.capture(ctx, false, "id", "-g")
	env := []string{"BIND_ADDR=" + bind, "ORG=" + o, "ORG_DIR=" + dir, "HOST_UID=" + uid, "HOST_GID=" + gid}
	if a.rootlessPodman(ctx) {
		env = append(env, "BERTH_USERNS=keep-id", "BERTH_USER=0:0")
	}
	if len(args) > 0 && args[0] == "up" {
		if n, capped := a.cappedCPUs(ctx, o); capped {
			env = append(env, "CPUS="+n) // compose takes its environment over the env file
		}
	}
	if own {
		// An org that lists system packages runs on its own image, built on berth's (#106). It is
		// built here when the org starts and it isn't there yet (the list changed, or berth's image
		// did); any other compose command only needs its name.
		img, err := a.orgImage(ctx, o, set, !a.State.ReadOnly && len(args) > 0 && args[0] == "up", false)
		if err != nil {
			return err
		}
		repo, tag, _ := strings.Cut(img.tag, ":")
		env = append(env, "CLAUDE_ENV_IMAGE="+repo, "IMAGE_TAG="+tag, "CLAUDE_ENV_IMAGE_DIR="+img.dir)
	}
	// compose.mediated.yml for an org with mediated credentials: an up takes only a mode that is one
	// of the two; anything else only needs to find the container.
	composeFile := set.Compose
	up := len(args) > 0 && args[0] == "up"
	mode, err := ops.CredentialsMode(a, o)
	if err != nil && up {
		return err
	}
	if mode == ops.CredentialsMediated {
		if !own {
			if up {
				return errors.New("mediated credentials need berth's own compose files")
			}
		} else {
			envFile, err := a.mediatedEnvFile(o, up)
			if err != nil {
				return err
			}
			composeFile = set.Mediated
			env = append(env, contract.CredentialsVar+"="+ops.CredentialsMediated, "BERTH_ENV_FILE="+envFile)
		}
	}
	files := []string{"-f", composeFile}
	mounts, menv, err := a.socketMounts(ctx, o, len(args) > 0 && args[0] == "up")
	if err != nil {
		return err
	}
	if mounts != "" {
		files = append(files, "-f", mounts)
		env = append(env, menv...)
	}
	argv := append(append([]string{"docker", "compose"}, files...), append([]string{"--env-file", a.Orgs.EnvPath(o)}, args...)...)
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	// An org in mirror mode has the package mirror attached to its network (mirror.go).
	return a.withMirror(ctx, o, verb, func() error {
		return a.Host.Exec.Run(ctx, host.Cmd{
			Args:   argv,
			Env:    env,
			Stdin:  a.Stdin,
			Stdout: a.Stdout,
			Stderr: a.Stderr,
		})
	})
}

// Logs is `ccenv logs <org>`: compose logs -f, ending with docker's exit code.
func (a *App) Logs(ctx context.Context, o string) error {
	if err := a.needOrg(o); err != nil {
		return err
	}
	return a.compose(ctx, o, "logs", "-f")
}

// umask is the host's umask (`sh -c umask`), for files ccenv creates with a shell redirection
// (mode 0666 &^ umask). Read once per invocation.
func (a *App) umask(ctx context.Context) fs.FileMode {
	if a.umaskVal != nil {
		return *a.umaskVal
	}
	m := fs.FileMode(0o022)
	if out, err := a.capture(ctx, true, "sh", "-c", "umask"); err == nil {
		if n, err := strconv.ParseUint(strings.TrimSpace(out), 8, 32); err == nil {
			m = fs.FileMode(n) & 0o777
		}
	}
	a.umaskVal = &m
	return m
}

// writeNew is `cmd > f` for a file that doesn't exist yet: created with 0666 &^ umask.
func (a *App) writeNew(ctx context.Context, p string, data []byte) error {
	if err := a.Host.FS.WriteFile(p, data, 0o666&^a.umask(ctx)); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}
