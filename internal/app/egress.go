package app

// Narrowings held through the API (docs/guides/firewall.md#held-narrowings): one per org, for one
// run. A caller without the admin scope may hold and lift them, which is safe because of what is
// checked here and again in the container: every entry is one the org's allowlist has.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/berth/internal/contract"
	"github.com/ar4mirez/berth/internal/ops"
)

const (
	// egressMax is the most entries a held narrowing takes: they are a command's arguments too.
	egressMax = 256
	// egressTimeout is how long an apply may take: it waits up to two minutes for another one.
	egressTimeout = 4 * time.Minute
)

// HoldEgress narrows a running org to entries until holder lifts it, in place of what was held. It
// succeeds only once the container says that this narrowing is in force. If it doesn't get that far,
// what was held before is put back.
func (a *App) HoldEgress(ctx context.Context, o, holder string, entries []string) error {
	if err := a.writable(o, "narrow "+o+"'s egress"); err != nil {
		return err
	}
	if err := holderName(holder); err != nil {
		return err
	}
	if len(entries) > egressMax {
		return ops.Usage("%d hosts: at most %d", len(entries), egressMax)
	}
	entries = slices.Clone(entries)
	if err := fwEntries(entries); err != nil {
		return ops.Usage("%s", err)
	}
	if err := ops.NeedUp(ctx, a, o); err != nil {
		return err
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := ops.ProbeEgress(ctx, a, o, entries...)
	if err != nil {
		return err
	}
	if !p.Supported {
		return &ops.Error{Kind: ops.KindUnsupported, Code: 1,
			Msg:  "nothing changed: " + o + "'s container is from before held narrowings, and can't hold one",
			Hint: fmt.Sprintf("%s restart %s updates it, and stops the work running in it", Tool, o)}
	}
	if len(p.Refused) > 0 {
		what := o + "'s allowlist doesn't have"
		if p.OwnerList {
			what = "the owner's narrow list, which is in force in " + o + ", doesn't have"
		}
		return ops.Usage("nothing changed: %s %s: a held narrowing takes only what is allowed already", what, strings.Join(p.Refused, ", "))
	}
	f := ops.HeldFile(a, o)
	before, err := a.Host.FS.ReadFile(f)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	had := err == nil
	text := ops.HeldText(holder, p.Provider, entries)
	if err := a.Host.FS.WriteFileAtomic(f, []byte(text), 0o644); err != nil {
		return err
	}
	unlock()
	// The caller going away doesn't stop it half way: the container goes on by itself.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressTimeout)
	defer cancel()
	if err := a.applyHeld(ctx, o, func(p ops.EgressProbe) bool { return p.Holds(text) }); err != nil {
		return a.undoHeld(ctx, o, err, []byte(text), before, had)
	}
	sayf(a.Stdout, "narrowed, held by %s\n", holder)
	return nil
}

// LiftEgress lifts the org's held narrowing if holder holds it, and otherwise changes nothing. The
// owner's own narrow list (fw narrow) isn't a held one, and stays.
func (a *App) LiftEgress(ctx context.Context, o, holder string) error {
	if err := a.writable(o, "lift "+o+"'s egress narrowing"); err != nil {
		return err
	}
	if err := holderName(holder); err != nil {
		return err
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	h := ops.ReadHeld(a, o)
	if h == nil || h.Holder != holder {
		sayf(a.Stdout, "nothing changed: %s doesn't hold %s's egress\n", holder, o)
		return nil
	}
	f := ops.HeldFile(a, o)
	before, err := a.Host.FS.ReadFile(f)
	if err != nil {
		return err
	}
	if err := a.Host.FS.Remove(f); err != nil {
		return err
	}
	unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressTimeout)
	defer cancel()
	if a.running(ctx, o) {
		if err := a.applyHeld(ctx, o, func(p ops.EgressProbe) bool { return !p.Supported || p.Held != h.Text }); err != nil {
			return a.undoHeld(ctx, o, err, nil, before, true)
		}
	}
	sayf(a.Stdout, "lifted: %s no longer holds %s's egress\n", holder, o)
	return nil
}

func holderName(holder string) error {
	if !ops.HolderName.MatchString(holder) {
		return ops.Usage("holder %q: letters, digits, dot, underscore and dash, starting with a letter or digit, up to 64", holder)
	}
	return nil
}

// applyHeld applies the org's firewall files in its container, and succeeds only if done then says so
// of what is in force.
func (a *App) applyHeld(ctx context.Context, o string, done func(ops.EgressProbe) bool) error {
	err := a.passthrough(ctx, false, "docker", "exec", contract.Container(o), contract.FirewallScript, "apply")
	// 3 is "in force, but something was skipped or DNS doesn't answer": the status says which.
	var code interface{ ExitCode() int }
	if err != nil && (!errors.As(err, &code) || code.ExitCode() != 3) {
		return &ops.Error{Kind: ops.KindCommand, Code: 1, Msg: o + "'s firewall didn't apply", Err: err}
	}
	p, err := ops.ProbeEgress(ctx, a, o)
	if err != nil {
		return err
	}
	if !done(p) {
		return ops.State("%s's firewall doesn't have this change in force (it says: %s): another change may have come in", o, p.Live)
	}
	return nil
}

// undoHeld puts back what was held before a change that failed with why, unless someone else has
// changed it since: ours is what the change left there (nil for no file).
func (a *App) undoHeld(ctx context.Context, o string, why error, ours, before []byte, had bool) error {
	unlock, err := a.lock(ctx)
	if err != nil {
		return errors.Join(why, err)
	}
	defer unlock()
	f := ops.HeldFile(a, o)
	now, err := a.Host.FS.ReadFile(f)
	if gone := errors.Is(err, fs.ErrNotExist); (err != nil && !gone) || gone != (ours == nil) || string(now) != string(ours) {
		return why
	}
	if had {
		err = a.Host.FS.WriteFileAtomic(f, before, 0o644)
	} else {
		err = a.Host.FS.Remove(f)
	}
	if err != nil {
		return errors.Join(why, err)
	}
	unlock()
	// Best effort: until it works, what the failed apply left is no wider, and the container's own
	// refresh applies it within five minutes.
	_ = a.passthrough(ctx, true, "docker", "exec", contract.Container(o), contract.FirewallScript, "apply")
	return why
}

// dropHeld removes the held narrowing, whoever holds it: the owner's fw unnarrow.
func (a *App) dropHeld(ctx context.Context, o string) error {
	unlock, err := a.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return a.Host.FS.RemoveAll(ops.HeldFile(a, o))
}
