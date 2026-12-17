package image

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/berth/internal/ops"
)

// asksDriver runs image/berth-asks' own functions over a directory of fake files: argv[1] is the
// script, argv[2] the directory. What the kernel would answer is in kernel.json there.
const asksDriver = `
const fs = require('fs'), path = require('path');
const asks = require(process.argv[1]);
const dir = process.argv[2], at = (f) => path.join(dir, f);
const paths = { asks: at('asks.jsonl'), log: at('dns-refused.log'), egress: at('egress-refused.log'), effective: at('effective'), resolv: at('resolv'),
  deny: at('deny'), once: at('once'), requests: at('requests'), org: at('org'), told: dir };
const step = JSON.parse(fs.readFileSync(0, 'utf8'));
const fw = { refused: () => step.addresses || [], allowed: () => (ip) => (step.allowed || []).includes(ip),
  listed: () => (ip) => (step.listed || []).includes(ip) };
if (step.op === 'pass') {
  const state = asks.load(paths.asks), taken = state.taken || [];
  for (const t of step.passes) {
    for (const [f, c] of Object.entries(t.files || {})) fs.writeFileSync(at(f), c);
    for (const [f, c] of Object.entries(t.append || {})) fs.appendFileSync(at(f), c);
    for (const f of t.rotate || []) fs.renameSync(at(f), at(f + '.1'));
    for (const [f, c] of Object.entries(t.after || {})) fs.writeFileSync(at(f), c);
    asks.pass(state, taken, t.now, paths, fw);
    asks.save(paths.asks, state);
  }
  process.stdout.write(JSON.stringify({ meta: state.meta, records: [...state.records.values()] }));
} else if (step.op === 'hook') {
  process.stdout.write(JSON.stringify({ said: step.events.map((e) => asks.message(e.event, e.now, paths)) }));
} else if (step.op === 'list') {
  process.stdout.write(JSON.stringify({ said: [asks.list(step.now, paths)] }));
} else {
  process.stdout.write(JSON.stringify({ said: step.ids.map(asks.askID) }));
}
`

type askRecord struct {
	Entry string   `json:"entry"`
	Kind  string   `json:"kind"`
	Ports []int    `json:"ports"`
	Via   []string `json:"via"`
	Count int      `json:"count"`
}

type asksOut struct {
	Meta struct {
		Dropped int   `json:"dropped"`
		Updated int64 `json:"updated"`
	} `json:"meta"`
	Records []askRecord `json:"records"`
	Said    []string    `json:"said"`
}

func driveAsks(t *testing.T, state string, step map[string]any) asksOut {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node")
	}
	script, err := filepath.Abs(filepath.Join(dir, "berth-asks"))
	if err != nil {
		t.Fatal(err)
	}
	in, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("node", "-e", asksDriver, script, state)
	c.Stdin = strings.NewReader(string(in))
	var out, errb strings.Builder
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		t.Fatalf("%v\n%s", err, errb.String())
	}
	var res asksOut
	if err := json.Unmarshal([]byte(out.String()), &res); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	return res
}

func entries(records []askRecord) string {
	var out []string
	for _, r := range records {
		out = append(out, r.Entry)
	}
	return strings.Join(out, " ")
}

func refusedLines(names ...string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString("2026-12-16T14:00:00+0000 A " + n + "\n")
	}
	return b.String()
}

const inForce = "mode on\naddresses recorded\nname pypi.org\nname *.allowed.example\n"

// TestAsksRecord: what the recorder keeps of the refused lookups and addresses: one record per
// host, only plain hosts, nothing that is allowed by now, and nothing while narrowed or off.
func TestAsksRecord(t *testing.T) {
	state := t.TempDir()
	res := driveAsks(t, state, map[string]any{"op": "pass",
		"addresses": []any{[]any{"203.0.113.7", 443}, []any{"198.51.100.1", 22}, []any{"127.0.0.1", 80}, []any{"224.0.0.251", 5353}},
		"allowed":   []string{"198.51.100.1"},
		"passes": []any{
			map[string]any{"now": 100, "files": map[string]string{"effective": inForce, "resolv": "nameserver 127.0.0.11\nsearch corp.example lan\n",
				"dns-refused.log": refusedLines("files.example.com", "Files.Example.Com", "_https._tcp.srv.example.com",
					// Allowed already, or not a host to ask about.
					"pypi.org", "api.allowed.example", "localhost", "intranet", "1.0.0.127.in-addr.arpa", "printer.local",
					"files.example.com.corp.example", "bad name.example", "$(id).example", "x;rm.example", "a..b", "-x.example",
					strings.Repeat("a", 64)+".example")}},
			map[string]any{"now": 102, "append": map[string]string{"dns-refused.log": refusedLines("files.example.com")}},
		}})
	if got := entries(res.Records); got != "files.example.com srv.example.com 203.0.113.7" {
		t.Errorf("records: %s", got)
	}
	if r := res.Records[0]; r.Count != 2 || r.Kind != "name" {
		t.Errorf("one host, one record: %+v", r)
	}
	if r := res.Records[2]; r.Kind != "address" || len(r.Ports) != 1 || r.Ports[0] != 443 {
		t.Errorf("the address: %+v", r)
	}
	if res.Meta.Updated != 102 || res.Meta.Dropped != 0 {
		t.Errorf("meta: %+v", res.Meta)
	}

	// Allowed since: forgotten. The log rotated: nothing lost, nothing twice.
	res = driveAsks(t, state, map[string]any{"op": "pass", "passes": []any{
		map[string]any{"now": 200, "files": map[string]string{"effective": inForce + "name example.com\n"},
			"append": map[string]string{"dns-refused.log": refusedLines("before.example.net")},
			"rotate": []string{"dns-refused.log"}, "after": map[string]string{"dns-refused.log": refusedLines("after.example.net")}},
	}})
	if got := entries(res.Records); got != "203.0.113.7 before.example.net after.example.net" {
		t.Errorf("after an allow and a rotation: %s", got)
	}

	for _, mode := range []string{"narrowed", "off"} {
		res = driveAsks(t, state, map[string]any{"op": "pass", "addresses": []any{[]any{"203.0.113.9", 443}}, "passes": []any{
			map[string]any{"now": 300, "files": map[string]string{"effective": "mode " + mode + "\n"},
				"append": map[string]string{"dns-refused.log": refusedLines(mode + ".example.net")}},
		}})
		if got := entries(res.Records); got != "203.0.113.7 before.example.net after.example.net" {
			t.Errorf("%s: %s", mode, got)
		}
	}
}

// TestAsksLimits: only so many new hosts a minute and so many records at all; a full file makes
// room only by dropping one long unseen, and what isn't recorded is counted.
func TestAsksLimits(t *testing.T) {
	name := func(prefix string, n int) []string {
		var out []string
		for i := range n {
			out = append(out, prefix+string(rune('a'+i/26))+string(rune('a'+i%26))+".example")
		}
		return out
	}
	state := t.TempDir()
	log := func(now int, names []string) map[string]any {
		return map[string]any{"now": now, "append": map[string]string{"dns-refused.log": refusedLines(names...)}}
	}
	passes := []any{
		map[string]any{"now": 0, "files": map[string]string{"effective": inForce, "dns-refused.log": ""}},
		log(1000, name("a", 30)),
	}
	for i, p := range []string{"b", "c", "d", "e"} {
		passes = append(passes, log(1100+100*i, name(p, 20)))
	}
	passes = append(passes, log(1500, name("f", 1)))
	res := driveAsks(t, state, map[string]any{"op": "pass", "passes": passes})
	if len(res.Records) != 100 || res.Meta.Dropped != 11 {
		t.Errorf("%d records, %d dropped", len(res.Records), res.Meta.Dropped)
	}
	res = driveAsks(t, state, map[string]any{"op": "pass", "passes": []any{log(9000, []string{"late.example"})}})
	if len(res.Records) != 100 || !strings.Contains(entries(res.Records), "late.example") {
		t.Errorf("a stale record didn't give way: %d", len(res.Records))
	}
}

// TestAsksTell: the hook tells a session once about what was just refused; the list says what
// became of each. The ids are berth's (ops.AskID).
func TestAsksTell(t *testing.T) {
	state := t.TempDir()
	driveAsks(t, state, map[string]any{"op": "pass", "passes": []any{
		map[string]any{"now": 1000, "files": map[string]string{"effective": inForce, "org": "acme\n",
			"dns-refused.log": refusedLines("files.example.com", "no.example.com")}},
	}})
	if err := os.WriteFile(filepath.Join(state, "deny"), []byte("no.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	event := func(session string, response string) map[string]any {
		return map[string]any{"now": 1001, "event": map[string]any{"session_id": session, "tool_response": response, "duration_ms": 500}}
	}
	res := driveAsks(t, state, map[string]any{"op": "hook", "events": []any{
		event("s1", "curl: Could not resolve host"), event("s1", "ok"), event("../../s2", "ok"),
	}})
	want := "files.example.com refused, owner asked (ask " + ops.AskID("files.example.com") + ")"
	for i, said := range res.Said {
		if (i == 1) != (said == "") {
			t.Errorf("event %d: %q", i, said)
		}
		if i != 1 && (!strings.Contains(said, want) || !strings.Contains(said, "no.example.com refused, and the owner has said no")) {
			t.Errorf("event %d: %q", i, said)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "berth-asks-told-s2")); err != nil {
		t.Errorf("the session's id named a file elsewhere: %v", err)
	}

	list := driveAsks(t, state, map[string]any{"op": "list", "now": 1002}).Said[0]
	for _, w := range []string{ops.AskID("files.example.com") + "  refused  files.example.com", "the owner is asked", "the owner said no"} {
		if !strings.Contains(list, w) {
			t.Errorf("no %q in:\n%s", w, list)
		}
	}
	list = driveAsks(t, state, map[string]any{"op": "list", "now": 5000}).Said[0]
	if !strings.Contains(list, "not being recorded") || !strings.Contains(list, "berth fw allow acme <host>") {
		t.Errorf("a stopped recorder:\n%s", list)
	}

	entries := []string{"files.example.com", "mode off", "203.0.113.7"}
	for i, id := range driveAsks(t, state, map[string]any{"op": "ids", "ids": entries}).Said {
		if id != ops.AskID(entries[i]) {
			t.Errorf("%s: %s, berth says %s", entries[i], id, ops.AskID(entries[i]))
		}
	}
}

func connectLines(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("2026-12-16T14:00:00+0000 " + l + "\n")
	}
	return b.String()
}

// TestAsksRecordProxy: a CONNECT the egress proxy refused is an ask like a refused lookup: the host
// and how often, only a plain name or address, nothing already allowed, and what was denied too.
func TestAsksRecordProxy(t *testing.T) {
	state := t.TempDir()
	res := driveAsks(t, state, map[string]any{"op": "pass", "allowed": []string{"198.51.100.1"}, "passes": []any{
		map[string]any{"now": 100, "files": map[string]string{"effective": inForce + "proxy up\n", "resolv": "nameserver 127.0.0.11\nsearch corp.example\n",
			"egress-refused.log": connectLines("CONNECT files.example.com 443", "CONNECT api.corp.example 443", "CONNECT Files.Example.Com 8443", "DENIED no.example.com 443",
				"CONNECT 203.0.113.7 443", "CONNECT 198.51.100.1 443", "CONNECT 127.0.0.1 80",
				// Already allowed, and not hosts to ask about.
				"CONNECT pypi.org 443", "CONNECT api.allowed.example 443", "CONNECT localhost 443", "CONNECT intranet 443",
				"CONNECT bad..name.example 443", "CONNECT $(id).example 443", "GET files.example.net 443", "CONNECT")}},
		map[string]any{"now": 102, "append": map[string]string{"egress-refused.log": connectLines("CONNECT files.example.com 443")}},
	}})
	// A CONNECT host is what the program asked for: a search domain never expanded it.
	if got := entries(res.Records); got != "files.example.com api.corp.example no.example.com 203.0.113.7" {
		t.Errorf("records: %s", got)
	}
	if r := res.Records[0]; r.Count != 2 || r.Kind != "name" {
		t.Errorf("one host, one record: %+v", r)
	}
	if r := res.Records[3]; r.Kind != "address" || len(r.Ports) != 1 || r.Ports[0] != 443 {
		t.Errorf("the address: %+v", r)
	}

	// Allowed since: forgotten. While narrowed or off nothing is taken. The log rotated: nothing lost.
	res = driveAsks(t, state, map[string]any{"op": "pass", "passes": []any{
		map[string]any{"now": 200, "files": map[string]string{"effective": inForce + "name example.com\n"},
			"append": map[string]string{"egress-refused.log": connectLines("CONNECT before.example.net 443")},
			"rotate": []string{"egress-refused.log"}, "after": map[string]string{"egress-refused.log": connectLines("CONNECT after.example.net 443")}},
	}})
	// example.com is allowed now: what was refused under it is gone.
	if got := entries(res.Records); got != "api.corp.example 203.0.113.7 before.example.net after.example.net" {
		t.Errorf("after an allow and a rotation: %s", got)
	}
	for _, mode := range []string{"narrowed", "off"} {
		res = driveAsks(t, state, map[string]any{"op": "pass", "passes": []any{
			map[string]any{"now": 300, "files": map[string]string{"effective": "mode " + mode + "\n"},
				"append": map[string]string{"egress-refused.log": connectLines("CONNECT " + mode + ".example.net 443")}},
		}})
		if strings.Contains(entries(res.Records), mode+".example.net") {
			t.Errorf("%s: %s", mode, entries(res.Records))
		}
	}
}

// TestAsksProxyDown: berth-asks says when the egress proxy isn't running.
func TestAsksProxyDown(t *testing.T) {
	state := t.TempDir()
	driveAsks(t, state, map[string]any{"op": "pass", "passes": []any{
		map[string]any{"now": 1000, "files": map[string]string{"effective": "mode on\nproxy down\n", "org": "acme\n"}},
	}})
	res := driveAsks(t, state, map[string]any{"op": "list", "now": 1001})
	if !strings.Contains(res.Said[0], "egress proxy is not running") {
		t.Errorf("list: %q", res.Said[0])
	}
}

// TestAsksRecordPrivate: a listed name the egress proxy refused because it resolves to a private
// address is an ask for that address, naming the listed host; dnsmasq has the address in its set
// already, so only the owner listing the address itself (allowed-direct) answers it.
func TestAsksRecordPrivate(t *testing.T) {
	state := t.TempDir()
	res := driveAsks(t, state, map[string]any{"op": "pass", "allowed": []string{"10.20.0.5", "10.20.0.7"}, "listed": []string{"10.20.0.7"}, "passes": []any{
		map[string]any{"now": 100, "files": map[string]string{"effective": inForce + "name registry.corp.example\nproxy up\n", "org": "acme\n",
			"egress-refused.log": connectLines("PRIVATE 10.20.0.5 443 registry.corp.example", "PRIVATE 10.20.0.6 443 $(id).example",
				"PRIVATE 10.20.0.7 443 listed.corp.example", "PRIVATE 127.0.0.1 443 registry.corp.example", "PRIVATE registry.corp.example 443 x.example")}},
	}})
	if got := entries(res.Records); got != "10.20.0.5" {
		t.Fatalf("records: %s", got)
	}
	if r := res.Records[0]; r.Kind != "address" || len(r.Ports) != 1 || r.Ports[0] != 443 || len(r.Via) != 1 || r.Via[0] != "registry.corp.example" {
		t.Errorf("the address: %+v", r)
	}
	list := driveAsks(t, state, map[string]any{"op": "list", "now": 101})
	if !strings.Contains(list.Said[0], "10.20.0.5:443 (what registry.corp.example resolves to)") {
		t.Errorf("list: %q", list.Said[0])
	}
	res = driveAsks(t, state, map[string]any{"op": "pass", "allowed": []string{"10.20.0.5"}, "listed": []string{"10.20.0.5"}, "passes": []any{
		map[string]any{"now": 200},
	}})
	if got := entries(res.Records); got != "" {
		t.Errorf("listed since, still recorded: %s", got)
	}
}
