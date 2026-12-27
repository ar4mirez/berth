package parity

import (
	"strings"
	"testing"
)

// TestBerthFwNarrow: `fw <org> narrow` and `unnarrow` are berth's own. They run the
// container's script, and narrow succeeds only when the container then says it is narrowed. What
// the script does with a list is the image's to test (test/image/firewall_narrow.sh).
func TestBerthFwNarrow(t *testing.T) {
	owned := withFile(twoOrgs, "state/orgs/acme/org.env", File{Content: "MANAGER=berth\n" + acmeEnv})
	status := func(line string) Rule {
		return Rule{Bin: "docker", Match: `cat /run/firewall\.status$`, Stdout: line + "\n"}
	}
	narrowList := Rule{Bin: "docker", Match: `cat /var/lib/berth-firewall/narrow$`,
		Stdout: "# berth fw narrow v1\nprovider bedrock eu-west-1\nexample.com\n@python\n@provider\n"}
	script := `docker "exec" "claude-acme" "init-firewall.sh" `
	for _, c := range []struct {
		name   string
		args   []string
		files  map[string]File
		rules  []Rule
		exit   int
		out    []string // in stdout or stderr
		ran    string   // the script's arguments; "" for never run
		silent []string // not in stdout
		// unowned leaves the org as the fixture has it: managed by ccenv.
		unowned bool
	}{
		{name: "narrow", args: []string{"fw", "acme", "narrow", "https://example.com:443/x", "@python", "10.0.0.0/8", "@provider"}, files: owned,
			rules: running("acme", status("on 4 narrowed")), ran: `"narrow" "example.com" "@python" "10.0.0.0/8" "@provider"`},
		{name: "narrow, something skipped", args: []string{"fw", "acme", "narrow", "example.com"}, files: owned,
			rules: running("acme", status("on 0 narrowed (DNS not answering)"), Rule{Bin: "docker", Match: `init-firewall\.sh narrow`, Exit: 3}),
			exit:  3, ran: `"narrow" "example.com"`},
		{name: "narrow, the script fails", args: []string{"fw", "acme", "narrow", "example.com"}, files: owned,
			rules: running("acme", status("on 4 narrowed"), Rule{Bin: "docker", Match: `init-firewall\.sh narrow`, Stderr: "boom\n", Exit: 1}),
			exit:  1, out: []string{"boom"}, ran: `"narrow" "example.com"`},
		{name: "narrow, an image that can't", args: []string{"fw", "acme", "narrow", "example.com"}, files: owned,
			rules: running("acme", status("on 42")),
			exit:  1, out: []string{"is NOT narrowed", "restart acme"}, ran: `"narrow" "example.com"`},
		{name: "narrow, the org is down", args: []string{"fw", "acme", "narrow", "example.com"}, files: owned, rules: nothingRunning,
			exit: 1, out: []string{"claude-acme is not running"}},
		{name: "narrow, an entry the firewall can't use", args: []string{"fw", "acme", "narrow", "example.com", "a b"}, files: owned,
			rules: running("acme"), exit: 1, out: []string{"a b"}},
		{name: "narrow, nothing", args: []string{"fw", "acme", "narrow"}, files: owned, rules: running("acme"),
			exit: 1, out: []string{"fw acme narrow <domain|ip|cidr|@preset|@provider>..."}},
		{name: "narrow, ccenv's org", args: []string{"fw", "acme", "narrow", "example.com"}, files: twoOrgs, rules: running("acme"),
			exit: 1, out: []string{"is managed by ccenv"}, unowned: true},
		{name: "unnarrow", args: []string{"fw", "acme", "unnarrow"}, files: owned, rules: running("acme"), ran: `"unnarrow"`},
		{name: "unnarrow takes nothing", args: []string{"fw", "acme", "unnarrow", "example.com"}, files: owned, rules: running("acme"),
			exit: 1, out: []string{"fw acme unnarrow"}},
		{name: "unnarrow, the org is down", args: []string{"fw", "acme", "unnarrow"}, files: owned, rules: nothingRunning,
			exit: 1, out: []string{"claude-acme is not running"}},
		{name: "show, narrowed", args: []string{"fw", "acme", "show"}, files: owned,
			rules: running("acme", status("on 4 narrowed"), narrowList),
			out: []string{"live: on 4 narrowed", "NARROWED: only these are allowed (@provider is bedrock eu-west-1)",
				"  example.com\n  @python\n  @provider\n", "fw acme unnarrow"}},
		{name: "show, a list that can't be read", args: []string{"fw", "acme", "show"}, files: owned,
			rules:  running("acme", status("on 0 narrowed (bad narrow list: nothing is allowed)"), narrowList),
			out:    []string{"NARROWED: the narrow list can't be read, so nothing is allowed"},
			silent: []string{"  @python\n  example.com"}},
		{name: "show, a narrow that didn't finish", args: []string{"fw", "acme", "show"}, files: owned,
			rules:  running("acme", status("on 0 narrowed (not applied yet)"), narrowList),
			out:    []string{"A NARROW OR UNNARROW DID NOT FINISH", "fw acme reload"},
			silent: []string{"are allowed"}},
		{name: "show, not narrowed", args: []string{"fw", "acme", "show"}, files: owned, rules: running("acme", status("on 42"), narrowList),
			out: []string{"live: on 42"}, silent: []string{"NARROWED"}},
		{name: "show as JSON, narrowed", args: []string{"--output", "json", "fw", "acme", "show"}, files: owned,
			rules: running("acme", status("on 4 narrowed"), narrowList),
			out:   []string{`"provider": "bedrock eu-west-1"`, "\"entries\": [\n      \"example.com\",\n      \"@python\",\n      \"@provider\"\n    ]", `"applied": true`}},
		{name: "show as JSON, a narrow that didn't finish", args: []string{"--output", "json", "fw", "acme", "show"}, files: owned,
			rules: running("acme", status("on 0 narrowed (not applied yet)"), narrowList),
			out:   []string{`"applied": false`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tool := Berth(berthBin)
			if c.unowned { // Berth marks every fixture org as berth's own
				tool = BerthUnowned(berthBin)
			}
			r := run(t, tool, Scenario{Args: c.args, Files: c.files, Rules: c.rules})
			if r.Exit != c.exit {
				t.Errorf("exit %d, want %d\nstdout: %s\nstderr: %s", r.Exit, c.exit, r.Stdout, r.Stderr)
			}
			for _, want := range c.out {
				if !strings.Contains(r.Stdout+r.Stderr, want) {
					t.Errorf("no %q in\nstdout: %s\nstderr: %s", want, r.Stdout, r.Stderr)
				}
			}
			for _, not := range c.silent {
				if strings.Contains(r.Stdout, not) {
					t.Errorf("%q in stdout: %s", not, r.Stdout)
				}
			}
			calls := strings.Join(r.Calls, "\n")
			if ran := strings.Contains(calls, `"init-firewall.sh"`); ran != (c.ran != "") {
				t.Errorf("the script ran: %v\n%s", ran, calls)
			} else if ran && !strings.Contains(calls, script+c.ran) {
				t.Errorf("want %s in\n%s", script+c.ran, calls)
			}
		})
	}
}

// TestBerthEgressAPI: the three egress endpoints' HTTP contract (#261): what each answers with, and that
// a refusal changes nothing. internal/app's tests have the rest of what berth does, and
// test/image/firewall_held.sh what the container does with it.
func TestBerthEgressAPI(t *testing.T) {
	const file = "state/orgs/acme/config/firewall.held"
	held := "# berth held narrowing v1\nholder run-1\nprovider anthropic\npypi.org\n"
	for _, c := range []struct {
		name, method, path, body string
		files                    map[string]File
		rules                    []Rule
		status                   int
		says                     []string
		left                     string // firewall.held after; "" for none
	}{
		{"put", "PUT", "run-1", `{"hosts":["pypi.org"]}`, nil, mcpRules, 200, []string{`"schema": "berth.egress/v1"`, `"state": "narrowed"`, `"holder": "run-1"`}, held},
		{"put, outside the allowlist", "PUT", "run-2", `{"hosts":["evil.example"]}`, map[string]File{file: {Content: held}}, mcpRules, 400, []string{`"kind": "usage"`, "evil.example"}, held},
		{"put, no hosts", "PUT", "run-1", `{}`, nil, mcpRules, 400, []string{`"kind": "usage"`, "hosts is required"}, ""},
		{"put, no body", "PUT", "run-1", ``, nil, mcpRules, 400, []string{`"kind": "usage"`}, ""},
		{"put, another field", "PUT", "run-1", `{"hosts":[],"ttl":5}`, nil, mcpRules, 400, []string{`"kind": "usage"`}, ""},
		{"put, a holder that is a path", "PUT", "..%2Frun", `{"hosts":[]}`, nil, mcpRules, 400, []string{`"kind": "usage"`, "holder"}, ""},
		{"put, the org is down", "PUT", "run-1", `{"hosts":["pypi.org"]}`, nil, nothingRunning, 409, []string{`"kind": "not-running"`}, ""},
		{"put, an older image", "PUT", "run-1", `{"hosts":["pypi.org"]}`, nil,
			running("acme", Rule{Bin: "docker", Match: `^exec claude-acme sh -c .*egress`, Stdout: "unsupported\n"}), 501, []string{`"kind": "unsupported"`}, ""},
		{"put, the firewall doesn't apply", "PUT", "run-1", `{"hosts":["pypi.org"]}`, nil,
			append([]Rule{{Bin: "docker", Match: `init-firewall\.sh apply$`, Exit: 1}}, mcpRules...), 500, []string{`"kind": "command"`, "run-1 still holds acme's egress, to pypi.org"}, held},
		{"delete, by another", "DELETE", "run-2", "", map[string]File{file: {Content: held}}, mcpRules, 200, []string{`"holder": "run-1"`}, held},
		{"delete, by its holder", "DELETE", "run-1", "", map[string]File{file: {Content: held}}, nothingRunning, 200, []string{`"narrowing": null`, `"state": "down"`}, ""},
		{"delete, nothing held", "DELETE", "run-1", "", nil, nothingRunning, 200, []string{`"narrowing": null`}, ""},
		{"get, the org is down", "GET", "", "", map[string]File{file: {Content: held}}, nothingRunning, 200, []string{`"state": "down"`, `"supported": null`, `"applied": false`, `"hosts": []`}, held},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl, _, snap := apiSession(t, merge(twoOrgs, c.files), c.rules)
			path := "/v1/orgs/acme/egress"
			if c.path != "" {
				path += "/" + c.path
			}
			status, body := raw(t, cl, c.method, path, c.body)
			if status != c.status {
				t.Errorf("%d, want %d: %s", status, c.status, body)
			}
			for _, want := range c.says {
				if !strings.Contains(body, want) {
					t.Errorf("no %s in %s", want, body)
				}
			}
			r := snap()
			line := treeLine(r, file)
			if (line == "") != (c.left == "") || (c.left != "" && !strings.Contains(line, "holder run-1")) {
				t.Errorf("on the host after: %q, want %q", line, c.left)
			}
			if audit := treeLine(r, "state/audit.log"); (c.method == "GET" && audit != "") || (c.method != "GET" && c.status == 200 && !strings.Contains(audit, "run-")) {
				t.Errorf("the audit log: %q", audit)
			}
		})
	}
}
