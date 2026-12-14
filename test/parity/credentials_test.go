package parity

import (
	"regexp"
	"strings"
	"testing"
)

// TestMediatedCredentials: `berth org credentials` (berth-only). A mediated org's container is made
// from compose.mediated.yml with an env file that holds no credential; what would give it one is
// refused; setting the mode restarts nothing; and an org that doesn't set it is as before.
func TestMediatedCredentials(t *testing.T) {
	raw := allCalls()
	const orgEnv = "state/orgs/acme/org.env"
	const made = "state/berth-orgs/acme/mediated.env"
	secret := "sk-" + "or-v1-FixtureFixtureFixtureFixture"
	stored := merge(twoOrgs, map[string]File{
		orgEnv:                               {Content: acmeEnv + "CCENV_ENV_KEYS=OPENROUTER_API_KEY\n"},
		"state/orgs/acme/config/secrets/env": {Dir: true},
		"state/orgs/acme/config/secrets/env/OPENROUTER_API_KEY": {Content: secret},
	})
	mediated := merge(stored, map[string]File{orgEnv: {Content: acmeEnv + "CCENV_ENV_KEYS=OPENROUTER_API_KEY\nBERTH_CREDENTIALS=mediated\n"}})
	compose := regexp.MustCompile(`"compose"`)

	r := run(t, raw, Scenario{Args: []string{"credentials", "acme", "mediated"}, Files: stored, Rules: running("acme")})
	if r.Exit != 0 || !strings.HasPrefix(r.Stdout, "BERTH_CREDENTIALS=mediated. Nothing was restarted") ||
		!strings.Contains(r.Stdout, "CLAUDE_CODE_OAUTH_TOKEN, OPENROUTER_API_KEY") {
		t.Fatalf("set: exit %d\nstdout %q\nstderr %q", r.Exit, r.Stdout, r.Stderr)
	}
	if !strings.Contains(treeLine(r, orgEnv), "BERTH_CREDENTIALS=mediated") || callsMatching(r, compose) != 0 {
		t.Errorf("set: org.env %s\n%s", treeLine(r, orgEnv), strings.Join(r.Calls, "\n"))
	}

	r = run(t, raw, Scenario{Args: []string{"--output", "json", "org", "credentials", "acme"}, Files: mediated})
	for _, want := range []string{`"schema": "berth.credentials/v1"`, `"mode": "mediated"`, `"pending": false`, `"OPENROUTER_API_KEY"`} {
		if r.Exit != 0 || !strings.Contains(r.Stdout, want) {
			t.Errorf("show: no %s: exit %d, stdout %q, stderr %q", want, r.Exit, r.Stdout, r.Stderr)
		}
	}

	// A start: the other compose file, the mode, and the env file berth made.
	r = run(t, raw, Scenario{Args: []string{"restart", "acme"}, Files: mediated, Rules: running("acme")})
	up := regexp.MustCompile(`"compose" "-f" "<RUN>/state/berth/compose.mediated.yml" "--env-file" "<RUN>/state/orgs/acme/org.env" "up"`)
	vars := regexp.MustCompile(regexp.QuoteMeta(`[BERTH_CREDENTIALS="mediated"]`) + `  ` + regexp.QuoteMeta(`[BERTH_ENV_FILE="<RUN>/`+made+`"]`))
	if r.Exit != 0 || callsMatching(r, up) != 1 || callsMatching(r, vars) != 1 {
		t.Errorf("restart: exit %d, stderr %q\n%s", r.Exit, r.Stderr, strings.Join(r.Calls, "\n"))
	}
	if !strings.Contains(r.Stderr, "not given to the container: CLAUDE_CODE_OAUTH_TOKEN, OPENROUTER_API_KEY") {
		t.Errorf("restart doesn't name what it withholds: %q", r.Stderr)
	}
	line := treeLine(r, made)
	if !strings.HasPrefix(line, made+" 0600 ") || !strings.Contains(line, "GIT_USER_NAME=Test User") ||
		strings.Contains(line, "FAKE-PARITY-TOKEN") || strings.Contains(line, secret) || strings.Contains(line, "GH_TOKEN") {
		t.Errorf("mediated.env: %s", line)
	}

	// Without the setting, a start is as it was.
	r = run(t, raw, Scenario{Args: []string{"restart", "acme"}, Files: stored, Rules: running("acme")})
	if r.Exit != 0 || callsMatching(r, regexp.MustCompile(`compose\.mediated|BERTH_CREDENTIALS|BERTH_ENV_FILE`)) != 0 || treeLine(r, made) != "" {
		t.Errorf("stored restart: exit %d\n%s", r.Exit, strings.Join(r.Calls, "\n"))
	}
	// A mode that is neither stops the start before anything is stopped.
	typo := merge(stored, map[string]File{orgEnv: {Content: acmeEnv + "BERTH_CREDENTIALS=mediatd\n"}})
	r = run(t, raw, Scenario{Args: []string{"restart", "acme"}, Files: typo, Rules: running("acme")})
	if r.Exit != 1 || !strings.Contains(r.Stderr, `BERTH_CREDENTIALS="mediatd"`) || callsMatching(r, compose) != 0 {
		t.Errorf("a mistyped mode: exit %d, stderr %q\n%s", r.Exit, r.Stderr, strings.Join(r.Calls, "\n"))
	}

	// What would give the container a credential or a login is refused, and nothing is written.
	before := treeLine(run(t, raw, Scenario{Args: []string{"ls"}, Files: mediated}), orgEnv)
	for _, c := range []struct {
		args  []string
		stdin string
	}{
		{[]string{"token", "acme", "--paste"}, "sk-" + "ant-oat01-FixturePasted\n"},
		{[]string{"auth", "acme"}, ""},
		{[]string{"login", "acme"}, ""},
		{[]string{"gh-login", "acme"}, ""},
		{[]string{"password", "acme", "rotate"}, ""},
		{[]string{"env", "acme", "set", "OTHER_API_KEY"}, "value\n"},
		{[]string{"env", "acme", "set", "INNOCENT"}, secret + "\n"},
		{[]string{"env", "acme", "accept"}, ""},
		{[]string{"remote", "acme", "restart"}, ""},
		{[]string{"handback", "acme"}, ""},
	} {
		r := run(t, raw, Scenario{Args: c.args, Stdin: c.stdin, Files: mediated, Rules: running("acme")})
		if r.Exit != 1 || !strings.Contains(r.Stderr, "acme's credentials are mediated") || treeLine(r, orgEnv) != before {
			t.Errorf("%v: exit %d, stderr %q\norg.env %s", c.args, r.Exit, r.Stderr, treeLine(r, orgEnv))
		}
		if callsMatching(r, compose) != 0 {
			t.Errorf("%v ran compose:\n%s", c.args, strings.Join(r.Calls, "\n"))
		}
	}
	// A variable that isn't a credential is set as usual.
	r = run(t, raw, Scenario{Args: []string{"env", "acme", "set", "MODEL_URL", "--no-restart"}, Stdin: "http://localhost:8080\n", Files: mediated})
	// (This org keeps its variables as files, which the env file takes in.)
	if r.Exit != 0 || !strings.Contains(treeLine(r, "state/orgs/acme/config/secrets/env/MODEL_URL"), "http://localhost:8080") {
		t.Errorf("env set: exit %d, stderr %q, org.env %s", r.Exit, r.Stderr, treeLine(r, orgEnv))
	}
	// repo add registers without cloning, as --no-clone does: no clone is tried, so a mistyped name
	// isn't blamed on the missing credential.
	r = run(t, raw, Scenario{Args: []string{"repo", "add", "acme", "acme/widgts"}, Files: mediated, Rules: running("acme",
		Rule{Bin: "docker", Match: ` git clone `, Exit: 128}, Rule{Bin: "docker", Match: `test -e /workspace/`, Exit: 1})})
	if r.Exit != 0 || !strings.Contains(r.Stdout, "Registered github.com/acme/widgts as /workspace/widgts") ||
		!strings.Contains(r.Stdout, "without cloning") || strings.Contains(r.Stdout, "git credential") {
		t.Errorf("repo add: exit %d, stdout %q, stderr %q", r.Exit, r.Stdout, r.Stderr)
	}
	if n := callsMatching(r, regexp.MustCompile(`git clone|test -e /workspace/`)); n != 0 {
		t.Errorf("repo add tried a clone in a mediated org:\n%s", strings.Join(r.Calls, "\n"))
	}
	// A stored org's clone that fails still rolls the registration back.
	r = run(t, raw, Scenario{Args: []string{"repo", "add", "acme", "acme/widgts"}, Files: stored, Rules: running("acme",
		Rule{Bin: "docker", Match: ` git clone `, Exit: 128}, Rule{Bin: "docker", Match: `test -e /workspace/`, Exit: 1})})
	if r.Exit == 0 || !strings.Contains(r.Stderr, "registration rolled back") || strings.Contains(treeLine(r, "state/orgs/acme/config/repos.txt"), "widgts") {
		t.Errorf("stored repo add: exit %d, stdout %q, stderr %q", r.Exit, r.Stdout, r.Stderr)
	}

	r = run(t, raw, Scenario{Args: []string{"--read-only", "credentials", "acme", "stored"}, Files: mediated})
	if r.Exit != 1 || !strings.Contains(r.Stderr, "read-only") || treeLine(r, orgEnv) != before {
		t.Errorf("--read-only: exit %d, stderr %q", r.Exit, r.Stderr)
	}
	r = run(t, raw, Scenario{Args: []string{"credentials", "acme", "off"}, Files: mediated})
	if r.Exit == 0 || !strings.Contains(r.Stderr, "stored|mediated") {
		t.Errorf("an unknown mode: exit %d, stderr %q", r.Exit, r.Stderr)
	}

	// init with it: the new org is mediated from its first start.
	r = run(t, raw, Scenario{Args: []string{"init", "initech", "--name", "Test User", "--email", "test@example.com", "--credentials", "mediated"}, Files: twoOrgs})
	if r.Exit != 0 || !strings.Contains(treeLine(r, "state/orgs/initech/org.env"), "BERTH_CREDENTIALS=mediated") || strings.Contains(r.Stdout, "auth initech") {
		t.Errorf("init: exit %d, stdout %q, stderr %q", r.Exit, r.Stdout, r.Stderr)
	}
}
