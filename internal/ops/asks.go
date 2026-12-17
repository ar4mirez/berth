package ops

// What an org's firewall refused, and what was asked to be allowed by a caller that may not allow
// it: the asks its owner answers (docs/guides/firewall.md#asks). berth-asks records the refusals
// in the container, and everything it writes is checked here as if the container had made it up.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/ar4mirez/berth/internal/contract"
)

const (
	// AsksShown is how many open asks are listed unless all are wanted: a list nobody reads to the
	// end gets answered without being read.
	AsksShown = 5
	// AsksMax is the most records read from a container, and RequestsMax the most asks callers
	// that may not widen can have waiting for one org.
	AsksMax     = 100
	RequestsMax = 10
	// AskModeOff is the entry of an ask to turn the firewall off.
	AskModeOff = "mode off"
	// OnceFor is how long an ask answered "once" is allowed.
	OnceFor = time.Hour
	// recorderStale is how old the recorder's sign of life may be.
	recorderStale = 30
	asksReadMax   = 256 << 10
)

// AskAnswers are what the owner can say to an ask.
var AskAnswers = []string{"once", "always", "deny"}

// Asks is `berth fw <org> asks --output json`: what an org's owner is asked to allow.
type Asks struct {
	Schema string `json:"schema"` // "berth.firewall-asks/v1"
	Org    string `json:"org"`
	// Recording is whether refusals are being recorded in the running container: false when they
	// aren't (they stay blocked and nobody is asked), null when the org is down or it can't be told.
	Recording *bool `json:"recording"`
	// Dropped counts refusals past the recorder's limits, since the container was made: blocked,
	// and not asked.
	Dropped int `json:"dropped"`
	// More is how many open asks are left out of Asks (all are listed with ?all=true).
	More int   `json:"more"`
	Asks []Ask `json:"asks"`
}

// Ask is one question for the owner. Every word of it is berth's: it holds what was measured, and
// no text of whoever caused it beyond the host itself.
type Ask struct {
	// ID names the entry: the same host always has the same one.
	ID string `json:"id"`
	// Entry is what an answer would allow or deny, as firewall.txt takes it, or "mode off".
	Entry string `json:"entry"`
	// Kind is "name", "address", "range", "preset" or "off".
	Kind string `json:"kind"`
	// Sources are "refused" (the firewall refused it) and "requested" (a caller that may not widen
	// the firewall asked for it).
	Sources []string `json:"sources"`
	// Ports are the ports of refused connections; none for a refused lookup.
	Ports []int `json:"ports"`
	Count int   `json:"count"`
	// First and Last are when it was first and last refused or asked for (RFC 3339, UTC).
	First string `json:"first"`
	Last  string `json:"last"`
	// Flags are what the owner should look at before saying yes.
	Flags    []AskFlag `json:"flags"`
	Question string    `json:"question"`
	// Answers are what the owner can say to it: only "deny" when it isn't for one host (NotAskable),
	// which the owner allows with fw allow instead.
	Answers []string `json:"answers"`
}

// AskFlag is one warning about an ask.
type AskFlag struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// AskID is how an entry is named when it is answered. image/berth-asks computes it the same way.
func AskID(entry string) string {
	sum := sha256.Sum256([]byte(entry))
	return hex.EncodeToString(sum[:])[:12]
}

// AskKind is what an entry is.
func AskKind(entry string) string {
	switch {
	case entry == AskModeOff:
		return "off"
	case strings.HasPrefix(entry, "@"):
		return "preset"
	case strings.Contains(entry, "/"):
		return "range"
	}
	if _, err := netip.ParseAddr(entry); err == nil {
		return "address"
	}
	return "name"
}

// orgConfig is a file of an org's config folder, by the name the container reads it under.
func orgConfig(s System, org, container string) string {
	return path.Join(s.OrgsDir(), org, "config", path.Base(container))
}

// DenyFile, OnceFile and RequestsFile are where an org's answers and requests are on the host.
func DenyFile(s System, org string) string { return orgConfig(s, org, contract.FirewallDeny) }

// OnceFile is firewall.once.
func OnceFile(s System, org string) string { return orgConfig(s, org, contract.FirewallOnce) }

// RequestsFile is firewall.requests.
func RequestsFile(s System, org string) string { return orgConfig(s, org, contract.FirewallRequests) }

// Timed is a line of firewall.once ("<expiry> <entry>") or firewall.requests ("<time> <entry>").
type Timed struct {
	At    int64
	Entry string
}

// TimedLines reads such a file's lines; one that isn't a time and an entry is left out.
func TimedLines(content []byte) []Timed {
	var out []Timed
	for _, l := range lines(content) {
		at, entry, ok := strings.Cut(l, " ")
		n, err := strconv.ParseInt(at, 10, 64)
		if ok && err == nil && n > 0 && entry != "" {
			out = append(out, Timed{At: n, Entry: entry})
		}
	}
	return out
}

// FirewallMode is the mode a firewall.txt leaves in force: "on" unless its last mode line says
// "off", read as init-firewall.sh reads it.
func FirewallMode(content []byte) string {
	mode := "on"
	for _, l := range lines(content) {
		l, _, _ = strings.Cut(l, "#")
		switch strings.Join(strings.Fields(l), " ") {
		case "mode off":
			mode = "off"
		case "mode on":
			mode = "on"
		}
	}
	return mode
}

// Listed is whether firewall.txt allows an entry by its own lines: the line itself, or for a name, a
// listed domain it is under. What a preset or berth's base list allows isn't seen here: the
// recorder forgets those, from what is in force in the container.
func Listed(content []byte, entry string) bool {
	if entry == AskModeOff {
		return FirewallMode(content) == "off"
	}
	for _, l := range lines(content) {
		l, _, _ = strings.Cut(l, "#")
		l = strings.TrimSpace(l)
		if strings.EqualFold(l, entry) {
			return true
		}
		if AskKind(entry) == "name" {
			if d := strings.ToLower(strings.TrimPrefix(l, "*.")); d != "" && strings.HasSuffix(strings.ToLower(entry), "."+d) {
				return true
			}
		}
	}
	return false
}

var (
	askName   = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)+$`)
	askEntry  = regexp.MustCompile(`^(mode off|@[a-z0-9_-]{1,32}|(\*\.)?[A-Za-z0-9_]([A-Za-z0-9_.-]{0,251}[A-Za-z0-9_])?|[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?)$`)
	allDigits = regexp.MustCompile(`^[0-9.]+$`)
)

// record is one line of the recorder's file: its first says when it last looked, the rest are
// refused hosts.
type record struct {
	Recorder int      `json:"recorder"`
	Updated  int64    `json:"updated"`
	Dropped  int      `json:"dropped"`
	Entry    string   `json:"entry"`
	Ports    []int    `json:"ports"`
	Via      []string `json:"via"`
	Count    int      `json:"count"`
	First    int64    `json:"first"`
	Last     int64    `json:"last"`
}

// asksScript prints the recorder's file, or "absent" when the image has no recorder, then the
// container's clock: without that last line, nothing is concluded.
const asksScript = "if [ -f " + contract.AsksFile + " ]; then head -c 262144 " + contract.AsksFile +
	"; elif ! command -v " + contract.AsksScript + " >/dev/null 2>&1; then echo absent; fi; echo; date +%s"

// AsksArgs is the command that reads an org's recorded refusals.
func AsksArgs(org string) []string {
	return []string{"docker", "exec", contract.Container(org), "sh", "-c", asksScript}
}

// refusals reads the recorder's file from the running container.
func refusals(ctx context.Context, s System, org string) (recording *bool, dropped int, out []record) {
	raw, err := s.CaptureRaw(ctx, true, AsksArgs(org)...)
	if err != nil {
		return nil, 0, nil
	}
	ls := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	now, err := strconv.ParseInt(ls[len(ls)-1], 10, 64)
	if err != nil {
		return nil, 0, nil
	}
	ok := false
	for _, l := range ls[:len(ls)-1] {
		var r record
		if len(l) > asksReadMax || json.Unmarshal([]byte(l), &r) != nil {
			continue
		}
		if r.Recorder != 0 {
			ok, dropped = now-r.Updated <= recorderStale, max(r.Dropped, 0)
			continue
		}
		// Only a plain host is asked about, whatever the file says.
		if len(r.Entry) > 253 || len(out) >= AsksMax {
			continue
		}
		ip, err := netip.ParseAddr(r.Entry)
		if (err != nil || !ip.Is4()) && (!askName.MatchString(r.Entry) || allDigits.MatchString(r.Entry)) {
			continue
		}
		out = append(out, r)
	}
	return &ok, dropped, out
}

// GetAsks is `fw <org> asks`: the open asks, the newest first, all of them or the first AsksShown.
// An ask is open until the entry is allowed or denied; nothing times out into either.
func GetAsks(ctx context.Context, s System, org string, all bool) (Asks, error) {
	if err := NeedOrg(s, org); err != nil {
		return Asks{Schema: "berth.firewall-asks/v1", Org: org, Asks: []Ask{}}, err
	}
	return AsksOf(ctx, s, org, all, Running(ctx, s, org)), nil
}

// AsksOf is GetAsks for a caller that already knows whether the org's container runs.
func AsksOf(ctx context.Context, s System, org string, all, running bool) Asks {
	out := Asks{Schema: "berth.firewall-asks/v1", Org: org, Asks: []Ask{}}
	read := func(p string) []byte { b, _ := s.ReadFile(p); return b }
	conf := read(FirewallFile(s, org))
	denied := map[string]bool{}
	for _, l := range lines(read(DenyFile(s, org))) {
		denied[l] = true
	}
	now := time.Now().Unix()
	for _, o := range TimedLines(read(OnceFile(s, org))) {
		if o.At > now {
			denied[o.Entry] = true // answered: closed while it lasts
		}
	}
	var records []record
	if running {
		out.Recording, out.Dropped, records = refusals(ctx, s, org)
	}

	asks := map[string]*Ask{}
	via := map[string][]string{} // an address: the listed names the egress proxy refused it for
	var order []string
	add := func(entry, source string, count int, first, last int64, ports []int) {
		if denied[entry] || Listed(conf, entry) {
			return
		}
		a := asks[entry]
		if a == nil {
			a = &Ask{ID: AskID(entry), Entry: entry, Kind: AskKind(entry), Sources: []string{}, Ports: []int{}, Answers: AskAnswers}
			asks[entry] = a
			order = append(order, entry)
		}
		if !slices.Contains(a.Sources, source) {
			a.Sources = append(a.Sources, source)
		}
		a.Count += max(count, 1)
		if f := stamp(first); a.First == "" || f < a.First {
			a.First = f
		}
		if l := stamp(last); l > a.Last {
			a.Last = l
		}
		for _, p := range ports {
			if p > 0 && p < 65536 && !slices.Contains(a.Ports, p) && len(a.Ports) < 8 {
				a.Ports = append(a.Ports, p)
			}
		}
	}
	// What a caller asked for first: it is the fewer, and someone is waiting on it.
	for _, r := range TimedLines(read(RequestsFile(s, org))) {
		if askEntry.MatchString(r.Entry) {
			add(r.Entry, "requested", 1, r.At, r.At, nil)
		}
	}
	requested := len(order)
	for _, r := range records {
		add(r.Entry, "refused", r.Count, r.First, r.Last, r.Ports)
		if a := asks[r.Entry]; a != nil && a.Kind == "address" {
			for _, v := range r.Via {
				if len(v) <= 253 && askName.MatchString(v) && !allDigits.MatchString(v) && !slices.Contains(via[r.Entry], v) && len(via[r.Entry]) < 8 {
					via[r.Entry] = append(via[r.Entry], v)
				}
			}
		}
	}
	sort.SliceStable(order[requested:], func(i, j int) bool { return asks[order[requested+i]].Last > asks[order[requested+j]].Last })
	for _, e := range order {
		a := asks[e]
		a.Flags = askFlags(a.Entry, a.Kind)
		if len(via[e]) > 0 {
			a.Flags = append(a.Flags, AskFlag{"via", "what " + strings.Join(via[e], ", ") + " resolves to: the egress proxy reaches a listed name at a private address only once that address is listed too"})
		}
		if why := NotAskable(a.Entry); why != "" {
			a.Flags = append(a.Flags, AskFlag{"owner-only", why + ": it can't be allowed once or always, only denied; to allow it, the owner adds it with " +
				Tool + " fw " + org + " allow " + a.Entry})
			a.Answers = []string{"deny"}
		}
		a.Question = question(org, a)
		out.Asks = append(out.Asks, *a)
	}
	if !all && len(out.Asks) > AsksShown {
		out.More = len(out.Asks) - AsksShown
		out.Asks = out.Asks[:AsksShown]
	}
	return out
}

func stamp(unix int64) string { return time.Unix(max(unix, 0), 0).UTC().Format(time.RFC3339) }

// question is an ask in words.
func question(org string, a *Ask) string {
	what := a.Entry
	switch a.Kind {
	case "off":
		what = "everything (the firewall off)"
	case "name":
		what = a.Entry + " (and every name under it)"
	}
	var why []string
	if slices.Contains(a.Sources, "refused") {
		t := fmt.Sprintf("the firewall refused it %d time", a.Count)
		if a.Count != 1 {
			t += "s"
		}
		if len(a.Ports) > 0 {
			var ps []string
			for _, p := range a.Ports {
				ps = append(ps, strconv.Itoa(p))
			}
			t += ", port " + strings.Join(ps, ", ")
		}
		why = append(why, t+", last at "+a.Last)
	}
	if slices.Contains(a.Sources, "requested") {
		why = append(why, "a caller that may not widen the firewall asked for it")
	}
	if !slices.Contains(a.Answers, "always") {
		return fmt.Sprintf("%s can't be allowed as an ask, only denied: it would allow names nobody asked about. %s. To allow it, the owner adds it directly with %s fw %s allow %s.",
			a.Entry, capitalized(strings.Join(why, "; ")), Tool, org, a.Entry)
	}
	return fmt.Sprintf("Let %s reach %s? %s.", org, what, capitalized(strings.Join(why, "; ")))
}

func capitalized(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// sharedParents are domains each name under which is anyone's to run: allowing one allows them all.
var sharedParents = []string{
	"amazonaws.com", "appspot.com", "azurewebsites.net", "cloudfront.net", "cloudfunctions.net",
	"core.windows.net", "deno.dev", "firebaseapp.com", "firebaseio.com", "fly.dev", "github.io",
	"gitlab.io", "herokuapp.com", "netlify.app", "ngrok.app", "ngrok.io", "ngrok-free.app",
	"ondigitalocean.app", "onrender.com", "pages.dev", "pipedream.net", "r2.dev", "railway.app",
	"run.app", "storage.googleapis.com", "trycloudflare.com", "vercel.app", "web.app", "workers.dev",
}

// uploadHosts take data from anyone with an account, or none, or are anyone's to run: a name under
// one can be someone else's.
var uploadHosts = append([]string{
	"discord.com", "discordapp.com", "file.io", "gist.github.com", "hooks.slack.com", "paste.ee",
	"pastebin.com", "requestbin.com", "sentry.io", "statsig.com", "api.telegram.org", "transfer.sh",
	"webhook.site",
}, sharedParents...)

// knownHosts are names an org commonly reaches: one nearly the same as one of them is worth a look.
var knownHosts = []string{
	"api.anthropic.com", "api.github.com", "crates.io", "files.pythonhosted.org", "ghcr.io",
	"github.com", "go.dev", "nodejs.org", "proxy.golang.org", "pypi.org", "raw.githubusercontent.com",
	"registry-1.docker.io", "registry.npmjs.org", "registry.yarnpkg.com", "rubygems.org",
	"static.crates.io", "static.rust-lang.org", "sum.golang.org",
}

var publicResolvers = []string{"1.0.0.1", "1.1.1.1", "8.8.4.4", "8.8.8.8", "9.9.9.9", "149.112.112.112", "208.67.220.220", "208.67.222.222"}

func underDomain(name, domain string) bool {
	return name == domain || strings.HasSuffix(name, "."+domain)
}

func askFlags(entry, kind string) []AskFlag {
	flags := []AskFlag{}
	flag := func(code, text string) { flags = append(flags, AskFlag{code, text}) }
	switch kind {
	case "off":
		flag("off", "this opens everything, not one host")
	case "address", "range":
		p, err := netip.ParsePrefix(entry)
		if err != nil {
			ip, ipErr := netip.ParseAddr(entry)
			if ipErr != nil {
				return flags
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		ip := p.Addr()
		if ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
			flag("private", "an address on the host's, the org's or a private network")
		}
		if slices.ContainsFunc(publicResolvers, func(r string) bool { return p.Contains(netip.MustParseAddr(r)) }) {
			flag("resolver", "a DNS resolver: data can leave in the lookups sent to it")
		}
		if p.Bits() < 24 {
			flag("broad", "a wide range: "+strconv.Itoa(1<<min(32-p.Bits(), 31))+" addresses")
		}
		if kind == "address" {
			flag("address", "a bare address: berth can't tell whose it is")
		}
	case "name":
		name := strings.ToLower(strings.TrimPrefix(entry, "*."))
		labels := strings.Split(name, ".")
		if len(labels) == 1 {
			flag("broad", "every name under a top-level domain")
		}
		if slices.ContainsFunc(labels, func(l string) bool { return strings.HasPrefix(l, "xn--") }) {
			flag("punycode", "a name written in another script: it may look like one it isn't")
		}
		if slices.ContainsFunc(labels, randomLabel) {
			flag("random", "a long or random-looking label: the name itself may carry data")
		}
		for _, k := range knownHosts {
			if name != k && distance(name, k) <= 2 && !underDomain(name, k) {
				flag("lookalike", "nearly the same as "+k+", which it isn't")
				break
			}
		}
		if slices.ContainsFunc(uploadHosts, func(h string) bool { return underDomain(name, h) }) {
			flag("uploads", "takes data from anyone, or is anyone's to run: data can be sent out through it")
		}
	}
	return flags
}

// NotAskable says why an entry can't be asked for, or is "": an ask is for one host, by its exact
// name or a single address, as the recorder names what it refused. A wildcard, a preset, a range,
// or a name that is a public or shared suffix (or a parent of one) would allow names nobody asked
// about, and only the owner adds those.
func NotAskable(entry string) string {
	switch AskKind(entry) {
	case "off", "address":
		return ""
	case "preset":
		return "a preset allows many hosts"
	case "range":
		return "a range allows many addresses"
	}
	name := strings.ToLower(entry)
	if strings.HasPrefix(name, "*.") {
		return "a wildcard allows every name under it"
	}
	suffix := func(n string) bool { ps, _ := publicsuffix.PublicSuffix(n); return ps == n }
	if suffix(name) || suffix("x."+name) ||
		slices.ContainsFunc(sharedParents, func(p string) bool { return underDomain(p, name) }) {
		return "a public or shared domain: every name under it is someone else's"
	}
	if !askName.MatchString(name) {
		return "not a host name"
	}
	return ""
}

// randomLabel is a label longer than a person would name a host, or mixing digits and letters the
// way an encoded value does.
func randomLabel(l string) bool {
	if len(l) >= 30 {
		return true
	}
	if len(l) < 16 || strings.Contains(l, "-") {
		return false
	}
	digits := 0
	for _, c := range l {
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	return digits >= 4 && len(l)-digits >= 4
}

// distance is the edit distance of two names (insert, delete, change, swap).
func distance(a, b string) int {
	if len(a) > len(b)+2 || len(b) > len(a)+2 {
		return 3
	}
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}

// OrgAsks is GET /v1/asks: the open asks of every org that has one, or whose refusals aren't being
// recorded.
type OrgAsks struct {
	Schema string `json:"schema"` // "berth.asks/v1"
	Orgs   []Asks `json:"orgs"`
}

// GetAllAsks reads every org on this host. One that can't be read is left out.
func GetAllAsks(ctx context.Context, s System) (OrgAsks, error) {
	out := OrgAsks{Schema: "berth.asks/v1", Orgs: []Asks{}}
	for _, o := range s.OrgDirs() {
		a, err := GetAsks(ctx, s, o, false)
		if err != nil || (len(a.Asks) == 0 && (a.Recording == nil || *a.Recording)) {
			continue
		}
		out.Orgs = append(out.Orgs, a)
	}
	return out, ctx.Err()
}
