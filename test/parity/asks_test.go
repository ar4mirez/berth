package parity

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/berth/internal/ops"
)

// askLines is what the container's recorder file reads as, with the clock after it: seen is how
// long ago the recorder last wrote.
func askLines(seen time.Duration, entries ...string) string {
	now := time.Now().Unix()
	out := fmt.Sprintf(`{"recorder":1,"updated":%d,"dropped":0}`+"\n", now-int64(seen.Seconds()))
	for i, e := range entries {
		b, _ := json.Marshal(map[string]any{"entry": e, "kind": "name", "ports": []int{}, "count": 2, "first": now - 60, "last": now - 10 - int64(i)})
		out += string(b) + "\n"
	}
	return out + "\n" + strconv.FormatInt(now, 10) + "\n"
}

// TestBerthAsks: `fw <org> asks` and `answer` are berth's own. What the recorder writes is
// checked here as hostile, and an answer changes only the files it should. What the container's
// recorder and firewall do with them is the image's to test (test/image/firewall_asks.sh).
func TestBerthAsks(t *testing.T) {
	const (
		conf     = "state/orgs/acme/config/firewall.txt"
		denyFile = "state/orgs/acme/config/firewall.deny"
		onceFile = "state/orgs/acme/config/firewall.once"
		reqFile  = "state/orgs/acme/config/firewall.requests"
	)
	owned := merge(twoOrgs, map[string]File{
		"state/orgs/acme/org.env": {Content: "MANAGER=berth\n" + acmeEnv},
		conf:                      {Content: "mode on\npypi.org\n"},
	})
	recorded := func(content string) Rule {
		return Rule{Bin: "docker", Match: `if \[ -f /run/berth-asks/asks\.jsonl \]`, Stdout: content}
	}
	// What a hostile name would have to get past: an escape, a space, a shell, a line of its own.
	hostile := []string{"evil\x1b[31m.example", "a b.example", "$(id).example", "x.example\nmode off", "UPPER.example", "localhost", "10.0.0.300", "-x.example"}
	refused := running("acme", recorded(askLines(0, append([]string{"files.example.com", "raw.githubusercontent.co"}, hostile...)...)),
		Rule{Bin: "docker", Match: `cat /run/firewall\.status$`, Stdout: "on 4\n"})
	id := ops.AskID

	t.Run("list", func(t *testing.T) {
		r := run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "asks"}, Files: owned, Rules: refused})
		for _, want := range []string{id("files.example.com") + "  files.example.com  (refused 2x", id("raw.githubusercontent.co"),
			"! nearly the same as raw.githubusercontent.com, which it isn't", "answer <id> once|always|deny"} {
			if !strings.Contains(r.Stdout, want) {
				t.Errorf("no %q in:\n%s%s", want, r.Stdout, r.Stderr)
			}
		}
		for _, not := range []string{"\x1b", "a b.example", "$(id)", "mode off", "UPPER", "localhost", "300", "-x.example", "not recorded"} {
			if strings.Contains(r.Stdout, not) {
				t.Errorf("%q in:\n%q", not, r.Stdout)
			}
		}
	})

	t.Run("an address a listed name resolves to", func(t *testing.T) {
		now := time.Now().Unix()
		rec, _ := json.Marshal(map[string]any{"entry": "10.20.0.5", "kind": "address", "ports": []int{443}, "count": 1, "first": now - 5, "last": now - 5,
			"via": []string{"registry.corp.example", "$(id).example", "a b.example"}})
		content := fmt.Sprintf(`{"recorder":1,"updated":%d,"dropped":0}`+"\n%s\n\n%d\n", now, rec, now)
		rules := running("acme", recorded(content), Rule{Bin: "docker", Match: `cat /run/firewall\.status$`, Stdout: "on 4\n"})
		r := run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "asks"}, Files: owned, Rules: rules})
		if !strings.Contains(r.Stdout, id("10.20.0.5")+"  10.20.0.5:443") || !strings.Contains(r.Stdout, "! what registry.corp.example resolves to") {
			t.Errorf("no ask naming the listed host in:\n%s%s", r.Stdout, r.Stderr)
		}
		for _, not := range []string{"$(id)", "a b.example"} {
			if strings.Contains(r.Stdout, not) {
				t.Errorf("%q in:\n%q", not, r.Stdout)
			}
		}
	})

	t.Run("not recorded", func(t *testing.T) {
		for name, content := range map[string]string{
			"a stale recorder":           askLines(5 * time.Minute),
			"an image from before asks":  "absent\n\n" + strconv.FormatInt(time.Now().Unix(), 10) + "\n",
			"a recorder that wrote none": "\n" + strconv.FormatInt(time.Now().Unix(), 10) + "\n",
		} {
			rules := running("acme", recorded(content), Rule{Bin: "docker", Match: `cat /run/firewall\.status$`, Stdout: "on 4\n"})
			for _, args := range [][]string{{"fw", "acme", "asks"}, {"fw", "acme", "show"}} {
				r := run(t, Berth(berthBin), Scenario{Args: args, Files: owned, Rules: rules})
				if r.Exit != 0 || !strings.Contains(r.Stdout, "asks are not recorded") {
					t.Errorf("%s, %v: %d\n%s%s", name, args, r.Exit, r.Stdout, r.Stderr)
				}
			}
		}
	})

	t.Run("show", func(t *testing.T) {
		r := run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "show"}, Files: owned, Rules: refused})
		if !strings.Contains(r.Stdout, "2 waiting for your answer: <tool> fw acme asks") {
			t.Errorf("fw show: %s%s", r.Stdout, r.Stderr)
		}
	})

	answer := func(t *testing.T, files map[string]File, rules []Rule, entry, answer string) Result {
		t.Helper()
		return run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "answer", id(entry), answer}, Files: files, Rules: rules})
	}
	applied := `docker "exec" "claude-acme" "init-firewall.sh" "apply"`

	t.Run("always", func(t *testing.T) {
		r := answer(t, owned, refused, "files.example.com", "always")
		if r.Exit != 0 || !strings.Contains(treeLine(r, conf), `"mode on\npypi.org\nfiles.example.com\n"`) || !hasCall(r, applied) {
			t.Errorf("%d %s%s\n%s", r.Exit, r.Stdout, r.Stderr, treeLine(r, conf))
		}
	})

	t.Run("once", func(t *testing.T) {
		before := time.Now().Unix()
		r := answer(t, owned, refused, "files.example.com", "once")
		line := treeLine(r, onceFile)
		_, content, _ := strings.Cut(line, `"`)
		expiry, _, _ := strings.Cut(content, " ")
		n, _ := strconv.ParseInt(expiry, 10, 64)
		if r.Exit != 0 || !strings.Contains(line, ` files.example.com\n"`) || n < before+3600 || n > time.Now().Unix()+3600 ||
			strings.Contains(treeLine(r, conf), "files.example.com") || !hasCall(r, applied) {
			t.Errorf("%d %s%s\n%s\n%s", r.Exit, r.Stdout, r.Stderr, line, treeLine(r, conf))
		}
	})

	t.Run("once, an image that can't", func(t *testing.T) {
		r := answer(t, owned, append(refused, Rule{Bin: "docker", Match: `command -v berth-asks$`, Exit: 1}), "files.example.com", "once")
		if r.Exit == 0 || !strings.Contains(r.Stderr, "from before asks") || treeLine(r, onceFile) != "" {
			t.Errorf("%d %s%s", r.Exit, r.Stdout, r.Stderr)
		}
	})

	t.Run("deny", func(t *testing.T) {
		r := answer(t, owned, refused, "files.example.com", "deny")
		if r.Exit != 0 || !strings.Contains(treeLine(r, denyFile), `"files.example.com\n"`) ||
			strings.Contains(treeLine(r, conf), "files.example.com") || hasCall(r, applied) {
			t.Errorf("%d %s%s\n%s", r.Exit, r.Stdout, r.Stderr, treeLine(r, denyFile))
		}
		// And it is never asked again.
		again := withFile(owned, denyFile, File{Content: "files.example.com\n"})
		r = run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "asks"}, Files: again, Rules: refused})
		if strings.Contains(r.Stdout, "files.example.com") {
			t.Errorf("a denied host is asked again:\n%s", r.Stdout)
		}
	})

	// A refused lookup of a public suffix (co.uk) or of a parent of the PSL's *.compute.amazonaws.com
	// is shown, but allowing it would allow every name under it: only deny is taken.
	t.Run("a shared domain, only denied", func(t *testing.T) {
		shared := running("acme", recorded(askLines(0, "co.uk", "compute.amazonaws.com")),
			Rule{Bin: "docker", Match: `cat /run/firewall\.status$`, Stdout: "on 4\n"})
		r := run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "asks"}, Files: owned, Rules: shared})
		for _, want := range []string{id("co.uk") + "  co.uk  (refused 2x", id("compute.amazonaws.com") + "  compute.amazonaws.com  (refused 2x",
			"only denied", "fw acme allow co.uk", "fw acme allow compute.amazonaws.com"} {
			if !strings.Contains(r.Stdout, want) {
				t.Errorf("no %q in:\n%s%s", want, r.Stdout, r.Stderr)
			}
		}
		r = run(t, Berth(berthBin), Scenario{Args: []string{"--output", "json", "fw", "acme", "asks"}, Files: owned, Rules: shared})
		var doc ops.Asks
		if err := json.Unmarshal([]byte(r.Stdout), &doc); err != nil || len(doc.Asks) != 2 {
			t.Fatalf("%v: %s%s", err, r.Stdout, r.Stderr)
		}
		for _, q := range doc.Asks {
			if strings.Join(q.Answers, ",") != "deny" || strings.HasPrefix(q.Question, "Let ") ||
				!strings.Contains(q.Question, "can't be allowed as an ask, only denied") || !strings.Contains(q.Question, "refused it 2 times") ||
				!strings.Contains(q.Question, "fw acme allow "+q.Entry) {
				t.Errorf("%s: answers %v, question %q", q.Entry, q.Answers, q.Question)
			}
		}
		for _, h := range []string{"co.uk", "compute.amazonaws.com"} {
			for _, a := range []string{"once", "always"} {
				r := answer(t, owned, shared, h, a)
				if r.Exit == 0 || !strings.Contains(r.Stderr, "fw acme allow "+h) || !strings.Contains(treeLine(r, conf), `"mode on\npypi.org\n"`) ||
					treeLine(r, onceFile) != "" || hasCall(r, applied) {
					t.Errorf("%s %s: %d %s%s\n%s", h, a, r.Exit, r.Stdout, r.Stderr, treeLine(r, conf))
				}
			}
			r := answer(t, owned, shared, h, "deny")
			if r.Exit != 0 || !strings.Contains(treeLine(r, denyFile), `"`+h+`\n"`) {
				t.Errorf("%s deny: %d %s%s\n%s", h, r.Exit, r.Stdout, r.Stderr, treeLine(r, denyFile))
			}
		}
	})

	t.Run("a request to turn it off", func(t *testing.T) {
		files := withFile(owned, reqFile, File{Content: "1800000000 mode off\n"})
		r := answer(t, files, nothingRunning, "mode off", "always")
		if r.Exit != 0 || !strings.Contains(treeLine(r, conf), `"pypi.org\nmode off\n"`) || !strings.Contains(treeLine(r, reqFile), `""`) {
			t.Errorf("%d %s%s\n%s\n%s", r.Exit, r.Stdout, r.Stderr, treeLine(r, conf), treeLine(r, reqFile))
		}
	})

	t.Run("a request to turn it off, over an earlier off", func(t *testing.T) {
		files := withFile(withFile(owned, conf, File{Content: "mode off\npypi.org\nmode on\n"}), reqFile, File{Content: "1800000000 mode off\n"})
		r := answer(t, files, nothingRunning, "mode off", "always")
		if r.Exit != 0 || !strings.Contains(treeLine(r, conf), `"pypi.org\nmode off\n"`) {
			t.Errorf("%d %s%s\n%s", r.Exit, r.Stdout, r.Stderr, treeLine(r, conf))
		}
	})

	t.Run("on ends an off once", func(t *testing.T) {
		files := withFile(owned, onceFile, File{Content: "4000000000 mode off\n"})
		r := run(t, Berth(berthBin), Scenario{Args: []string{"fw", "acme", "on"}, Files: files, Rules: running("acme")})
		if r.Exit != 0 || !strings.Contains(treeLine(r, onceFile), `""`) {
			t.Errorf("%d %s%s\n%s", r.Exit, r.Stdout, r.Stderr, treeLine(r, onceFile))
		}
	})

	for name, c := range map[string]struct {
		args []string
		out  string
	}{
		"an unknown id":     {[]string{"fw", "acme", "answer", "000000000000", "always"}, "no open ask"},
		"a host, not an id": {[]string{"fw", "acme", "answer", "files.example.com", "always"}, "no open ask"},
		"no such answer":    {[]string{"fw", "acme", "answer", "000000000000", "yes"}, "once|always|deny"},
		"ccenv's org":       {[]string{"fw", "globex", "answer", "000000000000", "always"}, "is managed by ccenv"},
	} {
		t.Run(name, func(t *testing.T) {
			tool := Berth(berthBin)
			if name == "ccenv's org" {
				tool = BerthUnowned(berthBin)
			}
			r := run(t, tool, Scenario{Args: c.args, Files: owned, Rules: refused})
			if r.Exit == 0 || !strings.Contains(r.Stderr, c.out) || !strings.Contains(treeLine(r, conf), `"mode on\npypi.org\n"`) {
				t.Errorf("%d %s%s", r.Exit, r.Stdout, r.Stderr)
			}
		})
	}
}

// TestBerthAsksOwnerOnly: over MCP, which never has the admin scope, what would widen an org's
// firewall changes nothing and is filed as an ask; narrowing runs.
func TestBerthAsksOwnerOnly(t *testing.T) {
	const conf, reqFile = "state/orgs/acme/config/firewall.txt", "state/orgs/acme/config/firewall.requests"
	files := merge(twoOrgs, map[string]File{
		"state/orgs/acme/org.env":              {Content: "MANAGER=berth\n" + acmeEnv},
		conf:                                   {Content: "mode on\nprovider bedrock eu-west-1\npypi.org\nexample.org\n"},
		"state/orgs/acme/config/firewall.deny": {Content: "denied.example.com\n"},
	})
	cs, snap := mcpSession(t, files, nothingRunning, "--allow-writes")
	call := func(name string, args map[string]any) (string, bool) {
		args["org"] = "acme"
		s, text, isErr := callTool(t, cs, name, args)
		return s + text, isErr
	}
	entries := func(e ...string) map[string]any { return map[string]any{"entries": e} }
	for _, c := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"firewall_allow", entries("Files.example.com"), "the owner is asked"},
		{"firewall_allow", entries("*.example.net"), "can't be asked for"},
		{"firewall_allow", entries("github.io"), "can't be asked for"},
		{"firewall_allow", entries("amazonaws.com"), "can't be asked for"},
		{"firewall_allow", entries("com"), "can't be asked for"},
		{"firewall_allow", entries("co.uk"), "can't be asked for"},
		{"firewall_allow", entries("ok.example.net", "@node"), "can't be asked for"},
		{"firewall_allow", entries("203.0.113.0/24"), "can't be asked for"},
		{"firewall_allow", entries("0.0.0.0/0"), "can't be asked for"},
		{"firewall_allow", entries("pypi.org"), ""},
		{"firewall_off", map[string]any{}, "the owner is asked"},
		{"firewall_allow", entries("denied.example.com"), "has said no"},
		{"firewall_deny", entries("provider bedrock eu-west-1"), "may not widen"},
		{"firewall_deny", entries("mode on"), "may not widen"},
		{"firewall_allow", entries("a1.test", "a2.test", "a3.test", "a4.test", "a5.test", "a6.test", "a7.test", "a8.test", "a9.test"), "asks already wait"},
	} {
		if text, isErr := call(c.name, c.args); isErr != (c.want != "") || !strings.Contains(text, c.want) {
			t.Errorf("%s %v: isError %v, %s", c.name, c.args, isErr, text)
		}
	}
	// Narrowing is anyone's who may write.
	if text, isErr := call("firewall_deny", entries("example.org")); isErr {
		t.Errorf("deny: %s", text)
	}
	if text, isErr := call("firewall_on", map[string]any{}); isErr {
		t.Errorf("on: %s", text)
	}
	text, isErr := call("firewall_asks", map[string]any{})
	for _, want := range []string{`"entry":"files.example.com"`, `"entry":"mode off"`, `"sources":["requested"]`} {
		if isErr || !strings.Contains(text, want) {
			t.Errorf("firewall_asks: no %s in %s", want, text)
		}
	}
	for _, not := range []string{"example.net", "github.io", "amazonaws", `"com"`, "co.uk", "@node", "203.0.113", "0.0.0.0"} {
		if strings.Contains(text, not) {
			t.Errorf("firewall_asks: a refused request %s was filed: %s", not, text)
		}
	}
	if list, err := cs.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	} else {
		for _, tool := range list.Tools {
			if tool.Name == "firewall_answer" {
				t.Error("an MCP server offers firewall_answer")
			}
		}
	}
	r := snap()
	if got := treeLine(r, conf); !strings.Contains(got, `"provider bedrock eu-west-1\npypi.org\nmode on\n"`) {
		t.Errorf("firewall.txt: %s", got)
	}
	if got := treeLine(r, reqFile); strings.Contains(got, "denied.example.com") || strings.Contains(got, "a1.test") {
		t.Errorf("firewall.requests holds what was refused: %s", got)
	}
	audit := strings.Join(auditLines(t, r), "\n")
	for _, want := range []string{`firewall_allow|asked|`, `firewall_off|asked|`, `firewall_deny|ok|`} {
		if !strings.Contains(audit, want) {
			t.Errorf("the audit log lacks %s:\n%s", want, audit)
		}
	}
}

// TestBerthAsksFollow: GET /v1/asks/follow says each open ask, and that it closed once the owner
// answers: what a client that puts them in front of the owner reads (docs/api.md).
func TestBerthAsksFollow(t *testing.T) {
	files := merge(twoOrgs, map[string]File{
		"state/orgs/acme/org.env":                  {Content: "MANAGER=berth\n" + acmeEnv},
		"state/orgs/acme/config/firewall.txt":      {Content: "mode on\n"},
		"state/orgs/acme/config/firewall.requests": {Content: "1800000000 files.example.com\n"},
	})
	c, _, snap := apiSession(t, files, nothingRunning)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.Base+"/v1/asks/follow", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	lines := bufio.NewScanner(res.Body)
	next := func() (event, data string) {
		for lines.Scan() {
			if v, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				event = v
			}
			if v, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return event, v
			}
		}
		t.Fatalf("the stream ended: %v", lines.Err())
		return "", ""
	}
	id := ops.AskID("files.example.com")
	event, data := next()
	if event != "ask" || !strings.Contains(data, `"org":"acme"`) || !strings.Contains(data, `"id":"`+id+`"`) || !strings.Contains(data, `"sources":["requested"]`) {
		t.Errorf("%s %s", event, data)
	}
	if all, err := c.AsksAll(ctx); err != nil || len(all.Orgs) != 1 || all.Orgs[0].Asks[0].ID != id {
		t.Errorf("GET /v1/asks: %+v %v", all, err)
	}
	if _, err := c.FirewallAnswer(ctx, "acme", id, "always"); err != nil {
		t.Fatal(err)
	}
	if event, data = next(); event != "resolved" || data != `{"org":"acme","id":"`+id+`"}` {
		t.Errorf("%s %s", event, data)
	}
	if got := treeLine(snap(), "state/orgs/acme/config/firewall.txt"); !strings.Contains(got, "files.example.com") {
		t.Errorf("firewall.txt: %s", got)
	}
}
