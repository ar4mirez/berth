package app

// The owner's side of ask-don't-fail (docs/guides/firewall.md#asks): what the firewall refused or
// was asked to open is listed and answered here, and a caller that may not widen the firewall
// files an ask where it would have widened it.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/ops"
)

type requestingKey struct{}

// Requesting marks ctx as a caller that may only ask to widen an org's firewall: an API token or
// an agent without the admin scope. Fw files an ask where it would have widened, and refuses what
// is the owner's alone; asked says whether it filed one, for the audit log. berth's own command
// line on the host is the owner's.
func Requesting(ctx context.Context) (marked context.Context, asked func() bool) {
	filed := new(bool)
	return context.WithValue(ctx, requestingKey{}, filed), func() bool { return *filed }
}

func requesting(ctx context.Context) bool { _, ok := ctx.Value(requestingKey{}).(*bool); return ok }

func fwOwnerOnly(o, what string) error {
	return &ops.Error{Kind: ops.KindRefused, Code: 1,
		Msg:  fmt.Sprintf("%s is the owner's: this caller may not widen %s's firewall", what, o),
		Hint: "the owner does it on the host, or with an admin token"}
}

// fwRequest files asks to allow entries (or "mode off"): all of them, or none. It returns the
// error that says so.
func (a *App) fwRequest(ctx context.Context, o string, entries []string) error {
	for _, e := range entries {
		if why := ops.NotAskable(e); why != "" {
			return &ops.Error{Kind: ops.KindRefused, Code: 1,
				Msg:  fmt.Sprintf("not changed: %s can't be asked for (%s): an ask is for one host name or address", e, why),
				Hint: fmt.Sprintf("the owner adds it directly: %s fw %s allow %s", Tool, o, e)}
		}
	}
	denied := map[string]bool{}
	for _, l := range a.fileEntries(ops.DenyFile(a, o)) {
		denied[l] = true
	}
	b, _ := a.Host.FS.ReadFile(ops.RequestsFile(a, o))
	conf, _ := a.Host.FS.ReadFile(path.Join(a.Orgs.Dir, o, "config", "firewall.txt"))
	var kept []ops.Timed
	waiting := map[string]bool{}
	for _, r := range ops.TimedLines(b) {
		if !ops.Listed(conf, r.Entry) && !denied[r.Entry] && !waiting[r.Entry] {
			kept = append(kept, r)
			waiting[r.Entry] = true
		}
	}
	var asked []string
	now := time.Now().Unix()
	for _, e := range entries {
		// As the recorder names a host, so that a refusal and a request of it are one ask.
		if ops.AskKind(e) == "name" {
			e = strings.ToLower(e)
		}
		if denied[e] {
			return &ops.Error{Kind: ops.KindRefused, Code: 1, Msg: fmt.Sprintf("not changed: %s's owner has said no to %s", o, e)}
		}
		if !waiting[e] {
			if len(kept) >= ops.RequestsMax {
				return &ops.Error{Kind: ops.KindRefused, Code: 1,
					Msg:  fmt.Sprintf("not changed: %d asks already wait for %s's owner", len(kept), o),
					Hint: fmt.Sprintf("%s fw %s asks", Tool, o)}
			}
			kept = append(kept, ops.Timed{At: now, Entry: e})
			waiting[e] = true
		}
		asked = append(asked, ops.AskID(e)+" "+e)
	}
	if err := a.writeTimed(ctx, ops.RequestsFile(a, o), kept); err != nil {
		return err
	}
	if filed, ok := ctx.Value(requestingKey{}).(*bool); ok {
		*filed = true
	}
	return &ops.Error{Kind: ops.KindRefused, Code: 1,
		Msg:  fmt.Sprintf("NOT changed: widening %s's firewall is the owner's call, so the owner is asked: %s", o, strings.Join(asked, ", ")),
		Hint: fmt.Sprintf("the owner answers: %s fw %s asks", Tool, o)}
}

// fileEntries are a file's lines; none for a file that isn't there.
func (a *App) fileEntries(p string) []string {
	b, _ := a.Host.FS.ReadFile(p)
	return fileLines(b)
}

func (a *App) writeTimed(ctx context.Context, p string, list []ops.Timed) error {
	var b strings.Builder
	for _, t := range list {
		b.WriteString(strconv.FormatInt(t.At, 10) + " " + t.Entry + "\n")
	}
	return a.writeNew(ctx, p, []byte(b.String()))
}

// dropTimed takes entry's lines out of firewall.once or firewall.requests, and says whether there
// was one. A file without it is left as it is.
func (a *App) dropTimed(ctx context.Context, p, entry string, expired bool) (bool, error) {
	b, err := a.Host.FS.ReadFile(p)
	if err != nil {
		return false, nil
	}
	var kept []ops.Timed
	found := false
	now := time.Now().Unix()
	for _, t := range ops.TimedLines(b) {
		switch {
		case expired && t.At <= now:
		case strings.EqualFold(t.Entry, entry):
			found = true
		default:
			kept = append(kept, t)
		}
	}
	if !found {
		return false, nil
	}
	return true, a.writeTimed(ctx, p, kept)
}

// fwDropOnce ends what was allowed once.
func (a *App) fwDropOnce(ctx context.Context, o, entry string) (bool, error) {
	return a.dropTimed(ctx, ops.OnceFile(a, o), entry, true)
}

// fwForget takes an entry out of the asks filed for it, and, with denied, out of the denials: the
// owner has decided about it another way.
func (a *App) fwForget(ctx context.Context, o, entry string, denied bool) error {
	bare := entry
	if bare != ops.AskModeOff {
		bare = strings.TrimPrefix(bare, "*.")
	}
	if _, err := a.dropTimed(ctx, ops.RequestsFile(a, o), bare, false); err != nil {
		return err
	}
	if !denied {
		return nil
	}
	p := ops.DenyFile(a, o)
	var kept []byte
	found := false
	for _, l := range a.fileEntries(p) {
		if strings.EqualFold(l, bare) || strings.EqualFold(l, entry) {
			found = true
			continue
		}
		kept = append(kept, l+"\n"...)
	}
	if !found {
		return nil
	}
	return a.writeNew(ctx, p, kept)
}

// fwAsks is `fw <org> asks [--all]`.
func (a *App) fwAsks(ctx context.Context, o string, args []string) error {
	all := len(args) == 1 && args[0] == "--all"
	if len(args) > 0 && !all {
		return ops.Usage("usage: %s fw %s asks [--all]", Tool, o)
	}
	res, err := ops.GetAsks(ctx, a, o, all)
	if err != nil {
		return err
	}
	if a.Output == OutputJSON {
		return a.writeJSON(res)
	}
	if res.Recording != nil && !*res.Recording {
		sayf(a.Stdout, "%s\n", notRecorded(o))
	}
	if res.Dropped > 0 {
		sayf(a.Stdout, "%d refusals past the recorder's limits were blocked and not recorded\n", res.Dropped)
	}
	if len(res.Asks) == 0 {
		fmt.Fprintln(a.Stdout, "no asks waiting")
		return nil
	}
	// What was asked for is printed as it is: nothing in an entry is respelled.
	for _, q := range res.Asks {
		entry := q.Entry
		if len(q.Ports) > 0 {
			var ps []string
			for _, p := range q.Ports {
				ps = append(ps, strconv.Itoa(p))
			}
			entry += ":" + strings.Join(ps, ",")
		}
		fmt.Fprintf(a.Stdout, "%s  %s  (%s %dx, last %s)\n", q.ID, entry, strings.Join(q.Sources, "+"), q.Count, q.Last)
		for _, f := range q.Flags {
			fmt.Fprintf(a.Stdout, "              ! %s\n", f.Text)
		}
	}
	if res.More > 0 {
		sayf(a.Stdout, "+%d more: %s fw %s asks --all\n", res.More, Tool, o)
	}
	sayf(a.Stdout, "answer with: %s fw %s answer <id> once|always|deny (allowing a name allows every name under it)\n", Tool, o)
	return nil
}

func notRecorded(o string) string {
	return fmt.Sprintf("asks are not recorded in the running container: what is refused stays blocked and nobody is asked "+
		"(an image from before asks, until %s restart %s; or its recorder isn't running)", Tool, o)
}

// showAsks is what `fw show` adds: how many asks wait, and that they aren't recorded.
func (a *App) showAsks(ctx context.Context, o string, live *string) {
	res := ops.AsksOf(ctx, a, o, true, live != nil)
	if res.Recording != nil && !*res.Recording && live != nil && *live != "off" {
		sayf(a.Stdout, "%s\n", notRecorded(o))
	}
	if n := len(res.Asks); n > 0 {
		sayf(a.Stdout, "%d waiting for your answer: %s fw %s asks\n", n, Tool, o)
	}
}

// fwAnswer is `fw <org> answer <id> once|always|deny`, under the state root's lock, which unlock
// releases before the rules are applied.
func (a *App) fwAnswer(ctx context.Context, o, f string, content []byte, id, answer string, unlock func()) error {
	res, err := ops.GetAsks(ctx, a, o, true)
	if err != nil {
		return err
	}
	var found []ops.Ask
	for _, q := range res.Asks {
		if q.ID == id {
			found = append(found, q)
		}
	}
	if len(found) != 1 {
		return &ops.Error{Kind: ops.KindNotFound, Code: 1, Msg: fmt.Sprintf("no open ask %q for %s", id, o),
			Hint: fmt.Sprintf("%s fw %s asks --all", Tool, o)}
	}
	entry := found[0].Entry
	if !slices.Contains(found[0].Answers, answer) {
		return &ops.Error{Kind: ops.KindRefused, Code: 1,
			Msg:  fmt.Sprintf("not changed: %s can only be denied as an ask: it allows names nobody asked about", entry),
			Hint: fmt.Sprintf("to allow it, add it directly: %s fw %s allow %s", Tool, o, entry)}
	}
	apply := true
	var said string
	switch answer {
	case "deny":
		if err := a.writeNew(ctx, ops.DenyFile(a, o), []byte(joinLines(append(a.fileEntries(ops.DenyFile(a, o)), entry)))); err != nil {
			return err
		}
		if err := a.fwForget(ctx, o, entry, false); err != nil {
			return err
		}
		if apply, err = a.fwDropOnce(ctx, o, entry); err != nil {
			return err
		}
		said = "denied: " + entry + " stays blocked and isn't asked about again"
	case "once":
		// An image from before asks doesn't read firewall.once: "once" would allow nothing there.
		if a.running(ctx, o) && a.quietRun(ctx, "docker", "exec", contract.Container(o), "sh", "-c", "command -v "+contract.AsksScript) != nil {
			return &ops.Error{Kind: ops.KindState, Code: 1,
				Msg:  o + "'s container is from before asks: it can't allow anything once",
				Hint: fmt.Sprintf("%s restart %s updates it, and stops the work running in it; or answer always", Tool, o)}
		}
		until := time.Now().Add(ops.OnceFor)
		if _, err := a.fwDropOnce(ctx, o, entry); err != nil {
			return err
		}
		p := ops.OnceFile(a, o)
		b, _ := a.Host.FS.ReadFile(p)
		var kept []ops.Timed
		for _, t := range ops.TimedLines(b) {
			if t.At > time.Now().Unix() {
				kept = append(kept, t)
			}
		}
		if err := a.writeTimed(ctx, p, append(kept, ops.Timed{At: until.Unix(), Entry: entry})); err != nil {
			return err
		}
		if err := a.fwForget(ctx, o, entry, true); err != nil {
			return err
		}
		said = "allowed once: " + entry + ", until " + until.UTC().Format("15:04 UTC") + " (dropped at the next refresh, within 5 minutes of that)"
	case "always":
		var next []string
		if entry == ops.AskModeOff {
			for _, l := range fileLines(content) {
				if !modeLine.MatchString(l) {
					next = append(next, l)
				}
			}
		} else {
			next = fileLines(content)
		}
		if entry == ops.AskModeOff || !hasLine(content, entry) {
			next = append(next, entry)
		}
		if err := a.Host.FS.WriteFile(f, []byte(joinLines(next)), 0o644); err != nil {
			return err
		}
		if err := a.fwForget(ctx, o, entry, true); err != nil {
			return err
		}
		if _, err := a.fwDropOnce(ctx, o, entry); err != nil {
			return err
		}
		said = "allowed: " + entry
	default:
		return errors.New("answer is once, always or deny")
	}
	unlock()
	fmt.Fprintln(a.Stdout, said)
	if !apply {
		return nil
	}
	return a.fwApply(ctx, o)
}

func joinLines(ls []string) string {
	if len(ls) == 0 {
		return ""
	}
	return strings.Join(ls, "\n") + "\n"
}
