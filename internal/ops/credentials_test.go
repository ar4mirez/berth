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

// TestCredentialCheck: what isn't a credential and what still is, with the check that says so.
func TestCredentialCheck(t *testing.T) {
	random62 := fixtureRandom                             // letters and digits
	random64 := "wJalrXUtnFEMI/K7MDENG+bPxRfiCYFIXTURE==" // base64
	hex32 := "3f9a1c0d2b4e6f803f9a1c0d2b4e6f80"
	uuid := "9b2f6c1e-4a7d-4f0b-9c3e-1d5a8b7c6e2f"
	type variable struct{ name, value, check string }
	cases := []variable{
		{"ACME_RUN", "socket-path-221-r2#1", ""},
		{"ACME_GOAL", "Serve on $XDG_RUNTIME_DIR/acme/acme.sock and stop.", ""},

		{"SERVICE_API_KEY", "socket-path-221-r2#1", checkName},
		{"SERVICE_SECRET", "$XDG_RUNTIME_DIR/acme/acme.sock", checkName},
		{"GH_TOKEN", "placeholder", checkName},
		{"SOME_TOKEN", random62, checkEntropy},
		{"SOME_TOKEN", "gh" + "p_R4nd0mFixtureValueForTests0123456789", checkShape},

		{"V", "gh" + "s_R4nd0mFixtureValueForTests0123456789#1", checkShape},
		{"V", "$K=sk-" + "ant-api03-FixtureFixtureFixture", checkShape},
		{"V", "sk-" + "ant-oat01-FixtureFixtureFixture#r2", checkShape},
		{"V", "AKIA" + "ABCDEFGHIJKLMNOP#1", checkShape},
		{"V", "$HOME/eyJ" + "hbGciOiJub25lIn0.eyJzdWIiOiJ4In0.c2lnbmF0dXJl", checkShape},
		{"V", "https://hooks.example.com/services/T000/" + random62, checkShape},

		{"V", hex32, checkHex},
		{"V", uuid, checkHex},
		{"V", "$HOME/" + hex32, checkHex},
		{"V", "$XDG_RUNTIME_DIR/acme/" + hex32, checkHex},

		{"V", random62, checkEntropy},
		{"V", random64, checkEntropy},
		{"V", "$" + random62, checkEntropy},
		{"V", "$" + random64, checkEntropy},
		{"V", "#" + random62, checkEntropy},
		{"V", random62[:12] + "#" + random62[12:], checkEntropy},
		{"V", random62 + "#1", checkEntropy},
		{"V", "$HOME/" + random62, checkEntropy},
		{"V", "$XDG_RUNTIME_DIR/acme/" + random62, checkEntropy},
		{"V", "goal#$" + random62, checkEntropy},
	}
	// The token variables, and the shapes with a '#' or a '$' against them, stay credentials.
	for _, c := range tokenShapes {
		cases = append(cases, variable{"DEPLOY_SECRET", c.value, checkName})
		// Base64's padding goes first: what follows an "=" is read as an assignment's value.
		for _, v := range []string{c.value, strings.TrimRight(c.value, "=") + "#1", "$" + c.value} {
			if CredentialCheck("V", v) == "" {
				t.Errorf("%s: a %s with %d characters is no longer a credential", c.name, c.kind, len(v))
			}
		}
	}
	for i, c := range cases {
		if got := CredentialCheck(c.name, c.value); got != c.check {
			t.Errorf("case %d (%s): %q, want %q", i, c.name, got, c.check)
		}
	}
}
