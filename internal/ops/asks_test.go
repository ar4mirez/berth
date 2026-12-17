package ops

import (
	"strings"
	"testing"
)

func TestAskFlags(t *testing.T) {
	for entry, want := range map[string]string{
		"files.example.com":               "",
		"api.github.com":                  "",
		"pypi.org":                        "",
		"registry.npmjs.org":              "",
		"pypl.org":                        "lookalike",
		"registry.npmsj.org":              "lookalike",
		"xn--pypi-9za.org":                "punycode",
		"aGVsbG8gd29ybGQ1234.example.com": "random",
		"c29tZS1zZWNyZXQtdmFsdWUtMTIzNDU2.example": "random",
		"my-bucket.s3.amazonaws.com":               "uploads",
		"someone.github.io":                        "uploads",
		"webhook.site":                             "uploads",
		"com":                                      "broad",
		"203.0.113.7":                              "address",
		"10.1.2.3":                                 "private address",
		"169.254.169.254":                          "private address",
		"100.100.0.1":                              "private address",
		"8.8.8.8":                                  "resolver address",
		"203.0.0.0/16":                             "broad",
		"0.0.0.0/0":                                "resolver broad",
		"mode off":                                 "off",
		"@python":                                  "",
	} {
		var got []string
		for _, f := range askFlags(entry, AskKind(entry)) {
			got = append(got, f.Code)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: flags %q, want %q", entry, got, want)
		}
	}
}

func TestListed(t *testing.T) {
	conf := []byte("# mode off\nmode on\n  pypi.org  # the index\n*.allowed.example\n@python\n")
	for entry, want := range map[string]bool{
		"pypi.org": true, "files.pypi.org": true, "a.b.allowed.example": true, "allowed.example": false,
		"@python": true, "@go": false, "notpypi.org": false, "mode off": false, "203.0.113.7": false,
	} {
		if got := Listed(conf, entry); got != want {
			t.Errorf("%s: listed %v", entry, got)
		}
	}
	for content, want := range map[string]string{"": "on", "mode off\n": "off", "mode  off # for now\n": "off", "mode off\nmode on\n": "on", "modeoff\n": "on"} {
		if got := FirewallMode([]byte(content)); got != want {
			t.Errorf("%q: mode %s", content, got)
		}
	}
}

// TestNotAskable: an ask is for one host, by name or address. The suffixes refused are from the
// Public Suffix List (publicsuffix.org: "com", "co.uk", "github.io", "herokuapp.com") or are a
// parent of a domain whose names are anyone's ("amazonaws.com", "googleapis.com"), or sits right
// above one of the list's wildcard rules ("*.compute.amazonaws.com", "*.elb.amazonaws.com").
func TestNotAskable(t *testing.T) {
	for entry, askable := range map[string]bool{
		"files.example.com":          true,
		"Files.Example.com":          true,
		"someone.github.io":          true,
		"my-bucket.s3.amazonaws.com": true,
		"example.co.uk":              true,
		"203.0.113.7":                true,
		"mode off":                   true,
		"com":                        false,
		"localhost":                  false,
		"co.uk":                      false,
		"com.au":                     false,
		"github.io":                  false,
		"herokuapp.com":              false,
		"amazonaws.com":              false,
		"googleapis.com":             false,
		"storage.googleapis.com":     false,
		"compute.amazonaws.com":      false,
		"elb.amazonaws.com":          false,
		"*.example.com":              false,
		"*.github.io":                false,
		"@node":                      false,
		"203.0.113.0/24":             false,
		"0.0.0.0/0":                  false,
		"203.0.113.7/32":             false,
	} {
		if got := NotAskable(entry) == ""; got != askable {
			t.Errorf("%s: askable %v (%q), want %v", entry, got, NotAskable(entry), askable)
		}
	}
}
