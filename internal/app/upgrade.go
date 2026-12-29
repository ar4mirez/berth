package app

import (
	"context"
	"errors"
	"fmt"
	"path"
	"runtime"
	"strings"

	"github.com/ar4mirez/berth/internal/assets"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/ops"
	"github.com/ar4mirez/berth/internal/upgrade"
	"github.com/ar4mirez/berth/internal/version"
)

// Upgrader is what `berth upgrade` needs; tests replace it.
type Upgrader struct {
	Client   *upgrade.Client
	Verifier upgrade.Verifier
}

// Upgrade is `berth upgrade [--version vX.Y.Z] | --rollback` (#42): install a verified release next
// to the current one (~/.local/opt/berth/<version>/berth) and move the berth link to it, or move
// the link back. It never restarts a container: a new image reaches each org at its next restart.
func (a *App) Upgrade(ctx context.Context, args []string) error {
	want, rollback := "", false
	for i := 0; i < len(args); i++ {
		switch x := args[i]; x {
		case "--version":
			if i+1 >= len(args) {
				return errors.New("--version needs a value (vX.Y.Z)")
			}
			i++
			want = nth(args, i)
			if !strings.HasPrefix(want, "v") {
				want = "v" + want
			}
		case "--rollback":
			rollback = true
		default:
			return fmt.Errorf("usage: %s upgrade [--version vX.Y.Z] | --rollback", Tool)
		}
	}
	if err := a.State.Writable("upgrade berth"); err != nil {
		return err
	}
	if a.Self == "" {
		return fmt.Errorf("can't tell where the %s binary is", Tool)
	}
	if pm, how := PackageManager(a.Self); pm != "" {
		return fmt.Errorf("%s was installed by %s (%s): %s", Tool, pm, a.Self, how)
	}
	opt := a.optDir()
	prevFile := path.Join(opt, ".previous")
	if rollback {
		b, err := a.Host.FS.ReadFile(prevFile)
		prev := strings.TrimSpace(string(b))
		if err != nil || prev == "" || !a.isFile(prev) {
			return fmt.Errorf("no previous version recorded in %s", prevFile)
		}
		if err := a.linkBinary(ctx, prev); err != nil {
			return err
		}
		if err := a.Host.FS.WriteFile(prevFile, []byte(a.Self+"\n"), 0o644); err != nil {
			return err
		}
		sayf(a.Stdout, "Rolled back to %s. Nothing was restarted.\n", prev)
		return nil
	}
	if a.Upgrader == nil || a.Upgrader.Verifier == nil {
		return errors.New("upgrade isn't available in this build")
	}
	rel, err := a.Upgrader.Client.Get(ctx, want)
	if err != nil {
		return err
	}
	cur := "v" + strings.TrimPrefix(version.Version, "v")
	if rel.Tag == cur {
		sayf(a.Stdout, "%s is already at %s.\n", Tool, rel.Tag)
		return nil
	}
	sayf(a.Stdout, "Fetching %s (%s/%s), verifying its signature and checksum…\n", rel.Tag, runtime.GOOS, runtime.GOARCH)
	bin, err := upgrade.Fetch(ctx, a.Upgrader.Client, a.Upgrader.Verifier, rel, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	dir := path.Join(opt, strings.TrimPrefix(rel.Tag, "v"))
	dst := path.Join(dir, Tool)
	if err := a.Host.FS.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := a.Host.FS.WriteFile(tmp, bin, 0o755); err != nil {
		return err
	}
	if err := a.Host.FS.Chmod(tmp, 0o755); err != nil {
		return err
	}
	// It must run, and be the version it claims, before anything points at it.
	out, err := a.capture(ctx, false, tmp, "--version")
	if err != nil || !strings.Contains(out, " "+strings.TrimPrefix(rel.Tag, "v")+" ") {
		_ = a.Host.FS.Remove(tmp)
		return fmt.Errorf("the new binary doesn't run as %s (%q); nothing was changed", rel.Tag, out)
	}
	if err := a.Host.FS.Rename(tmp, dst); err != nil {
		return err
	}
	if err := a.Host.FS.WriteFile(prevFile, []byte(a.Self+"\n"), 0o644); err != nil {
		return err
	}
	if err := a.linkBinary(ctx, dst); err != nil {
		return err
	}
	sayf(a.Stdout, "Upgraded to %s (%s). The previous version stays; undo with: %s upgrade --rollback\n", rel.Tag, dst, Tool)
	a.imageNote(ctx, dst)
	return nil
}

// moveToMise is how a Homebrew install gets newer releases: the cask stays at 0.18.0. The order
// matters: mise's berth is there, and checked, before Homebrew's goes. Uninstalling the cask removes
// only the binary, the man page and the completions, never the state root or ~/.config/berth. The
// service and the backup schedule run berth by path, so they move first, to the path mise keeps
// pointing at the newest version (the one on PATH may name a version, which mise upgrade removes).
// docs/getting-started.md has the same steps.
const moveToMise = `the Homebrew cask stays at 0.18.0 and gets no new releases. Move to mise, in this order; your orgs and configuration stay as they are:
  1. With mise installed and active in your shell (https://mise.jdx.dev/getting-started.html):
       mise use -g github:ar4mirez/berth
  2. In a new shell, check that this lists a berth under mise; if it doesn't, stop here:
       which -a berth
  3. Only if you use berth's service or its nightly backups, set them again, with the options you gave before:
       ~/.local/share/mise/installs/github-ar4mirez-berth/latest/berth system service install
       ~/.local/share/mise/installs/github-ar4mirez-berth/latest/berth backup schedule on
  4. Remove Homebrew's:
       brew uninstall --cask berth`

// PackageManager names the package manager that owns a berth binary at self (symlinks resolved),
// and how to get a newer release; "" when berth installed itself (install.sh, berth install/upgrade).
// berth upgrade leaves a package manager's install alone (#60).
func PackageManager(self string) (name, how string) {
	switch {
	case strings.Contains(self, "/Caskroom/") || strings.Contains(self, "/Cellar/") || strings.Contains(self, "/homebrew/") || strings.Contains(self, "/linuxbrew/"):
		return "Homebrew", moveToMise
	case strings.Contains(self, "/mise/installs/"):
		return "mise", "upgrade it there: mise upgrade github:ar4mirez/berth (from the deprecated ubi: backend, switch once: mise unuse -g ubi:ar4mirez/berth && mise use -g github:ar4mirez/berth)"
	case strings.HasPrefix(self, "/usr/bin/") || strings.HasPrefix(self, "/usr/sbin/"):
		return "your system's package manager", "upgrade it there: apt install berth or dnf upgrade berth with berth's repository, else the release's .deb, .rpm or .pkg.tar.zst, or the AUR (docs: getting started)"
	}
	return "", ""
}

// optDir is where versions live: the parent of the current binary's version directory when it's
// installed that way (…/opt/berth/<version>/berth), else ~/.local/opt/berth.
func (a *App) optDir() string {
	if d := path.Dir(path.Dir(a.Self)); path.Base(path.Dir(d)) == "opt" && path.Base(d) == Tool {
		return d
	}
	return a.Getenv("HOME") + "/.local/opt/" + Tool
}

// linkBinary points the berth link at bin, by running that binary's own `install` (so the shell
// completion matches it), into the directory berth was run from when that's a link.
func (a *App) linkBinary(ctx context.Context, bin string) error {
	args := []string{bin, "install"}
	if a.Invoked != "" && a.Invoked != a.Self {
		if fi, err := a.Host.FS.Stat(a.Invoked); err == nil && !fi.IsDir() {
			args = append(args, path.Dir(a.Invoked))
		}
	}
	return a.Host.Exec.Run(ctx, host.Cmd{Args: args, Stdout: a.Stdout, Stderr: a.Stderr})
}

// imageNote says whether the new version changes the container image, which reaches each org only
// at its next restart (docs/image-update.md).
func (a *App) imageNote(ctx context.Context, bin string) {
	set, err := assets.Embedded(a.State.Home.Path)
	if err != nil {
		return
	}
	next, err := a.capture(ctx, true, bin, "image-tag")
	switch {
	case err != nil || next == "":
		sayf(a.Stdout, "Your orgs keep running on their current image; if this version changes it, each org picks it up at its next restart (docs/image-update.md).\n")
	case next == set.Tag:
		sayf(a.Stdout, "The container image is unchanged (%s).\n", next)
	default:
		sayf(a.Stdout, "The container image changes (%s -> %s). Nothing was restarted: each org picks it up at its next restart; get it ready first with: %s pull (or %s build). See docs/image-update.md.\n", set.Tag, next, Tool, Tool)
	}
}

// ImageTag is the hidden `berth image-tag`: the image tag this berth uses, for `upgrade`'s note.
func (a *App) ImageTag() error {
	img, err := ops.GetImage(a)
	if err != nil {
		return err
	}
	if a.Output == OutputJSON {
		return a.writeJSON(img)
	}
	fmt.Fprintln(a.Stdout, img.Tag)
	return nil
}

// Superseded is the version the berth link now runs, when that isn't this process's own: a
// long-running berth (mcp, serve, ui, tui) started before `berth upgrade` moved the link, so what
// it recreates would run on its own, older image (#186). "" when they're the same, or when the
// link can't be run to ask. It asks the link even when that is Self: where os.Executable keeps the
// symlink (macOS), Self is the link too, and no longer the binary this process runs.
func (a *App) Superseded(ctx context.Context) string {
	if a.Invoked == "" {
		return ""
	}
	out, err := a.capture(ctx, true, a.Invoked, "--version")
	if err != nil || out == "" || strings.Contains(out, " "+version.String()) {
		return ""
	}
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(strings.TrimPrefix(strings.TrimPrefix(line, Tool+" "), "version "))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// ContainerImage is the image org o's container runs: `docker inspect -f '{{.Config.Image}}'
// claude-<org>`. "" when there is no container.
func (a *App) ContainerImage(ctx context.Context, o string) string {
	img, err := a.capture(ctx, true, "docker", "inspect", "-f", "{{.Config.Image}}", "claude-"+o)
	if err != nil {
		return ""
	}
	return img
}
