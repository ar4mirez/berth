package app

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/ar4mirez/berth/internal/ops"
	"github.com/ar4mirez/berth/internal/repopolicy"
)

// Managed checkouts (internal/repopolicy/checkouts.go; berth-only): `repo checkouts <org>`.

// checkoutWrites are the checkouts subcommands that change the list.
var checkoutWrites = map[string]bool{"add": true, "rm": true, "remove": true}

// repoCheckouts is `berth repo checkouts <org> [ls | add <prefix> <repo> <relay> <socket dir> | rm <prefix>]`.
func (a *App) repoCheckouts(ctx context.Context, o string, args []string) error {
	sub := "ls"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	usage := fmt.Errorf("usage: %s repo checkouts <org> [ls | add <prefix> <owner/repo> <relay program> <socket dir> | rm <prefix>]", Tool)
	for _, x := range args {
		if strings.HasPrefix(x, "-") {
			return fmt.Errorf("unknown flag %s", x)
		}
	}
	switch {
	case (sub == "ls" || sub == "list") && len(args) == 0:
		return a.checkoutLs(o)
	case sub == "add" && len(args) == 4:
		return a.checkoutAdd(ctx, o, args[0], args[1], args[2], args[3])
	case (sub == "rm" || sub == "remove") && len(args) == 1:
		return a.checkoutRm(ctx, o, args[0])
	}
	return usage
}

func (a *App) checkoutLs(o string) error {
	c, err := ops.GetCheckouts(a, o)
	if err != nil {
		return err
	}
	if a.Output == OutputJSON {
		return a.writeJSON(c)
	}
	if len(c.Checkouts) == 0 {
		sayf(a.Stdout, "(no managed checkouts; add one: %s repo checkouts %s add <prefix> <owner/repo> <relay program> %s/<name>)\n", Tool, o, ops.MountsRoot)
		return nil
	}
	sayf(a.Stdout, "%-24s %-32s %s\n", "PREFIX", "REPO", "RELAY")
	for _, x := range c.Checkouts {
		sayf(a.Stdout, "%-24s %-32s %s git-relay %s/\n", x.Prefix, x.Repo, x.Relay, x.SocketDir)
		if !x.Active {
			sayf(a.Stdout, "  allows nothing: %[3]s isn't registered (%[1]s repo add %[2]s %[3]s --no-clone)\n", Tool, o, x.Repo)
		}
	}
	return nil
}

// rewriteCheckouts writes checkouts.txt without the lines for prefix, then line ("" for none),
// keeping every other line. It says whether a line for prefix was there. The caller holds the lock.
func (a *App) rewriteCheckouts(o, prefix, line string) (bool, error) {
	f := ops.CheckoutsFile(a, o)
	b, err := a.Host.FS.ReadFile(f)
	if err != nil {
		if a.isFile(f) {
			return false, err
		}
		b = []byte("# Checkouts an orchestrator may make in the '" + o + "' container. Managed with: " + Tool + " repo checkouts " + o + " add|rm ...\n" +
			"# <dir prefix under /workspace>  <registered repo>  <relay program>  <relay socket dir>\n")
	}
	found := false
	var out []byte
	for _, l := range fileLines(b) {
		if awkField1(strings.TrimSuffix(l, "\r")) == prefix {
			found = true
			continue
		}
		out = append(out, l+"\n"...)
	}
	if line != "" {
		out = append(out, line+"\n"...)
	} else if !found {
		return false, nil
	}
	return found, a.Host.FS.WriteFileAtomic(f, out, 0o644)
}

func (a *App) checkoutAdd(ctx context.Context, o, prefix, spec, program, socketDir string) error {
	canon := repopolicy.Canon(spec, "")
	switch {
	case !repopolicy.ValidPrefix(prefix):
		return ops.Usage("prefix %q: letters, digits, dot, underscore and dash, starting with a letter or digit and ending with '-' (as in runner-1a2b3c-)", prefix)
	case canon == "":
		return ops.Usage("can't parse repo '%s'", spec)
	case !repopolicy.ValidProgram(program):
		return ops.Usage("relay %q: the program's absolute path in the container, written plainly, with no space, %% or quote, and not under /workspace or /tmp", program)
	case !repopolicy.ValidSocketDir(socketDir):
		return ops.Usage("socket dir %q: the directory of the relay's sockets, under %s/ (as in %s/runner)", socketDir, ops.MountsRoot, ops.MountsRoot)
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if !repopolicy.Allowed(a.readEntries(a.reposFile(o)), canon) {
		return &ops.Error{Kind: ops.KindState, Code: 1,
			Msg:  fmt.Sprintf("%s isn't a registered repo of %s: a checkout is of one the org may already use", canon, o),
			Hint: fmt.Sprintf("run: %s repo add %s %s --no-clone", Tool, o, canon)}
	}
	mounts, err := ops.ReadMounts(a, o)
	if err != nil {
		return err
	}
	mounted := false
	for _, m := range mounts {
		if _, dir := m.Binding(); socketDir == dir || strings.HasPrefix(socketDir, dir+"/") {
			mounted = true
		}
	}
	if !mounted {
		return &ops.Error{Kind: ops.KindState, Code: 1,
			Msg:  fmt.Sprintf("socket dir %s isn't in one of %s's socket mounts", socketDir, o),
			Hint: fmt.Sprintf("run: %s mount %s add <name> <socket> %s", Tool, o, path.Join(socketDir, "<socket's name>"))}
	}
	if data, err := a.Host.FS.ReadFile(ops.CheckoutsFile(a, o)); err == nil {
		for _, c := range repopolicy.Checkouts(data) {
			if c.Prefix != prefix && (strings.HasPrefix(c.Prefix, prefix) || strings.HasPrefix(prefix, c.Prefix)) {
				return ops.Usage("prefix %q overlaps %q (%s): a folder is a checkout of one repo", prefix, c.Prefix, c.Repo)
			}
		}
	}
	replaced, err := a.rewriteCheckouts(o, prefix, strings.Join([]string{prefix, canon, program, socketDir}, " "))
	if err != nil {
		return err
	}
	verb := "Registered"
	if replaced {
		verb = "Updated"
	}
	sayf(a.Stdout, "%s /workspace/%s* as checkouts of %s, with the relay ext::%s git-relay %s/<socket> %%S\n", verb, prefix, canon, program, socketDir)
	sayf(a.Stdout, "Nothing was restarted. A running org applies it within 30s, if its container's image has managed checkouts.\n")
	return nil
}

func (a *App) checkoutRm(ctx context.Context, o, prefix string) error {
	unlock, err := a.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	found := false
	if a.isFile(ops.CheckoutsFile(a, o)) {
		if found, err = a.rewriteCheckouts(o, prefix, ""); err != nil {
			return err
		}
	}
	if !found {
		return &ops.Error{Kind: ops.KindNotFound, Code: 1, Msg: fmt.Sprintf("%s has no managed checkouts %q", o, prefix),
			Hint: "run: " + Tool + " repo checkouts " + o + " ls"}
	}
	unlock()
	sayf(a.Stdout, "Removed the managed checkouts /workspace/%s*\n", prefix)
	if a.running(ctx, o) {
		sayf(a.Stdout, "Their folders are no longer allowed: the workspace sweep moves them to orgs/%s/quarantine/ (within 30s, under enforce).\n", o)
	}
	return nil
}

// managedCheckout reports whether the workspace entry name is a managed checkout of the org's: a
// real folder (not a symlink, as repo_sweep requires) whose name a bound prefix allows.
func (a *App) managedCheckout(o string, repos []repopolicy.Entry, name string) bool {
	data, err := a.Host.FS.ReadFile(ops.CheckoutsFile(a, o))
	return err == nil && repopolicy.ManagedDir(repos, repopolicy.Checkouts(data), name) &&
		a.RealDir(path.Join(a.Orgs.Dir, o, "workspace", name))
}

// noteUnboundCheckouts says which managed checkouts allow nothing since the registry went from
// before to after.
func (a *App) noteUnboundCheckouts(o string, before, after []repopolicy.Entry) {
	data, err := a.Host.FS.ReadFile(ops.CheckoutsFile(a, o))
	if err != nil {
		return
	}
	for _, c := range repopolicy.Checkouts(data) {
		if repopolicy.Allowed(before, c.Repo) && !repopolicy.Allowed(after, c.Repo) {
			sayf(a.Stdout, "The managed checkouts /workspace/%s* are of %s, which isn't registered: they are no longer allowed.\n", c.Prefix, c.Repo)
		}
	}
}
