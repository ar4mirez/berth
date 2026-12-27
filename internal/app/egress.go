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

// egressMax is the most entries a held narrowing takes: they are a command's arguments too.
const egressMax = 256

var (
	// egressTimeout is how long an apply may take: it waits up to two minutes for another one.
	egressTimeout = 4 * time.Minute
	// egressAsk is how long a container has to say what is in force before a change is undone in it.
	egressAsk = 30 * time.Second
)

// errOvertaken is an undo that found someone else's change in place of the one it was to undo.
var errOvertaken = errors.New("another change came in")

// HoldEgress narrows a running org to entries until holder lifts it, in place of what was held. It
// succeeds only once the container says that this narrowing is in force. If it doesn't get that far,
// what was held before is put back (undoHeld). The answer is what the container can reach then.
func (a *App) HoldEgress(ctx context.Context, o, holder string, entries []string) (ops.Egress, error) {
	var out ops.Egress
	if err := a.writable(o, "narrow "+o+"'s egress"); err != nil {
		return out, err
	}
	if err := holderName(holder); err != nil {
		return out, err
	}
	if len(entries) > egressMax {
		return out, ops.Usage("%d hosts: at most %d", len(entries), egressMax)
	}
	entries = slices.Clone(entries)
	if err := fwEntries(entries); err != nil {
		return out, ops.Usage("%s", err)
	}
	if err := ops.NeedUp(ctx, a, o); err != nil {
		return out, err
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return out, err
	}
	defer unlock()
	p, err := ops.ProbeEgress(ctx, a, o, entries...)
	if err != nil {
		return out, err
	}
	if !p.Supported {
		return out, &ops.Error{Kind: ops.KindUnsupported, Code: 1,
			Msg:  "nothing changed: " + o + "'s container is from before held narrowings, and can't hold one",
			Hint: fmt.Sprintf("%s restart %s updates it, and stops the work running in it", Tool, o)}
	}
	if len(p.Refused) > 0 {
		what := o + "'s allowlist doesn't have"
		if p.OwnerList {
			what = "the owner's narrow list, which is in force in " + o + ", doesn't have"
		}
		return out, ops.Usage("nothing changed: %s %s: a held narrowing takes only what is allowed already", what, strings.Join(p.Refused, ", "))
	}
	before, err := a.heldText(o)
	if err != nil {
		return out, err
	}
	text := ops.HeldText(holder, p.Provider, entries)
	if err := a.Host.FS.WriteFileAtomic(ops.HeldFile(a, o), []byte(text), 0o644); err != nil {
		return out, err
	}
	unlock()
	// The caller going away doesn't stop it half way: the container goes on by itself.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressTimeout)
	defer cancel()
	if err = a.applyHeld(ctx, o, func(p ops.EgressProbe) bool { return p.Holds(text) }); err == nil {
		out, err = ops.GetEgress(ctx, a, o)
		if n := out.Narrowing; err == nil && (n == nil || !n.Applied || n.Holder != holder) {
			err = ops.State("%s's firewall no longer has this change in force: another change may have come in", o)
		}
	}
	if err != nil {
		return ops.Egress{}, a.undoHeld(ctx, o, err, &text, before)
	}
	sayf(a.Stdout, "narrowed, held by %s\n", holder)
	return out, nil
}

// LiftEgress lifts the org's held narrowing if holder holds it, and otherwise changes nothing. The
// owner's own narrow list (fw narrow) isn't a held one, and stays.
func (a *App) LiftEgress(ctx context.Context, o, holder string) (ops.Egress, error) {
	var out ops.Egress
	if err := a.writable(o, "lift "+o+"'s egress narrowing"); err != nil {
		return out, err
	}
	if err := holderName(holder); err != nil {
		return out, err
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return out, err
	}
	defer unlock()
	h := ops.ReadHeld(a, o)
	if h == nil || h.Holder != holder {
		sayf(a.Stdout, "nothing changed: %s doesn't hold %s's egress\n", holder, o)
		return ops.GetEgress(ctx, a, o)
	}
	before, err := a.heldText(o)
	if err != nil {
		return out, err
	}
	if err := a.Host.FS.Remove(ops.HeldFile(a, o)); err != nil {
		return out, err
	}
	unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressTimeout)
	defer cancel()
	if a.running(ctx, o) {
		err = a.applyHeld(ctx, o, func(p ops.EgressProbe) bool { return !p.Supported || p.Held != h.Text })
	}
	if err == nil {
		out, err = ops.GetEgress(ctx, a, o)
	}
	if err != nil {
		return ops.Egress{}, a.undoHeld(ctx, o, err, nil, before)
	}
	sayf(a.Stdout, "lifted: %s no longer holds %s's egress\n", holder, o)
	return out, nil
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

// heldText is the org's firewall.held, or nil when there is none.
func (a *App) heldText(o string) (*string, error) {
	b, err := a.Host.FS.ReadFile(ops.HeldFile(a, o))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	text := string(b)
	return &text, nil
}

// undoHeld puts back what was held before a change that failed with why, unless someone else has
// changed it since: ours is what the change left there (nil for no file). ctx may have expired: that
// can be why. Until the container says that what was held before is in force again, and for good if it
// never does, what is held reaches nothing that either of the two doesn't, and the error says what it is.
func (a *App) undoHeld(ctx context.Context, o string, why error, ours, before *string) error {
	ctx = context.WithoutCancel(ctx)
	tight := before
	if ours != nil {
		tight = ours
		if before != nil {
			common := ops.HeldCommon(*before, *ours)
			tight = &common
		}
	}
	err := a.swapHeld(ctx, o, ours, tight)
	if err == nil {
		err = a.restoreHeld(ctx, o, tight, before)
	}
	if err == nil || errors.Is(err, errOvertaken) {
		return why
	}
	e := *ops.AsError(why)
	e.Msg += "; putting back what was held before couldn't be confirmed (" + err.Error() + "): "
	switch now, err := a.heldText(o); {
	case err != nil:
		e.Msg += "what is held now can't be read: " + err.Error()
	case now == nil:
		e.Msg += "nothing is held now"
	default:
		h := ops.ParseHeld(*now)
		only := "no host"
		if len(h.Entries) > 0 {
			only = strings.Join(h.Entries, ", ")
		}
		e.Msg += h.By() + " still holds " + o + "'s egress, to " + only
		e.Hint = fmt.Sprintf("its holder can lift it, and so can: %s fw %s unnarrow", Tool, o)
	}
	return &e
}

// restoreHeld goes from tight back to before, and succeeds once the container says so. If it doesn't,
// tight is held again. A container that doesn't answer is left with tight all along.
func (a *App) restoreHeld(ctx context.Context, o string, tight, before *string) error {
	ask, cancel := context.WithTimeout(ctx, egressAsk)
	defer cancel()
	if _, err := ops.ProbeEgress(ask, a, o); err != nil {
		return err
	}
	if err := a.swapHeld(ctx, o, tight, before); err != nil {
		return err
	}
	apply, cancel := context.WithTimeout(ctx, egressTimeout)
	defer cancel()
	err := a.applyHeld(apply, o, func(p ops.EgressProbe) bool {
		if before == nil {
			return p.Held == ""
		}
		return p.Holds(*before)
	})
	if err != nil {
		if err := a.swapHeld(ctx, o, before, tight); err != nil {
			return err
		}
	}
	return err
}

// swapHeld makes the org's firewall.held to, if it is still from (nil for no file), and is
// errOvertaken if it isn't. It goes on without the state lock if that can't be had in time: the
// alternative is to leave the org wider than it may be.
func (a *App) swapHeld(ctx context.Context, o string, from, to *string) error {
	if unlock, err := a.lock(ctx); err == nil {
		defer unlock()
	}
	same := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	now, err := a.heldText(o)
	switch {
	case err != nil:
		return err
	case !same(now, from):
		return errOvertaken
	case same(from, to):
		return nil
	case to == nil:
		return a.Host.FS.Remove(ops.HeldFile(a, o))
	}
	return a.Host.FS.WriteFileAtomic(ops.HeldFile(a, o), []byte(*to), 0o644)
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
