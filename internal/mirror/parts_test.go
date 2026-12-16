package mirror

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// served checks that each mirror path is answered with what its upstream path holds.
func (f *fixture) served(t *testing.T, paths map[string]string) {
	t.Helper()
	for from, to := range paths {
		f.g.set(to, "body of "+to, "application/octet-stream")
		f.g.asked()
		r := f.get(t, from)
		if r.err != nil || r.status != http.StatusOK || r.body != "body of "+to {
			t.Errorf("GET %s: %d %q (%v)", from, r.status, r.body, r.err)
		}
		if got := f.g.asked(); len(got) != 1 || got[0] != to {
			t.Errorf("GET %s asked the upstream for %v, want %s", from, got, to)
		}
	}
}

// refusedUnasked checks that each path is refused and no upstream hears of it.
func (f *fixture) refusedUnasked(t *testing.T, paths ...string) {
	t.Helper()
	f.g.asked()
	for _, p := range paths {
		r := f.get(t, p)
		if r.err != nil || r.status < 400 || r.status >= 500 {
			t.Errorf("GET %s: %d %q (%v), want a refusal", p, r.status, r.body, r.err)
		}
		if got := f.g.asked(); len(got) != 0 {
			t.Errorf("GET %s reached an upstream: %v", p, got)
		}
	}
}

func TestCrates(t *testing.T) {
	f := newFixture(t)
	want := `{"dl":"` + f.url + `/crates/dl"}`
	if r := f.get(t, "/crates/index/config.json"); r.status != http.StatusOK || r.body != want {
		t.Errorf("config.json: %d %q, want %q", r.status, r.body, want)
	}
	f.served(t, map[string]string{
		"/crates/index/1/a":                          "/cratesindex/1/a",
		"/crates/index/2/cc":                         "/cratesindex/2/cc",
		"/crates/index/3/l/log":                      "/cratesindex/3/l/log",
		"/crates/index/se/rd/serde":                  "/cratesindex/se/rd/serde",
		"/crates/dl/serde/1.0.0/download":            "/cratesfiles/crates/serde/serde-1.0.0.crate",
		"/crates/dl/Inflector/0.11.4/download":       "/cratesfiles/crates/Inflector/Inflector-0.11.4.crate",
		"/crates/dl/libgit2-sys/0.17.0+1.8/download": "/cratesfiles/crates/libgit2-sys/libgit2-sys-0.17.0+1.8.crate",
	})
	f.refusedUnasked(t,
		"/crates/index/se/rd/Serde", "/crates/index/aa/bb/serde", "/crates/index/serde", "/crates/index/3/x/log",
		"/crates/dl/serde/latest/download", "/crates/dl/serde/1.0.0/publish", "/crates/dl/..%2f..%2fx/1.0.0/download",
		"/crates/dl/serde/1.0.0%2f..%2f..%2fx/download", "/crates/api/v1/crates?q=x", "/crates/index/../../x",
	)
}

func TestGems(t *testing.T) {
	f := newFixture(t)
	f.served(t, map[string]string{
		"/rubygems/versions":                                  "/gemsorg/versions",
		"/rubygems/names":                                     "/gemsorg/names",
		"/rubygems/info/rake":                                 "/gemsorg/info/rake",
		"/rubygems/specs.4.8.gz":                              "/gemsorg/specs.4.8.gz",
		"/rubygems/latest_specs.4.8.gz":                       "/gemsorg/latest_specs.4.8.gz",
		"/rubygems/gems/nokogiri-1.18.0-x86_64-linux-gnu.gem": "/gemsorg/gems/nokogiri-1.18.0-x86_64-linux-gnu.gem",
		"/rubygems/quick/Marshal.4.8/rake-13.0.0.gemspec.rz":  "/gemsorg/quick/Marshal.4.8/rake-13.0.0.gemspec.rz",
		"/rubygems/api/v1/versions/rake.json":                 "/gemsorg/api/v1/versions/rake.json",
	})
	// bundler asks for the end of a file it has: the mirror sends the whole one.
	if r := f.get(t, "/rubygems/info/rake", "Range", "bytes=5-"); r.status != http.StatusOK || r.body != "body of /gemsorg/info/rake" {
		t.Errorf("a range: %d %q", r.status, r.body)
	}
	f.refusedUnasked(t,
		"/rubygems/info/..%2fapi", "/rubygems/api/v1/search.json?query=x", "/rubygems/api/v1/api_key", "/rubygems/api/v1/gems/rake.json",
		"/rubygems/gems/../../x.gem", "/rubygems/gems/rake.tar", "/rubygems/internal/ping", "/rubygems/info/a/b",
	)
}

func TestPyPIProjectJSON(t *testing.T) {
	f := newFixture(t)
	f.served(t, map[string]string{"/pypi/pypi/black/json": "/pypiorg/pypi/black/json"})
	f.refusedUnasked(t, "/pypi/pypi/black", "/pypi/pypi//json", "/pypi/pypi/black/1.0/json", "/pypi/pypi/../json")
}

func TestToolchains(t *testing.T) {
	f := newFixture(t)
	f.served(t, map[string]string{
		"/nodejs/index.json":                                       "/nodedist/index.json",
		"/nodejs/v26.14.0/node-v26.14.0-linux-x64.tar.gz":          "/nodedist/v26.14.0/node-v26.14.0-linux-x64.tar.gz",
		"/nodejs-unofficial/v26.14.0/SHASUMS256.txt":               "/nodemusl/v26.14.0/SHASUMS256.txt",
		"/ruby/index.txt":                                          "/rubydist/index.txt",
		"/ruby/3.4/ruby-3.4.7.tar.gz":                              "/rubydist/3.4/ruby-3.4.7.tar.gz",
		"/godl/go1.27.5.linux-amd64.tar.gz":                        "/godist/go1.27.5.linux-amd64.tar.gz",
		"/godl/go1.27rc1.linux-arm64.tar.gz.sha256":                "/godist/go1.27rc1.linux-arm64.tar.gz.sha256",
		"/rust/dist/channel-rust-stable.toml":                      "/rustlang/dist/channel-rust-stable.toml",
		"/rust/dist/2026-12-01/rust-std-1.100.1-x86_64.tar.xz":     "/rustlang/dist/2026-12-01/rust-std-1.100.1-x86_64.tar.xz",
		"/rust/rustup/dist/x86_64-unknown-linux-gnu/rustup-init":   "/rustlang/rustup/dist/x86_64-unknown-linux-gnu/rustup-init",
		"/github/oven-sh/bun/releases/download/bun-v1.4.5/bun.zip": "/githubcom/oven-sh/bun/releases/download/bun-v1.4.5/bun.zip",
		"/github/astral-sh/python-build-standalone/releases/download/20261215/cpython-3.13.18%2B20261215.tar.gz": "/githubcom/astral-sh/python-build-standalone/releases/download/20261215/cpython-3.13.18%2B20261215.tar.gz",
		"/mise-versions/data/node.toml":                                                               "/miseversions/data/node.toml",
		"/mise-versions/api/github/repos/jdx/ruby/releases":                                           "/miseversions/api/github/repos/jdx/ruby/releases",
		"/mise-versions/api/github/repos/astral-sh/uv/attestations/sha256:" + strings.Repeat("a", 64): "/miseversions/api/github/repos/astral-sh/uv/attestations/sha256:" + strings.Repeat("a", 64),
		"/sigstore-tuf/15.root.json":                                                                  "/tuf/15.root.json",
	})
	f.refusedUnasked(t,
		"/nodejs/", "/nodejs/v26.14.0/..%2f..%2fx", "/nodejs/docs/index.html", "/nodejs-unofficial/../x",
		"/ruby/3.4/passwd", "/godl/google-cloud-sdk.tar.gz", "/godl/go1.27.5.linux-amd64.tar.gz/x",
		"/rust/rustup-init.sh", "/rust/dist/%2e%2e/x",
		"/github/oven-sh/bun/archive/refs/tags/x.zip", "/github/acme/widgets/releases/download/v1/x.zip",
		"/github/oven-sh/bun/releases/download/v1/..%2f..%2f..%2fx", "/github/login",
		"/mise-versions/api/token", "/mise-versions/track", "/sigstore-tuf/..%2fx", "/sigstore-tuf/a//b",
	)
}

// Only a release list's page number is passed on; any other query is dropped.
func TestMiseVersionsPage(t *testing.T) {
	f := newFixture(t)
	f.g.set("/miseversions/api/github/repos/jdx/ruby/releases", "[]", "application/json")
	f.g.set("/miseversions/data/node.toml", "x", "text/plain")
	f.g.set("/nodedist/index.json", "[]", "application/json")
	for path, query := range map[string]string{
		"/mise-versions/api/github/repos/jdx/ruby/releases?page=2":          "page=2",
		"/mise-versions/api/github/repos/jdx/ruby/releases?page=2&secret=x": "",
		"/mise-versions/data/node.toml?page=2":                              "",
		"/nodejs/index.json?page=2":                                         "",
	} {
		f.m.cache.max = 0
		f.m.Sweep()
		f.g.mu.Lock()
		f.g.seen = nil
		f.g.mu.Unlock()
		wantStatus(t, path, f.get(t, path), http.StatusOK)
		f.g.mu.Lock()
		if len(f.g.seen) != 1 {
			t.Errorf("GET %s: asked %d times, want 1", path, len(f.g.seen))
		} else if got := f.g.seen[0].URL.RawQuery; got != query {
			t.Errorf("GET %s: query %q, want %q", path, got, query)
		}
		f.g.mu.Unlock()
	}
}

func TestReleaseRedirects(t *testing.T) {
	f := newFixture(t)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the mirror followed a redirect to another host")
		_, _ = io.WriteString(w, "elsewhere")
	}))
	defer elsewhere.Close()
	f.g.set("/bucket/asset", "the asset", "application/octet-stream")
	for name, c := range map[string]struct {
		to     string
		status int
	}{
		"listed":      {f.g.URL + "/bucket/asset", http.StatusOK},
		"elsewhere":   {elsewhere.URL + "/x", http.StatusBadGateway},
		"other-repo":  {f.g.URL + "/githubcom/acme/widgets/releases/download/v1/x", http.StatusBadGateway},
		"other-pages": {f.g.URL + "/githubcom/oven-sh/bun/archive/x", http.StatusBadGateway},
	} {
		f.g.redirect("/githubcom/oven-sh/bun/releases/download/v1/"+name, c.to)
		wantStatus(t, name, f.get(t, "/github/oven-sh/bun/releases/download/v1/"+name), c.status)
	}
}
