package ops

import (
	"slices"
	"strings"
	"testing"
)

// The fixtures are put together at run time: none is a credential.
var (
	fixtureGitHub = "gh" + "p_R4nd0mFixtureValueForTests0123456789"
	fixtureRandom = "q7Jd2LmZ9xVbR4tYk8NpW3sF"
)

func TestCredentialVar(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        bool
	}{
		{"CLAUDE_CODE_OAUTH_TOKEN", "", true},
		{"ANTHROPIC_API_KEY", "placeholder", true},
		{"GH_TOKEN", "", true},
		{"GITHUB_TOKEN", "x", true},
		{"OPENROUTER_API_KEY", "x", true},
		{"DB_PASSWORD", "x", true},
		{"client_secret", "x", true},
		{"SOMETHING", fixtureGitHub, true},
		{"SOMETHING", fixtureRandom, true},
		{"ANTHROPIC_AUTH_TOKEN", "placeholder", false},
		{"ANTHROPIC_BASE_URL", "http://localhost:8080", false},
		{"GIT_USER_NAME", "Ada Lovelace", false},
		{"SSH_PORT", "2201", false},
		{"REPO_POLICY", "enforce", false},
		{"SECRETARY", "ada", false},
	} {
		if got := CredentialVar(c.name, c.value); got != c.want {
			t.Errorf("CredentialVar(%q, %q) = %v, want %v", c.name, c.value, got, c.want)
		}
	}
}

func TestMediatedEnv(t *testing.T) {
	env := strings.Join([]string{
		"MANAGER=berth",
		"# a comment with TOKEN=" + fixtureGitHub + " in it stays a comment",
		"",
		"CLAUDE_CODE_OAUTH_TOKEN=",
		"export GH_TOKEN=" + fixtureGitHub,
		`GIT_USER_NAME=Ada Lovelace`,
		"SSH_PORT=2201 # the port",
		"QUOTED='" + fixtureRandom + "'",
		`DQUOTED="` + fixtureRandom + `" # why`,
		"LITERAL='costs $5'",
		"REFERS=${HOME}/x",
		"REFERS_QUOTED=\"$GH_TOKEN\"",
		"FROM_THE_HOST",
		"not a line",
		"MODEL_URL=http://localhost:8080",
		"BERTH_CREDENTIALS=mediated",
	}, "\n") + "\n"
	out, withheld, err := MediatedEnv([]byte(env), map[string]string{
		"OPENROUTER_API_KEY": "with spaces",
		"PLAIN_SETTING":      "from a file",
		"MULTILINE":          "a\nb",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"MANAGER=berth",
		"# a comment with TOKEN=" + fixtureGitHub + " in it stays a comment",
		"",
		"GIT_USER_NAME=Ada Lovelace",
		"SSH_PORT=2201 # the port",
		"LITERAL='costs $5'",
		"MODEL_URL=http://localhost:8080",
		"PLAIN_SETTING='from a file'",
	}, "\n") + "\n"
	if string(out) != want {
		t.Errorf("env file:\n%s\nwant:\n%s", out, want)
	}
	wantNames := []string{"DQUOTED", "FROM_THE_HOST", "GH_TOKEN", "MULTILINE", "OPENROUTER_API_KEY", "QUOTED", "REFERS", "REFERS_QUOTED"}
	if !slices.Equal(withheld, wantNames) {
		t.Errorf("withheld %v, want %v", withheld, wantNames)
	}

	// A quoted value over lines can't be told apart line by line: nothing is written.
	for _, bad := range []string{"KEY=\"-----BEGIN\nabc\"\n", "A='x\ny'\n", `B="ends with an escape\"` + "\n"} {
		if out, _, err := MediatedEnv([]byte(bad), nil); err == nil {
			t.Errorf("%q: taken as %q", bad, out)
		}
	}
}
