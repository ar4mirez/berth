package ops

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/berth/internal/host"
)

// The fixtures are put together at run time: none of them is a credential, and a scanner that
// reads the file shouldn't take one for one.
var tokenShapes = map[string]struct{ name, value, kind string }{
	"classic GitHub token":    {"GH_TOKEN", "gh" + "p_R4nd0mFixtureValueForTests0123456789", KindGitHubToken},
	"GitHub app installation": {"T", "gh" + "s_R4nd0mFixtureValueForTests0123456789", KindGitHubToken},
	"fine-grained GitHub":     {"T", "github_" + "pat_11ABCDEFG0abcdefghijkl_mnopqrstuvwxyz0123", KindGitHubToken},
	"in a header":             {"H", "Authorization: Bearer gh" + "o_R4nd0mFixtureValueForTests0123456789", KindGitHubToken},
	"GitHub app key":          {"GITHUB_APP_PRIVATE_KEY", "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIfixture\n-----END RSA PRIVATE KEY-----", KindGitHubAppKey},
	"GH app key":              {"GHAPP_KEY", "-----BEGIN " + "PRIVATE KEY-----\nMIIfixture", KindGitHubAppKey},
	"another private key":     {"DEPLOY_KEY", "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nb3BlbnNzaC1rZXk=", KindPrivateKey},
	"Claude token":            {"CLAUDE_CODE_OAUTH_TOKEN", "sk-" + "ant-oat01-FixtureFixtureFixture", KindAnthropicKey},
	"Anthropic key, quoted":   {"ANTHROPIC_API_KEY", "'sk-" + "ant-api03-FixtureFixtureFixture'", KindAnthropicKey},
	"OpenAI project key":      {"OPENAI_API_KEY", "sk-" + "proj-FixtureFixtureFixtureFixture", KindOpenAIKey},
	"OpenAI key":              {"K", "sk-" + "FixtureFixtureFixtureFixture00", KindOpenAIKey},
	"AWS key id":              {"AWS_ACCESS_KEY_ID", "AKIA" + "ABCDEFGHIJKLMNOP", KindOtherCredential},
	"OpenRouter":              {"K", "sk-" + "or-v1-fixturefixturefixture00", KindOtherCredential},
	"an age identity":         {"K", "AGE-SECRET-" + "KEY-1" + strings.Repeat("QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L", 2)[:58], KindOtherCredential},
	"Slack":                   {"K", "xox" + "b-000000000000-fixturefixture", KindOtherCredential},
	"a JSON web token":        {"K", "eyJ" + "hbGciOiJub25lIn0.eyJzdWIiOiJ4In0.c2lnbmF0dXJl", KindOtherCredential},
	"a URL with a password":   {"DATABASE_URL", "postgres://app:hunter2@db.example.com:5432/app", KindOtherCredential},
	"a webhook":               {"HOOK_URL", "https://hooks.example.com/services/T000/B000/q7Jd2LmZ9xVbR4tYk8NpW3sF", KindOtherCredential},
	"a random value":          {"API_KEY", "q7Jd2LmZ9xVbR4tYk8NpW3sF", KindHighEntropy},
	"an AWS secret":           {"AWS_SECRET_ACCESS_KEY", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYFIXTUREKEY", KindHighEntropy},
	"base64":                  {"BLOB", "dGhpcyBpcyBhIGZpeHR1cmUgc2VjcmV0IHZhbHVlIQ==", KindHighEntropy},
	"hex":                     {"SIGNING", "3f9a1c0d2b4e6f803f9a1c0d2b4e6f80", KindHighEntropy},
	"a UUID":                  {"K", "9b2f6c1e-4a7d-4f0b-9c3e-1d5a8b7c6e2f", KindHighEntropy},
	"after a flag":            {"OPTS", "--key=q7Jd2LmZ9xVbR4tYk8NpW3sF", KindHighEntropy},
}

// TestComposeVars: what inspect attributes to compose is what compose.yml's environment: adds.
func TestComposeVars(t *testing.T) {
	spec, err := host.NewOrgSpec(map[string]string{"ORG": "acme", "ORG_DIR": "/o"}, map[string]string{"SSH_PORT": "1", "TTYD_PORT": "2"}, "/o/org.env")
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(spec.Env)); !slices.Equal(got, slices.Sorted(slices.Values(composeVars))) {
		t.Errorf("compose's environment is %v, and inspect attributes %v to it", got, composeVars)
	}
}

// TestClassifyValue: each token shape is named for what it is, and what an org's container
// ordinarily holds (the image's variables, compose's, org.env's settings) is none.
func TestClassifyValue(t *testing.T) {
	for what, c := range tokenShapes {
		if got := ClassifyValue(c.name, c.value); got != c.kind {
			t.Errorf("%s (%s): %s, want %s", what, c.name, got, c.kind)
		}
	}
	for _, v := range []string{
		"", "1", "acme", "en_US.UTF-8", "/bin/bash", "26.0.0", "1.22.22", "opus", "claude-opus-4-20250514",
		"/home/node/.mise/data/shims:/home/node/.mise/cargo/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"/home/node/.claude", "/workspace", "./relative/path/To/Some2Thing", "enforce", "tailscale", "100.101.102.103",
		"ada.lovelace2024@example.com", "12345678+ada@users.noreply.github.com", "Ada Lovelace", "build-host-01.tail1234.ts.net",
		"https://api.example.com/v1/things", "http://proxy.example.com:3128", "git@github.com:acme/widget.git",
		"API_URL OPENROUTER_API_KEY ANTHROPIC_BASE_URL", "@python @go my-org/private-packages", "UTC", "xterm-256color",
		"task-list-of-things-to-do-later", "${PATH}:/opt/thing", "node:24-bookworm-slim",
		"socket-path-221-r2#1", "add-retry-to-the-runner#12", "$XDG_RUNTIME_DIR/acme/acme.sock",
		"Listen on $XDG_RUNTIME_DIR/acme/acme.sock, then report.", "${XDG_RUNTIME_DIR}/acme/acme.sock",
		"--socket=$XDG_RUNTIME_DIR/acme/acme.sock", "$HOME/.config/acme/settings-v2.json",
	} {
		if got := ClassifyValue("SETTING", v); got != KindNone {
			t.Errorf("%q: %s, want none", v, got)
		}
	}
	// A kind says nothing of the value.
	for _, c := range tokenShapes {
		if strings.Contains(ClassifyValue(c.name, c.value), c.value) {
			t.Error("a kind holds its value")
		}
	}
}
