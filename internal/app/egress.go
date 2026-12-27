package app

// Narrowings held through the API (docs/guides/firewall.md#held-narrowings): one per org, for one
// run. A caller without the admin scope may hold and lift them, which is safe because of what is
// checked here and again in the container: every entry is one the org's allowlist has.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/berth/internal/assets"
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
	// egressWait is how long a change waits for another one of the same org, and egressOwnerWait how
	// long the owner's fw unnarrow does before it goes ahead.
	egressWait      = 2 * time.Minute
	egressOwnerWait = 5 * time.Second
)

// errOvertaken is an undo that found someone else's change in place of the one it was to undo.
var errOvertaken = errors.New("another change came in")

// HoldEgress narrows a running org to entries until holder lifts it, in place of what was held. It
// succeeds only once the container says that this narrowing is in force. If it doesn't get that far,
// what was held before is put back (undoHeld). The answer is what the container can reach then.
// Another change to what the org holds waits until all of that is done.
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
	done, err := a.lockEgress(ctx, o, egressWait)
	if err != nil {
		return out, err
	}
	defer done()
	ask, cancel := context.WithTimeout(ctx, egressAsk)
	defer cancel()
	if err := ops.NeedUp(ask, a, o); err != nil {
		return out, err
	}
	p, err := ops.ProbeEgress(ask, a, o, entries...)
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
	unlock, err := a.startHeld(ctx, o)
	if err != nil {
		return out, err
	}
	defer unlock()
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
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), egressTimeout)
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
	done, err := a.lockEgress(ctx, o, egressWait)
	if err != nil {
		return out, err
	}
	defer done()
	unlock, err := a.startHeld(ctx, o)
	if err != nil {
		return out, err
	}
	defer unlock()
	h := ops.ReadHeld(a, o)
	if h == nil || h.Holder != holder {
		unlock()
		done()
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

// egressLockFile is a file about changes to o's held narrowing, in berth's own directory on the org's
// host: "lock" is held for as long as a change takes, and "lifted" is there once the owner has lifted
// what was held without waiting for one.
func (a *App) egressLockFile(o, what string) string {
	return path.Join(a.State.Home.Path, assets.Dir, assets.EgressLockDir, o+"."+what)
}

// lockEgress makes the changes to what o holds one at a time, undoing one included: berth's own
// processes, local or over SSH. It is taken before the state root's lock, never while that is held.
func (a *App) lockEgress(ctx context.Context, o string, wait time.Duration) (func(), error) {
	// berth's own directory first, with its .gitignore.
	if _, err := assets.LockPath(a.Host.FS, a.State.Home.Path); err != nil {
		return nil, err
	}
	f := a.egressLockFile(o, "lock")
	if err := a.Host.FS.MkdirAll(path.Dir(f), 0o700); err != nil {
		return nil, err
	}
	bound, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	u, err := a.Host.FS.Lock(bound, f)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, ops.State("nothing changed: another change to what holds %s's egress is in progress; try again", o)
		}
		return nil, err
	}
	return sync.OnceFunc(func() { _ = u.Unlock() }), nil
}

// startHeld takes the state root's lock for a change to firewall.held, whose caller has lockEgress's.
// A caller that left while it waited changes nothing.
func (a *App) startHeld(ctx context.Context, o string) (func(), error) {
	unlock, err := a.lock(ctx)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err == nil {
		err = a.Host.FS.RemoveAll(a.egressLockFile(o, "lifted"))
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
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
// errOvertaken if it isn't: a restore or an edit by hand doesn't wait for lockEgress. So it is when the
// owner has lifted what was held since the change began. It goes on without the state lock if that can't be had in time: the
// alternative is to leave the org wider than it may be.
func (a *App) swapHeld(ctx context.Context, o string, from, to *string) error {
	if unlock, err := a.lock(ctx); err == nil {
		defer unlock()
	}
	lifted := func() bool { return a.Exists(a.egressLockFile(o, "lifted")) }
	if lifted() {
		return errOvertaken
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
	if err := a.Host.FS.WriteFileAtomic(ops.HeldFile(a, o), []byte(*to), 0o644); err != nil {
		return err
	}
	// Without the lock the owner can come in between: dropHeld says so first, and removes after.
	if lifted() {
		return errors.Join(errOvertaken, a.Host.FS.RemoveAll(ops.HeldFile(a, o)))
	}
	return nil
}

// dropHeld removes the held narrowing, whoever holds it, for the owner's fw unnarrow, and returns it
// (nil for none). It doesn't wait long for a change in progress: pending is that there is one, which is
// told not to put anything back.
func (a *App) dropHeld(ctx context.Context, o string) (h *ops.Held, pending bool, err error) {
	if done, err := a.lockEgress(ctx, o, egressOwnerWait); err == nil {
		defer done()
	} else {
		pending = true
	}
	unlock, err := a.lock(ctx)
	if err != nil {
		return nil, pending, err
	}
	defer unlock()
	if pending {
		if err := a.Host.FS.WriteFileAtomic(a.egressLockFile(o, "lifted"), nil, 0o600); err != nil {
			return nil, pending, err
		}
	}
	h = ops.ReadHeld(a, o)
	return h, pending, a.Host.FS.RemoveAll(ops.HeldFile(a, o))
}
