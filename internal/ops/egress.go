package ops

// A narrowing held through the API (PUT /v1/orgs/{org}/egress/{holder}): for one run, what an org's
// container may reach is cut down to some of what its allowlist has. The host keeps it, in the org's
// config folder, so that a recreated container starts with it; init-firewall.sh enforces it, and
// checks it against the allowlist again at every apply (docs/guides/firewall.md#held-narrowings).

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ar4mirez/berth/internal/contract"
)

// HolderName is what a holder may be called: it goes into a file the container's script reads.
var HolderName = regexp.MustCompile(contract.EgressHolder)

// HeldFile is firewall.held on the host.
func HeldFile(s System, org string) string { return orgConfig(s, org, contract.FirewallHeld) }

// Held is a held narrowing, as the host has it. One that isn't a narrowing has no holder: the
// container allows nothing then.
type Held struct {
	Holder, Provider string
	Entries          []string
	// Text is the file, without its last newline.
	Text string
}

// HeldText is the file for a narrowing. provider is what an @provider entry stands for.
func HeldText(holder, provider string, entries []string) string {
	return strings.Join(append([]string{contract.FirewallHeldHeader, "holder " + holder, "provider " + provider}, entries...), "\n") + "\n"
}

// HeldCommon is before cut down to the entries that ours has as well: a file for before's holder that
// reaches nothing either of them doesn't. A before that isn't a narrowing allows nothing already.
func HeldCommon(before, ours string) string {
	b, o := ParseHeld(before), ParseHeld(ours)
	if b.Holder == "" {
		return before
	}
	return HeldText(b.Holder, b.Provider, slices.DeleteFunc(b.Entries, func(e string) bool {
		return !slices.Contains(o.Entries, e) || (e == "@provider" && b.Provider != o.Provider)
	}))
}

// ReadHeld is the org's held narrowing, or nil when there is none.
func ReadHeld(s System, org string) *Held {
	p := HeldFile(s, org)
	if !s.Exists(p) {
		return nil
	}
	b, err := s.ReadFile(p)
	if err != nil {
		return &Held{Entries: []string{}}
	}
	return ParseHeld(string(b))
}

// ParseHeld is the narrowing a firewall.held has.
func ParseHeld(text string) *Held {
	h := &Held{Entries: []string{}, Text: strings.TrimRight(text, "\n")}
	ls := strings.Split(h.Text, "\n")
	if len(ls) < 3 || ls[0] != contract.FirewallHeldHeader {
		return h
	}
	holder, ok := strings.CutPrefix(ls[1], "holder ")
	provider, named := strings.CutPrefix(ls[2], "provider ")
	if !ok || !named || provider == "" || !HolderName.MatchString(holder) {
		return h
	}
	h.Holder, h.Provider = holder, provider
	h.Entries = append(h.Entries, ls[3:]...)
	return h
}

// By is who holds it, for a person.
func (h *Held) By() string {
	if h.Holder == "" {
		return "an unknown holder (its file can't be read)"
	}
	return h.Holder
}

// narrow is h as `fw show` and the API have it. p is what the running container says, nil when it is
// down or didn't say.
func (h *Held) narrow(p *EgressProbe) *FirewallNarrow {
	out := &FirewallNarrow{Holder: h.Holder, Provider: h.Provider, Entries: h.Entries, Dropped: []string{}}
	if p == nil {
		return out
	}
	out.OwnerList = p.OwnerList
	if h.Holder == "" {
		out.Applied = strings.Contains(p.Live, "bad narrow list")
		return out
	}
	if out.Applied = p.Holds(h.Text); out.Applied {
		out.Dropped = append(out.Dropped, p.Dropped...)
	}
	return out
}

// EgressProbe is what `init-firewall.sh egress` says of a running container.
type EgressProbe struct {
	// Supported is whether the container's image can hold a narrowing. Without it nothing else is set.
	Supported bool
	// OwnerList is whether the owner's own narrow list is in force.
	OwnerList bool
	// Provider is what @provider stands for now.
	Provider string
	// Refused are the entries asked about that the org's allowlist doesn't hold.
	Refused []string
	// Live is the firewall's status. Held is the held narrowing the rules in force were made from ("" for
	// none), and Dropped the hosts of it that the allowlist didn't have.
	Live    string
	Held    string
	Dropped []string
	// Hosts are what the egress proxy lets a session reach.
	Hosts []string
}

// Holds is whether the firewall enforces this held narrowing now.
func (p EgressProbe) Holds(text string) bool {
	return Narrowed(p.Live) && !strings.Contains(p.Live, "(not applied yet)") && p.Held != "" && p.Held == strings.TrimRight(text, "\n")
}

// egressScript asks the container's init-firewall.sh, once it is known to have `egress`: one from
// before it would take the word for something else.
const egressScript = `f=$(command -v ` + contract.FirewallScript + `) && grep -q '` + contract.EgressHeader + `' "$f" || { echo unsupported; exit 0; }; exec "$f" egress "$@"`

// ProbeEgress asks a running org's container what is in force, and which of entries its allowlist
// doesn't hold. It changes nothing.
func ProbeEgress(ctx context.Context, s System, org string, entries ...string) (EgressProbe, error) {
	var p EgressProbe
	raw, err := s.CaptureRaw(ctx, true, append([]string{"docker", "exec", contract.Container(org), "sh", "-c", egressScript, "sh"}, entries...)...)
	ls := lines([]byte(raw))
	if err == nil && len(ls) > 0 && ls[0] == "unsupported" {
		return p, nil
	}
	if err != nil || len(ls) == 0 || ls[0] != contract.EgressHeader {
		return p, &Error{Kind: KindCommand, Code: 1, Msg: contract.Container(org) + "'s firewall couldn't be asked what is in force", Err: err}
	}
	p.Supported = true
	var held []string
	denied := map[string]bool{}
	now := time.Now().Unix()
	for _, l := range ls[1:] {
		word, rest, _ := strings.Cut(l, " ")
		switch word {
		case "owner-narrow":
			p.OwnerList = true
		case "provider":
			p.Provider = rest
		case "refused":
			p.Refused = append(p.Refused, rest)
		case "live":
			p.Live = rest
		case "held":
			if h, ok := strings.CutPrefix(rest, "dropped "); ok {
				p.Dropped = append(p.Dropped, h)
			} else {
				held = append(held, rest)
			}
		case "reach":
			// "name <host> [until]", "ip <address> [until]" or "deny <host>"
			f := strings.Fields(rest)
			if len(f) == 3 {
				if until, err := strconv.ParseInt(f[2], 10, 64); err != nil || until <= now {
					continue
				}
			}
			switch {
			case len(f) < 2:
			case f[0] == "deny":
				denied[strings.ToLower(f[1])] = true
			case f[0] == "name", f[0] == "ip":
				p.Hosts = append(p.Hosts, f[1])
			}
		}
	}
	p.Held = strings.Join(held, "\n")
	seen, hosts := map[string]bool{}, []string{}
	for _, h := range p.Hosts {
		if k := strings.ToLower(h); !denied[k] && !seen[k] {
			seen[k] = true
			hosts = append(hosts, h)
		}
	}
	p.Hosts = hosts
	return p, nil
}

// GetEgress is GET /v1/orgs/{org}/egress: what the org's container can reach now.
func GetEgress(ctx context.Context, s System, org string) (Egress, error) {
	out := Egress{Schema: "berth.egress/v1", Org: org, State: EgressDown, Hosts: []string{}}
	if err := NeedOrg(s, org); err != nil {
		return out, err
	}
	h := ReadHeld(s, org)
	if !Running(ctx, s, org) {
		if h != nil {
			out.Narrowing = h.narrow(nil)
		}
		return out, nil
	}
	p, err := ProbeEgress(ctx, s, org)
	if err != nil {
		return out, err
	}
	out.Supported = &p.Supported
	if p.Supported {
		out.Live = &p.Live
	} else {
		out.Live, _ = FirewallLive(ctx, s, org)
	}
	live := ""
	if out.Live != nil {
		live = *out.Live
	}
	switch {
	case Narrowed(live):
		out.State = EgressNarrowed
	case strings.HasPrefix(live, "on "):
		out.State = EgressAllowlist
	case strings.HasPrefix(live, "off"):
		out.State = EgressOff
	default:
		out.State = EgressUnknown
	}
	if h != nil {
		if p.Supported {
			out.Narrowing = h.narrow(&p)
		} else {
			out.Narrowing = h.narrow(nil)
		}
	} else {
		out.Narrowing = GetFirewallNarrow(ctx, s, org, out.Live)
	}
	if out.State != EgressOff {
		out.Hosts = append(out.Hosts, p.Hosts...)
	}
	return out, nil
}
