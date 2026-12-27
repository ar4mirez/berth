package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/host"
	"github.com/ar4mirez/berth/internal/ops"
)

// firewallTemplate is ccenv's write_firewall_template.
func firewallTemplate(o string) string { return ops.FirewallTemplate(o) }

// fwWrites are the fw subcommands that change what the org may reach (or open an editor on it).
var fwWrites = map[string]bool{"allow": true, "add": true, "deny": true, "remove": true, "rm": true,
	"on": true, "off": true, "edit": true, "reload": true, "narrow": true, "unnarrow": true, "answer": true}

// FwPresets is the preset list ccenv's completion offers for `fw <org> allow`.
var FwPresets = []string{"@mise", "@python", "@node", "@go", "@rust", "@ruby", "@docker", "@gitlab", "@bitbucket", "@aws", "@gcp", "@azure", "@debian"}

// Fw is `ccenv fw <org> [sub] [entries...]`. The writing subcommands need MANAGER=berth and are
// refused under --read-only; show, presets and test read. narrow and unnarrow are berth's own: they
// set and clear a temporary list in the running container, and leave firewall.txt alone. mirror, also
// berth's own, is the org's mirror mode (mirror.go).
func (a *App) Fw(ctx context.Context, o string, args []string) error {
	sub := "show"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	// mirror saves a setting for the next start; it doesn't touch firewall.txt, which it only reads.
	if sub == "mirror" {
		if err := a.needOrg(o); err != nil {
			return err
		}
		content, err := a.Host.FS.ReadFile(path.Join(a.Orgs.Dir, o, "config", "firewall.txt"))
		if err != nil {
			content = []byte(firewallTemplate(o))
		}
		return a.fwMirror(ctx, o, content, args)
	}
	if fwWrites[sub] {
		if err := a.writable(o, "change "+o+"'s firewall"); err != nil {
			return err
		}
	} else if err := a.needOrg(o); err != nil {
		return err
	}
	// Widening the firewall is the owner's: a caller that may not (Requesting) asks instead.
	if fwWrites[sub] && requesting(ctx) {
		switch sub {
		case "answer":
			return fwOwnerOnly(o, "answering an ask")
		case "edit":
			return fwOwnerOnly(o, "editing the allowlist")
		case "narrow", "unnarrow":
			return fwOwnerOnly(o, sub)
		}
	}
	// allow/deny/on/off/answer edit firewall.txt under the state root's lock, released before the
	// rules are applied in the container. edit doesn't lock: it waits on a person in an editor.
	unlock := func() {}
	switch sub {
	case "allow", "add", "deny", "remove", "rm", "on", "off", "answer":
		u, err := a.lock(ctx)
		if err != nil {
			return err
		}
		unlock = u
	}
	defer unlock()
	// ccenv writes the template before looking at the subcommand, whatever it is. Under --read-only
	// berth uses the template without writing it.
	f := path.Join(a.Orgs.Dir, o, "config", "firewall.txt")
	content, err := a.Host.FS.ReadFile(f)
	if err != nil {
		content = []byte(firewallTemplate(o))
		if !a.State.ReadOnly {
			if err := a.writeNew(ctx, f, content); err != nil {
				return err
			}
		}
	}
	switch sub {
	case "show":
		out, err := ops.GetFirewallEntries(a, o)
		if err != nil {
			return err
		}
		if a.Output == OutputJSON {
			// The same data as the text, but no entries isn't an error here, just an empty list.
			out.Live, _ = ops.FirewallLive(ctx, a, o)
			out.Narrow = ops.GetFirewallNarrow(ctx, a, o, out.Live)
			return a.writeJSON(out)
		}
		fmt.Fprintln(a.Stdout, f)
		// grep -vE '^\s*(#|$)' "$f" | sed 's/^/  /': under pipefail and set -e, a file with no
		// entries (grep selects nothing, exit 1) ends the command here with exit 1.
		for _, l := range out.Entries {
			fmt.Fprintln(a.Stdout, "  "+l)
		}
		if len(out.Entries) == 0 {
			return &Exit{Code: 1}
		}
		live, text := ops.FirewallLive(ctx, a, o)
		if live != nil {
			fmt.Fprintln(a.Stdout, "live: "+text)
			a.showNarrow(o, ops.GetFirewallNarrow(ctx, a, o, live))
		} else if h := ops.ReadHeld(a, o); h != nil {
			sayf(a.Stdout, "narrowing held by %s: applies when the org starts, unless lifted: %s fw %s unnarrow\n", h.By(), Tool, o)
		}
		a.showAsks(ctx, o, live)
		return nil
	case "allow", "add":
		if len(args) == 0 {
			return fmt.Errorf("usage: %s fw %s allow <domain|ip|cidr|@preset>...", Tool, o) //nolint:staticcheck // ccenv's exact usage text
		}
		if err := fwEntries(args); err != nil {
			return err
		}
		var ask []string
		for _, e := range args {
			if hasLine(content, e) {
				fmt.Fprintln(a.Stdout, "already allowed: "+e)
				continue
			}
			if requesting(ctx) {
				ask = append(ask, e)
				continue
			}
			content = append(content, e+"\n"...) // echo "$e" >> "$f": no newline added before it
			if err := a.Host.FS.WriteFile(f, content, 0o644); err != nil {
				return err
			}
			fmt.Fprintln(a.Stdout, "allowed: "+e)
		}
		if !requesting(ctx) {
			for _, e := range args {
				if err := a.fwForget(ctx, o, e, true); err != nil {
					return err
				}
			}
		}
		if len(ask) > 0 {
			return a.fwRequest(ctx, o, ask)
		}
		unlock()
		return a.fwApply(ctx, o)
	case "deny", "remove", "rm":
		if len(args) == 0 {
			return fmt.Errorf("usage: %s fw %s deny <entry>...", Tool, o) //nolint:staticcheck // ccenv's exact usage text
		}
		if requesting(ctx) {
			for _, e := range args {
				// Removing these lines can widen: "mode on" over an earlier "mode off", or the
				// provider, whose absence allows Anthropic's hosts.
				if f := strings.Fields(e); len(f) > 0 && (f[0] == "mode" || f[0] == "provider") {
					return fwOwnerOnly(o, "removing a '"+f[0]+"' line")
				}
			}
		}
		for _, e := range args {
			once, err := a.fwDropOnce(ctx, o, e)
			if err != nil {
				return err
			}
			if once {
				fmt.Fprintln(a.Stdout, "removed (was allowed once): "+e)
				if !hasLine(content, e) {
					continue
				}
			}
			if !hasLine(content, e) {
				fmt.Fprintln(a.Stdout, "not in list: "+e)
				continue
			}
			var kept []byte
			for _, l := range fileLines(content) {
				if l != e {
					kept = append(kept, l+"\n"...)
				}
			}
			// grep -vxF "$e" "$f" > "$tmp" selects nothing when e is all that's left: grep exits 1
			// and set -e ends the command, with the file unchanged.
			if len(kept) == 0 {
				return &Exit{Code: 1}
			}
			content = kept
			if err := a.Host.FS.WriteFile(f, content, 0o644); err != nil {
				return err
			}
			if err := a.fwForget(ctx, o, e, false); err != nil {
				return err
			}
			fmt.Fprintln(a.Stdout, "removed: "+e)
		}
		unlock()
		return a.fwApply(ctx, o)
	case "on", "off":
		if sub == "off" && requesting(ctx) && ops.FirewallMode(content) != "off" {
			return a.fwRequest(ctx, o, []string{ops.AskModeOff})
		}
		if sub == "on" {
			// Turning it on ends an "off, once" too: it would otherwise stay off until that expires.
			if _, err := a.fwDropOnce(ctx, o, ops.AskModeOff); err != nil {
				return err
			}
		}
		// grep -vE '^\s*mode\s+(on|off)\s*$' "$f" > "$tmp" || true; echo "mode $sub" >> "$tmp"; cat "$tmp" > "$f"
		var kept []byte
		for _, l := range fileLines(content) {
			if !modeLine.MatchString(l) {
				kept = append(kept, l+"\n"...)
			}
		}
		if err := a.Host.FS.WriteFile(f, append(kept, "mode "+sub+"\n"...), 0o644); err != nil {
			return err
		}
		if !requesting(ctx) {
			if err := a.fwForget(ctx, o, ops.AskModeOff, false); err != nil {
				return err
			}
		}
		unlock()
		return a.fwApply(ctx, o)
	case "narrow":
		if len(args) == 0 {
			return fmt.Errorf("usage: %s fw %s narrow <domain|ip|cidr|@preset|@provider>...", Tool, o) //nolint:staticcheck // as the other fw usage lines
		}
		if err := fwEntries(args); err != nil {
			return err
		}
		return a.fwNarrow(ctx, o, args)
	case "unnarrow":
		if len(args) > 0 {
			return fmt.Errorf("usage: %s fw %s unnarrow", Tool, o)
		}
		return a.fwUnnarrow(ctx, o)
	case "asks":
		return a.fwAsks(ctx, o, args)
	case "answer":
		if len(args) != 2 || !slices.Contains(ops.AskAnswers, args[1]) {
			return ops.Usage("usage: %s fw %s answer <id> once|always|deny", Tool, o)
		}
		return a.fwAnswer(ctx, o, f, content, args[0], args[1], unlock)
	case "edit":
		editor := a.Getenv("EDITOR")
		if editor == "" {
			editor = "vi"
		}
		if err := a.Host.Exec.Run(ctx, host.Cmd{Args: []string{editor, f}, TTY: true, Stdin: a.Stdin, Stdout: a.Stdout, Stderr: a.Stderr}); err != nil {
			return err
		}
		unlock()
		return a.fwApply(ctx, o)
	case "reload":
		unlock()
		return a.fwApply(ctx, o)
	case "test":
		res, err := ops.TestFirewall(ctx, a, o, args)
		if err != nil {
			return err
		}
		if a.Output == OutputJSON {
			return a.writeJSON(res)
		}
		for _, r := range res.Results {
			if r.Allowed {
				fmt.Fprintln(a.Stdout, "ALLOWED  "+r.URL)
			} else {
				fmt.Fprintln(a.Stdout, "blocked  "+r.URL)
			}
		}
		return nil
	case "presets":
		// The list is printed as the image gives it, and a failing docker ends with its exit code.
		pre, err := ops.GetFirewallPresets(ctx, a, o)
		if a.Output == OutputJSON {
			if err != nil {
				return err
			}
			return a.writeJSON(pre)
		}
		fmt.Fprint(a.Stdout, pre.Raw)
		return err
	}
	return fmt.Errorf("usage: %s fw <org> [show|allow|deny|on|off|edit|reload|presets|test]", Tool)
}

// fwApply is fw_apply: apply the list live if the container runs, else say when it will.
func (a *App) fwApply(ctx context.Context, o string) error {
	if a.running(ctx, o) {
		return a.passthrough(ctx, false, "docker", "exec", "claude-"+o, contract.FirewallScript, "apply")
	}
	sayf(a.Stdout, "(saved; applies on: %s up %s)\n", Tool, o)
	return nil
}

// fwEntries turns what was typed into the entries as the firewall takes them, in place, and refuses
// the lot if one of them can't be used.
func fwEntries(args []string) error {
	for i, e := range args {
		// e="${e#*://}"; e="${e%%/*}"; e="${e%%:*}": https://x.com:443/path -> x.com
		if _, after, ok := strings.Cut(e, "://"); ok {
			e = after
		}
		// berth keeps an IPv4 range's mask (10.0.0.0/8): ccenv cut it, allowing only the first
		// address (PARITY.md).
		if !ipv4CIDR.MatchString(e) {
			e, _, _ = strings.Cut(e, "/")
			e, _, _ = strings.Cut(e, ":")
		}
		// Nothing is written unless every entry is one the firewall can use (#104; PARITY.md).
		if err := fwEntry(e, args[i]); err != nil {
			return err
		}
		args[i] = e
	}
	return nil
}

// fwNarrow sets the org's narrow list, and succeeds only when the container says it is in force: a
// caller runs what must be held back on that answer. It needs the org running, since the list lives
// in the container. An image from before narrow takes the word for `apply` and narrows nothing.
func (a *App) fwNarrow(ctx context.Context, o string, entries []string) error {
	if err := ops.NeedUp(ctx, a, o); err != nil {
		return err
	}
	err := a.passthrough(ctx, false, append([]string{"docker", "exec", contract.Container(o), contract.FirewallScript, "narrow"}, entries...)...)
	// 3 is "in force, but something was skipped or DNS doesn't answer".
	var code interface{ ExitCode() int }
	if err != nil && (!errors.As(err, &code) || code.ExitCode() != 3) {
		return err
	}
	if live, _ := ops.FirewallLive(ctx, a, o); live == nil || !ops.Narrowed(*live) {
		return &ops.Error{Kind: ops.KindState, Code: 1,
			Msg:  o + " is NOT narrowed: its container's image is from before `fw narrow`",
			Hint: fmt.Sprintf("%s restart %s updates it, and stops the work running in it", Tool, o)}
	}
	return err
}

// fwUnnarrow clears the narrow list, and a narrowing held through the API, and applies firewall.txt
// again. A held one is the host's file, so it goes with the org down too.
func (a *App) fwUnnarrow(ctx context.Context, o string) error {
	h, pending, err := a.dropHeld(ctx, o)
	if err != nil {
		return err
	}
	if h != nil {
		sayf(a.Stdout, "lifted the narrowing held by %s\n", h.By())
	}
	if pending {
		fmt.Fprintln(a.Stdout, "a change to what is held is still in progress: it won't put back what was held before")
	}
	if (h != nil || pending) && !a.running(ctx, o) {
		return nil
	}
	if err := ops.NeedUp(ctx, a, o); err != nil {
		return err
	}
	return a.passthrough(ctx, false, "docker", "exec", contract.Container(o), contract.FirewallScript, "unnarrow")
}

// showNarrow is what `fw show` adds for a narrowed org.
func (a *App) showNarrow(o string, n *ops.FirewallNarrow) {
	if n == nil {
		return
	}
	if !n.Applied {
		if n.Holder != "" {
			fmt.Fprintln(a.Stdout, "narrowing held by "+n.Holder+", NOT in force:")
		}
		sayf(a.Stdout, "A NARROW OR UNNARROW DID NOT FINISH: the firewall in force may not match what is shown. Apply it with: %s fw %s reload\n", Tool, o)
		return
	}
	if n.Holder != "" {
		only := "nothing is allowed"
		if len(n.Entries) > 0 {
			only = "only these are allowed, as far as the list above has them (@provider is " + n.Provider + ")"
		}
		sayf(a.Stdout, "NARROWED, held by %s: %s, until its holder lifts it, or: %s fw %s unnarrow\n", n.Holder, only, Tool, o)
		for _, e := range n.Entries {
			fmt.Fprintln(a.Stdout, "  "+e)
		}
		if len(n.Dropped) > 0 {
			fmt.Fprintln(a.Stdout, "not allowed any more, so not reachable: "+strings.Join(n.Dropped, " "))
		}
		if n.OwnerList {
			fmt.Fprintln(a.Stdout, "The owner's own narrow list is in force too: only what both have is reachable.")
		}
		return
	}
	if len(n.Entries) == 0 {
		sayf(a.Stdout, "NARROWED: the narrow list can't be read, so nothing is allowed. Clear it with: %s fw %s unnarrow\n", Tool, o)
		return
	}
	sayf(a.Stdout, "NARROWED: only these are allowed (@provider is %s), and the list above is ignored, until: %s fw %s unnarrow\n", n.Provider, Tool, o)
	for _, e := range n.Entries {
		fmt.Fprintln(a.Stdout, "  "+e) // as written: nothing in an entry is respelled
	}
}

// fwName is a name init-firewall.sh gives dnsmasq: a hostname, optionally with a leading "*.".
// fwPreset is an @preset; the image knows which exist.
var (
	fwName   = regexp.MustCompile(`^(\*\.)?[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?)*$`)
	fwPreset = regexp.MustCompile(`^@[a-z0-9_-]+$`)
	ipv4     = regexp.MustCompile(`^[0-9]+(\.[0-9]+){3}$`)
)

// fwEntry refuses an entry init-firewall.sh would skip: the same rule, applied before the file is
// written. e is the entry as it would be stored and arg is what was typed. ccenv stores anything.
func fwEntry(e, arg string) error {
	switch {
	case ipv4.MatchString(e), ipv4CIDR.MatchString(e): // before names: 10.0.0.1 reads as one too
		if _, _, err := net.ParseCIDR(e); err == nil || net.ParseIP(e) != nil {
			return nil
		}
		return fmt.Errorf("'%s' isn't an IPv4 address or range", arg)
	case fwPreset.MatchString(e), fwName.MatchString(e):
		return nil
	case e == "":
		return fmt.Errorf("'%s' has no host to allow", arg)
	case strings.Contains(e, "*"):
		return fmt.Errorf("'%s': a wildcard only works as a leading '*.' (the firewall can't match part of a label). "+
			"List each host, or allow the whole domain, like '*.example.com'", arg)
	}
	return fmt.Errorf("'%s' isn't a hostname, an IPv4 address or range, or an @preset", arg)
}

// modeLine is grep -E '^\s*mode\s+(on|off)\s*$' (\s is [[:space:]]).
// ipv4CIDR is an IPv4 range as init-firewall.sh accepts it (ipset hash:net).
var ipv4CIDR = regexp.MustCompile(`^[0-9]+(\.[0-9]+){3}/[0-9]+$`)

var modeLine = regexp.MustCompile(`^[ \t\n\v\f\r]*mode[ \t\n\v\f\r]+(on|off)[ \t\n\v\f\r]*$`)

// hasLine is `grep -qxF "$e" "$f"`: some line is exactly e ("" matches an empty line).
func hasLine(content []byte, e string) bool {
	for _, l := range fileLines(content) {
		if l == e {
			return true
		}
	}
	return false
}

// fileLines splits file content into lines the way grep reads them: a final newline ends the
// last line, and a last line without one still counts.
func fileLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	ls := strings.Split(string(b), "\n")
	if ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}
