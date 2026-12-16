package ops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ar4mirez/berth/internal/contract"
)

// Credentials mode (berth-only, docs/api.md#mediated-credentials). An org's credentials are
// "stored" (the default: its Claude, gh and SSH logins and its secrets are kept in its directory
// and given to its container) or "mediated": something outside the container does what needs a
// credential, and the container gets none. The mode is org.env's BERTH_CREDENTIALS, taken at the
// org's next up or restart like any other setting of the container.

// The two modes.
const (
	CredentialsStored   = "stored"
	CredentialsMediated = "mediated"
)

// Credentials is `org credentials <org>` (berth.credentials/v1).
type Credentials struct {
	Schema string `json:"schema"` // "berth.credentials/v1"
	Org    string `json:"org"`
	// Mode is "stored" or "mediated": what the org's next up or restart does.
	Mode string `json:"mode"`
	// Pending is whether the running container was made under the other mode.
	Pending bool `json:"pending"`
	// Withheld are the names of the org's variables that its container isn't given because the mode
	// is mediated (never a value); empty when it is stored.
	Withheld []string `json:"withheld"`
}

// Mediated is whether org's credentials are mediated. A value that is neither mode counts as
// mediated, so that a mistyped setting never lets a credential be stored; no start takes it.
func Mediated(s System, org string) bool {
	v := credentialsValue(s, org)
	return v != "" && v != CredentialsStored
}

// CredentialsMode is org's mode, or an error for a value that is neither.
func CredentialsMode(s System, org string) (string, error) {
	switch v := credentialsValue(s, org); v {
	case "", CredentialsStored:
		return CredentialsStored, nil
	case CredentialsMediated:
		return CredentialsMediated, nil
	default:
		return "", State("%s's org.env has %s=%q: it is %s or %s (%s org credentials %s <mode>)",
			org, contract.CredentialsVar, v, CredentialsStored, CredentialsMediated, Tool, org)
	}
}

// credentialsValue is BERTH_CREDENTIALS as compose reads it: the last line's, without its quotes.
func credentialsValue(s System, org string) string {
	v, _ := s.EnvGet(org, contract.CredentialsVar)
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = v[1 : len(v)-1]
	}
	return v
}

// credentialVars are variables that hold a credential whatever their value looks like, and
// credentialWords the words in a name that say its value is one.
var (
	credentialVars  = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}
	credentialWords = regexp.MustCompile(`(?i)(^|_)(API_?KEY|SECRET|PASSWORD|PASSWD)S?(_|$)`)
)

// CredentialVar is whether a variable is a credential, which a container with mediated credentials
// isn't given (CredentialCheck).
func CredentialVar(name, value string) bool {
	return CredentialCheck(name, value) != ""
}

// CredentialCheck is which check makes a variable a credential, or "" if none does: "credential-like
// name" for one of the model's or GitHub's token variables, or a name that says it is a key, a
// secret or a password; "token shape" for a value of a credential's shape, a URL that carries a
// secret included; "hex" or "entropy" for a random-looking value (ClassifyValue). A *_TOKEN
// variable of no such value isn't one: a gateway outside the container may take a placeholder.
// Nothing of the value is in the answer.
func CredentialCheck(name, value string) string {
	if slices.Contains(credentialVars, name) || credentialWords.MatchString(name) {
		return checkName
	}
	switch ClassifyValue(name, value) {
	case KindNone:
		return ""
	case KindHighEntropy:
		return randomWords(value)
	default:
		return checkShape
	}
}

// envFileKey is a name compose takes from a line of an env file.
var envFileKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// MediatedEnv is the env file a container with mediated credentials gets: org.env's lines without
// the variables that are credentials, then the org's variables kept as files (files, by name) that
// aren't. withheld are the names of those left out that had a value, in order.
//
// It is strict about what it can't read as compose would: a line with no "=" (compose would take
// the variable from berth's own environment) and a value that refers to another variable are left
// out, and a quoted value that goes on over lines is an error.
func MediatedEnv(env []byte, files map[string]string) (out []byte, withheld []string, err error) {
	var b strings.Builder
	left := map[string]bool{}
	for i, line := range lines(env) {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			b.WriteString(line + "\n")
			continue
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(t, "export "), "=")
		k = strings.TrimSpace(k)
		if !ok || !envFileKey.MatchString(k) {
			if envFileKey.MatchString(k) {
				left[k] = true
			}
			continue
		}
		v = strings.TrimSpace(v)
		literal := false
		if v != "" && (v[0] == '"' || v[0] == '\'') {
			end := closingQuote(v)
			if end < 0 {
				return nil, nil, State("org.env line %d (%s): a quoted value that doesn't end on its line; mediated credentials needs one line per variable", i+1, k)
			}
			literal = v[0] == '\''
			v = v[1:end]
		} else if at := strings.Index(v, " #"); at >= 0 {
			v = strings.TrimSpace(v[:at])
		}
		if k == contract.CredentialsVar {
			continue // compose.mediated.yml sets it
		}
		if !literal && strings.Contains(v, "$") || CredentialVar(k, v) {
			if v != "" {
				left[k] = true
			}
			continue
		}
		b.WriteString(line + "\n")
	}
	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		v := files[k]
		// A single-quoted value is taken as it is; one that can't be written that way stays on the host.
		if CredentialVar(k, v) || strings.ContainsAny(v, "'\n\r") {
			left[k] = true
			continue
		}
		fmt.Fprintf(&b, "%s='%s'\n", k, v)
	}
	for k := range left {
		withheld = append(withheld, k)
	}
	slices.Sort(withheld)
	return []byte(b.String()), withheld, nil
}

// closingQuote is where v's first quote ends, or -1. In double quotes a backslash escapes the next
// character.
func closingQuote(v string) int {
	for i := 1; i < len(v); i++ {
		switch {
		case v[0] == '"' && v[i] == '\\':
			i++
		case v[i] == v[0]:
			return i
		}
	}
	return -1
}

// VariableFiles are org's variables kept as files (#37), by name, as its container would export
// them.
func VariableFiles(s System, org string) (map[string]string, error) {
	dir := path.Join(s.OrgsDir(), org, "config", "secrets", "env")
	names, err := s.DirNames(dir)
	if errors.Is(err, fs.ErrNotExist) || (err != nil && !s.Exists(dir)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, k := range names {
		p := path.Join(dir, k)
		if !envName.MatchString(k) || !s.IsFile(p) {
			continue // secrets-env.sh exports nothing for it
		}
		v, err := s.ReadFile(p)
		if err != nil {
			return nil, err
		}
		out[k] = strings.TrimRight(string(v), "\n")
	}
	return out, nil
}

// GetCredentials is `org credentials <org>`.
func GetCredentials(ctx context.Context, s System, org string) (Credentials, error) {
	out := Credentials{Schema: "berth.credentials/v1", Org: org, Withheld: []string{}}
	if err := NeedOrg(s, org); err != nil {
		return out, err
	}
	mode, err := CredentialsMode(s, org)
	if err != nil {
		return out, err
	}
	out.Mode = mode
	if Running(ctx, s, org) {
		binds := containerBinds(ctx, s, org)
		out.Pending = binds == nil || (binds[contract.MediatedConfig] != "") != (mode == CredentialsMediated)
	}
	if mode != CredentialsMediated {
		return out, nil
	}
	env, err := s.ReadFile(EnvPath(s, org))
	if err != nil {
		return out, err
	}
	files, err := VariableFiles(s, org)
	if err != nil {
		return out, err
	}
	_, withheld, err := MediatedEnv(env, files)
	if err != nil {
		return out, err
	}
	out.Withheld = append(out.Withheld, withheld...)
	return out, nil
}
