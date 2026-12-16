package ops

import (
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// What a value looks like, as berth.inspect/v1 names it. A kind is all that leaves this file: the
// value is never returned, logged or put in an error.
const (
	// KindNone is a value berth doesn't recognise as a secret, an empty one included. It is not a
	// promise that there is none: a short password looks like any word.
	KindNone = "none"
	// KindGitHubToken is a GitHub token (ghp_, gho_, ghu_, ghs_, ghr_, github_pat_).
	KindGitHubToken = "github-token"
	// KindGitHubAppKey is a PEM private key in a variable named for a GitHub app.
	KindGitHubAppKey = "github-app-key"
	// KindAnthropicKey is an Anthropic API key or a Claude token (sk-ant-).
	KindAnthropicKey = "anthropic-key"
	// KindOpenAIKey is an OpenAI key (sk-, sk-proj-, sk-svcacct-, sk-admin-).
	KindOpenAIKey = "openai-key"
	// KindPrivateKey is any other PEM private key.
	KindPrivateKey = "private-key-pem"
	// KindOtherCredential is a credential of another recognised shape: a cloud or service key, a
	// JSON web token, or a URL that carries a secret.
	KindOtherCredential = "other"
	// KindHighEntropy is a long random-looking value of no recognised shape.
	KindHighEntropy = "generic-high-entropy-secret"
	// KindUnread is a value berth couldn't read.
	KindUnread = "unknown"
)

// The shapes. Each is looked for anywhere in a value, so that "Bearer <token>" or a JSON blob that
// holds one is seen. A key's prefix must not be the middle of a longer word.
var (
	pemKey       = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	anthropicKey = regexp.MustCompile(`(^|[^A-Za-z0-9])sk-ant-[A-Za-z0-9_-]{8,}`)
	openaiKey    = regexp.MustCompile(`(^|[^A-Za-z0-9])sk-((proj|svcacct|admin)-[A-Za-z0-9_-]{16,}|[A-Za-z0-9]{20,})`)
	githubToken  = regexp.MustCompile(`(^|[^A-Za-z0-9])(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,})`)
	otherKeys    = regexp.MustCompile(`(^|[^A-Za-z0-9])(` +
		`(AKIA|ASIA)[0-9A-Z]{16}` + // AWS access key id
		`|AIza[0-9A-Za-z_-]{35}` + // Google API key
		`|ya29\.[0-9A-Za-z_-]{20,}` + // Google access token
		`|xox[abposr]-[0-9A-Za-z-]{10,}` + // Slack
		`|(sk|rk)_(live|test)_[0-9A-Za-z]{16,}` + // Stripe
		`|glpat-[0-9A-Za-z_-]{20,}` + // GitLab
		`|npm_[0-9A-Za-z]{30,}` +
		`|hf_[0-9A-Za-z]{30,}` + // Hugging Face
		`|sk-or-[A-Za-z0-9_-]{16,}` + // OpenRouter
		`|AGE-SECRET-KE[Y]-1[0-9A-Z]{40,}` + // age identity; [Y] keeps the marker itself out of berth's binary, where a scan for leaked keys would find it
		`|eyJ[0-9A-Za-z_-]{8,}\.eyJ[0-9A-Za-z_-]{4,}\.[0-9A-Za-z_-]{8,}` + // JSON web token
		`)`)
	urlInValue = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"']+`)
	githubApp  = regexp.MustCompile(`(^|_)(GITHUB|GH)_?APP(_|$)`)
	uuidValue  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hexValue   = regexp.MustCompile(`^[0-9a-fA-F]{32,}$`)
	// address is an email address or a host name: long and mixed, and not a secret.
	address = regexp.MustCompile(`^([A-Za-z0-9._%+-]+@)?([a-z0-9-]+\.)+[a-z]{2,}$`)
	// variableDir is a path's first segment that names a variable, as in $XDG_RUNTIME_DIR/lucy.
	// Capitals only, as the shell's variables are written: random text seldom starts that way.
	variableDir = regexp.MustCompile(`^\$[A-Z_][A-Z0-9_]*/`)
	// word is one piece of a name written with -, _, ., / or #, as in claude-opus-4-20250514.
	word = regexp.MustCompile(`^([a-z]+|[A-Z]+|[A-Z][a-z]+|[0-9]+|v[0-9]+|[A-Za-z]{1,6}[0-9]{1,3})$`)
	// wordRun is what a secret is made of: base64, base64url, and the punctuation passwords take.
	wordRun = regexp.MustCompile(`^[A-Za-z0-9+/=_.~!@#$%^&*-]+$`)
)

// ClassifyValue is what a variable's value looks like. name only tells a GitHub app's private key
// from any other: what a name says about its value is the reader's to judge.
func ClassifyValue(name, value string) string {
	switch {
	case pemKey.MatchString(value):
		if githubApp.MatchString(strings.ToUpper(name)) {
			return KindGitHubAppKey
		}
		return KindPrivateKey
	case anthropicKey.MatchString(value):
		return KindAnthropicKey
	case openaiKey.MatchString(value):
		return KindOpenAIKey
	case githubToken.MatchString(value):
		return KindGitHubToken
	case otherKeys.MatchString(value), urlSecret(value):
		return KindOtherCredential
	}
	if randomWords(value) != "" {
		return KindHighEntropy
	}
	return KindNone
}

// The checks CredentialCheck names.
const (
	checkName    = "credential-like name"
	checkShape   = "token shape"
	checkHex     = "hex"
	checkEntropy = "entropy"
)

// randomWords is which check finds a word of value random (checkHex or checkEntropy), or "".
func randomWords(value string) string {
	for _, f := range strings.FieldsFunc(value, func(r rune) bool {
		return strings.ContainsRune(" \t\r\n,;:\"'`()[]{}<>|", r)
	}) {
		if check := randomness(f); check != "" {
			return check
		}
	}
	return ""
}

// urlSecret is whether value holds a URL that carries a secret: a password, or a random-looking
// user name, path segment (a webhook's) or query parameter.
func urlSecret(value string) bool {
	for _, s := range urlInValue.FindAllString(value, -1) {
		u, err := url.Parse(s)
		if err != nil {
			// Not one url can read: a user:password@ before the first slash is still one.
			_, rest, _ := strings.Cut(s, "://")
			authority, _, _ := strings.Cut(rest, "/")
			if at := strings.LastIndex(authority, "@"); at >= 0 && strings.Contains(authority[:at], ":") {
				return true
			}
			continue
		}
		if u.User != nil {
			if p, ok := u.User.Password(); ok && p != "" {
				return true
			}
			if highEntropy(u.User.Username()) {
				return true
			}
		}
		if slices.ContainsFunc(strings.Split(u.Path, "/"), highEntropy) {
			return true
		}
		for _, vs := range u.Query() {
			for _, v := range vs {
				if highEntropy(v) {
					return true
				}
			}
		}
	}
	return false
}

// highEntropy is whether one word of a value looks random (randomness).
func highEntropy(s string) bool { return randomness(s) != "" }

// randomness is why one word of a value looks random, or "": checkEntropy for 20 characters or
// more that mix at least two of small letters, capitals and digits with 3.5 bits of entropy each,
// checkHex for 32 hex digits or more, or a UUID. A URL, a path (under a $VARIABLE too), an
// address, a name made of words and a NAME=value pair's name are not.
func randomness(s string) string {
	if _, v, ok := strings.Cut(s, "="); ok && strings.Trim(v, "=") != "" {
		s = v // a flag or an assignment: what it is set to
	}
	if len(s) < 20 || !wordRun.MatchString(s) || strings.Contains(s, "//") {
		return ""
	}
	if strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "~/") ||
		(strings.HasPrefix(s, "/") && strings.Count(s, "/") > 1) {
		return "" // a path
	}
	if dir := variableDir.FindString(s); dir != "" {
		// A path under a variable. Each segment is still judged, so that $X/<secret> is one.
		for _, segment := range strings.Split(s[len(dir):], "/") {
			if check := randomness(segment); check != "" {
				return check
			}
		}
		return ""
	}
	if uuidValue.MatchString(s) || hexValue.MatchString(s) {
		return checkHex
	}
	if address.MatchString(s) || madeOfWords(s) {
		return ""
	}
	var lower, upper, digit int
	count := map[rune]int{}
	for _, r := range s {
		count[r]++
		switch {
		case r >= 'a' && r <= 'z':
			lower = 1
		case r >= 'A' && r <= 'Z':
			upper = 1
		case r >= '0' && r <= '9':
			digit = 1
		}
	}
	if lower+upper+digit < 2 {
		return ""
	}
	bits := 0.0
	for _, n := range count {
		p := float64(n) / float64(len(s))
		bits -= p * math.Log2(p)
	}
	if bits < 3.5 {
		return ""
	}
	return checkEntropy
}

// madeOfWords is whether s is a name: two or more words or numbers joined by -, _, ., / or #.
func madeOfWords(s string) bool {
	parts := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("-_./#", r) })
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !word.MatchString(p) {
			return false
		}
	}
	return true
}
