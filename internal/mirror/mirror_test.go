package mirror

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/blake2b"
	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/dirhash"
	"golang.org/x/mod/sumdb/note"
)

// registry is one fake server standing in for every upstream, each under its own prefix, and
// remembering what it was asked for.
type registry struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string]string // path -> body
	heads map[string]http.Header
	seen  []*http.Request
}

func (g *registry) set(path, body, contentType string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files[path] = body
	g.heads[path] = http.Header{"Content-Type": {contentType}}
}

func (g *registry) redirect(path, to string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files[path] = ""
	g.heads[path] = http.Header{"Location": {to}}
}

// asked is the paths the upstreams were asked for, since the last call.
func (g *registry) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, r := range g.seen {
		out = append(out, r.URL.EscapedPath())
	}
	g.seen = nil
	return out
}

type fixture struct {
	g      *registry
	m      *Server
	url    string // the mirror's
	cache  string
	modZip []byte
}

const (
	testModule  = "github.com/acme/widgets"
	testVersion = "v1.0.0"
	testGoMod   = "module github.com/acme/widgets\n\ngo 1.21\n"
)

func moduleZip(t *testing.T, content string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range map[string]string{"go.mod": testGoMod, "widgets.go": content} {
		w, err := z.Create(testModule + "@" + testVersion + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// newFixture starts the fake registries, with a checksum database that has testModule, and a mirror
// of them.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	g := &registry{files: map[string]string{}, heads: map[string]http.Header{}}
	f := &fixture{g: g, cache: t.TempDir(), modZip: moduleZip(t, "package widgets\n")}

	zf := filepath.Join(t.TempDir(), "m.zip")
	if err := os.WriteFile(zf, f.modZip, 0o600); err != nil {
		t.Fatal(err)
	}
	zh, err := dirhash.HashZip(zf, dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	mh, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(testGoMod)), nil })
	if err != nil {
		t.Fatal(err)
	}
	skey, vkey, err := note.GenerateKey(rand.Reader, sumDBName)
	if err != nil {
		t.Fatal(err)
	}
	db := sumdb.NewServer(sumdb.NewTestServer(skey, func(path, vers string) ([]byte, error) {
		if path != testModule || vers != testVersion {
			return nil, os.ErrNotExist
		}
		return []byte(fmt.Sprintf("%s %s %s\n%s %s/go.mod %s\n", path, vers, zh, path, vers, mh)), nil
	}))

	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.seen = append(g.seen, r.Clone(r.Context()))
		p := r.URL.EscapedPath()
		body, ok := g.files[p]
		head := g.heads[p]
		g.mu.Unlock()
		if rest, found := strings.CutPrefix(p, "/sumdb"); found && !ok {
			r.URL.Path, r.URL.RawPath = rest, ""
			db.ServeHTTP(w, r)
			return
		}
		if !ok {
			http.Error(w, "not found: "+p, http.StatusNotFound)
			return
		}
		for k, v := range head {
			w.Header()[k] = v
		}
		if head.Get("Location") != "" {
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(g.Close)

	u := Upstreams{GoProxy: g.URL + "/goproxy", SumDB: g.URL + "/sumdb", NPM: g.URL + "/npmjs", PyPI: g.URL + "/pypiorg",
		Files: g.URL + "/pythonhosted", SumDBKey: vkey, Redirects: []string{g.URL + "/bucket/"},
		CratesIndex: g.URL + "/cratesindex", Crates: g.URL + "/cratesfiles", Gems: g.URL + "/gemsorg",
		NodeDist: g.URL + "/nodedist", NodeMusl: g.URL + "/nodemusl", RubyDist: g.URL + "/rubydist", GoDist: g.URL + "/godist",
		Rust: g.URL + "/rustlang", GitHub: g.URL + "/githubcom", MiseVersions: g.URL + "/miseversions", Sigstore: g.URL + "/tuf"}
	f.m, err = New(Config{Cache: f.cache, Upstreams: u})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(f.m)
	t.Cleanup(s.Close)
	f.url = s.URL

	base := "/goproxy/" + testModule + "/@v/" + testVersion
	g.set(base+".zip", string(f.modZip), "application/zip")
	g.set(base+".mod", testGoMod, "text/plain; charset=UTF-8")
	g.set(base+".info", `{"Version":"v1.0.0"}`, "application/json")
	g.set("/goproxy/"+testModule+"/@v/list", "v1.0.0\n", "text/plain")
	return f
}

type reply struct {
	status int
	body   string
	head   http.Header
	err    error
}

// do asks the mirror, with the path exactly as given (no cleaning) and no redirect followed.
func (f *fixture) do(t *testing.T, method, path string, head ...string) reply {
	t.Helper()
	req, err := http.NewRequest(method, f.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Opaque = path
	if before, query, found := strings.Cut(path, "?"); found {
		req.URL.Opaque, req.URL.RawQuery = before, query
	}
	for i := 0; i+1 < len(head); i += 2 {
		req.Header.Set(head[i], head[i+1])
	}
	res, err := (&http.Transport{}).RoundTrip(req)
	if err != nil {
		return reply{err: err}
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	return reply{res.StatusCode, string(b), res.Header, err}
}

func (f *fixture) get(t *testing.T, path string, head ...string) reply {
	t.Helper()
	return f.do(t, http.MethodGet, path, head...)
}

func wantStatus(t *testing.T, what string, r reply, status int) {
	t.Helper()
	if r.err != nil || r.status != status {
		t.Errorf("%s: %d %q (%v), want %d", what, r.status, r.body, r.err, status)
	}
}

func TestOnlyGetAndHead(t *testing.T) {
	f := newFixture(t)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, "PROPFIND"} {
		for _, p := range []string{"/npm/left-pad", "/npm/-/npm/v1/security/advisories/bulk", "/pypi/simple/six/", "/go/" + testModule + "/@v/list", "/healthz"} {
			wantStatus(t, m+" "+p, f.do(t, m, p), http.StatusMethodNotAllowed)
		}
	}
	if got := f.g.asked(); len(got) != 0 {
		t.Errorf("a refused method reached an upstream: %v", got)
	}
}

func TestNothingOfTheRequestIsForwardedButThePath(t *testing.T) {
	f := newFixture(t)
	f.g.set("/npmjs/left-pad", `{"name":"left-pad"}`, "application/json")
	r := f.get(t, "/npm/left-pad?write=true&token=abc", "Authorization", "Bearer abc", "Cookie", "a=b", "X-Data", "abc", "User-Agent", "abc", "Referer", "http://abc/")
	wantStatus(t, "metadata", r, http.StatusOK)
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	if len(f.g.seen) != 1 {
		t.Fatalf("asked %d times", len(f.g.seen))
	}
	up := f.g.seen[0]
	if up.URL.RawQuery != "" || up.Header.Get("Authorization") != "" || up.Header.Get("Cookie") != "" ||
		up.Header.Get("X-Data") != "" || up.Header.Get("Referer") != "" || up.UserAgent() != userAgent {
		t.Errorf("forwarded: query %q, headers %v", up.URL.RawQuery, up.Header)
	}
}

func TestTraversalAndEncodedSeparatorsAreRefused(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{
		"/go/../npm/left-pad",
		"/go/github.com/acme/widgets/@v/../../../../etc/passwd",
		"/go/github.com/acme/%2e%2e/@v/list",
		"/go/github.com%2facme%2fwidgets/@v/list",
		"/go/github.com/acme/widgets/%40v/list",
		"/go/github.com/acme/widgets/@v/..%2f..%2flist",
		"/go/sumdb/sum.golang.org/tile/8/0/..%2f..%2fx",
		"/go/sumdb/sum.golang.org/../latest",
		"/go//github.com/acme/widgets/@v/list",
		"/npm/../pypi/simple/six/",
		"/npm/%2e%2e/%2e%2e/etc/passwd",
		"/npm/..%2f..%2fetc",
		"/npm/left-pad/-/..%2f..%2fsecret.tgz",
		"/npm/left-pad/-/../../x.tgz",
		"/npm/@scope%2f..%2fx",
		"/npm/@../x",
		"/npm/left%5cpad",
		"/npm/left%00pad",
		"/npm/left%252fpad",
		"/npm//left-pad",
		"/pypi/simple/../../etc/passwd",
		"/pypi/simple/..%2f..%2fjson/",
		"/pypi/files/packages/aa/bb/" + strings.Repeat("c", 60) + "/..%2f..%2fx",
		"/pypi/files/packages/../../simple/six/",
		"/pypi/files/https://example.com/x",
		"/pypi/pypi/six/1.0/json",
		"/pypi/pypi/..%2f..%2fsimple/json",
		"/https://registry.npmjs.org/left-pad",
		"//example.com/left-pad",
	} {
		r := f.get(t, p)
		if r.err != nil || r.status < 400 || r.status >= 500 {
			t.Errorf("GET %s: %d %q (%v), want a refusal", p, r.status, r.body, r.err)
		}
	}
	if got := f.g.asked(); len(got) != 0 {
		t.Errorf("a refused path reached an upstream: %v", got)
	}
}

func TestRedirects(t *testing.T) {
	f := newFixture(t)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the mirror followed a redirect to another host")
		_, _ = io.WriteString(w, "elsewhere")
	}))
	defer elsewhere.Close()

	f.g.set("/bucket/pkg.tgz", "from the bucket", "application/octet-stream")
	f.g.redirect("/npmjs/ok/-/ok-1.0.0.tgz", f.g.URL+"/bucket/pkg.tgz")
	if r := f.get(t, "/npm/ok/-/ok-1.0.0.tgz"); r.status != http.StatusOK || r.body != "from the bucket" {
		t.Errorf("a redirect to a listed place: %d %q", r.status, r.body)
	}
	for name, to := range map[string]string{
		"host":     elsewhere.URL + "/npmjs/x",
		"path":     f.g.URL + "/private/x",
		"dots":     f.g.URL + "/bucket/../private/x",
		"userinfo": strings.Replace(f.g.URL, "//", "//user@", 1) + "/bucket/pkg.tgz",
	} {
		f.g.redirect("/npmjs/"+name+"/-/"+name+"-1.0.0.tgz", to)
		f.g.redirect("/npmjs/"+name, to)
		wantStatus(t, "tarball redirected elsewhere: "+name, f.get(t, "/npm/"+name+"/-/"+name+"-1.0.0.tgz"), http.StatusBadGateway)
		wantStatus(t, "metadata redirected elsewhere: "+name, f.get(t, "/npm/"+name), http.StatusBadGateway)
	}
}

func TestPublicUpstreamsAreFixed(t *testing.T) {
	u := Public()
	got := []string{u.GoProxy, u.SumDB, u.NPM, u.PyPI, u.Files, u.CratesIndex, u.Crates, u.Gems,
		u.NodeDist, u.NodeMusl, u.RubyDist, u.GoDist, u.Rust, u.GitHub, u.MiseVersions, u.Sigstore}
	want := []string{"https://proxy.golang.org", "https://sum.golang.org", "https://registry.npmjs.org", "https://pypi.org", "https://files.pythonhosted.org",
		"https://index.crates.io", "https://static.crates.io", "https://rubygems.org",
		"https://nodejs.org/dist", "https://unofficial-builds.nodejs.org/download/release", "https://cache.ruby-lang.org/pub/ruby",
		"https://dl.google.com/go", "https://static.rust-lang.org", "https://github.com", "https://mise-versions.jdx.dev", "https://tuf-repo-cdn.sigstore.dev"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("upstreams %v, want %v", got, want)
	}
	redirects := "https://storage.googleapis.com/proxy-golang-org-prod/ https://release-assets.githubusercontent.com/ https://objects.githubusercontent.com/"
	if got := strings.Join(u.Redirects, " "); got != redirects {
		t.Errorf("redirects %s: only the Go proxy's bucket and GitHub's release files", got)
	}
}

func TestGoModules(t *testing.T) {
	f := newFixture(t)
	base := "/go/" + testModule + "/@v/" + testVersion
	if r := f.get(t, "/go/"+testModule+"/@v/list"); r.body != "v1.0.0\n" {
		t.Errorf("list: %d %q", r.status, r.body)
	}
	wantStatus(t, "info", f.get(t, base+".info"), http.StatusOK)
	if r := f.get(t, base+".mod"); r.status != http.StatusOK || r.body != testGoMod {
		t.Errorf("mod: %d %q", r.status, r.body)
	}
	if r := f.get(t, base+".zip"); r.status != http.StatusOK || r.body != string(f.modZip) {
		t.Errorf("zip: %d, %d bytes", r.status, len(r.body))
	}
	// A version that doesn't exist is the proxy's answer, which the go command tells from a failure.
	wantStatus(t, "missing", f.get(t, "/go/"+testModule+"/@v/v9.9.9.info"), http.StatusNotFound)
	// Checked and kept: served again with the upstream gone.
	f.g.Close()
	if r := f.get(t, base+".zip"); r.status != http.StatusOK || r.body != string(f.modZip) {
		t.Errorf("cached zip: %d, %d bytes", r.status, len(r.body))
	}
}

func TestGoModuleThatDoesNotMatchTheChecksumDatabase(t *testing.T) {
	f := newFixture(t)
	base := "/goproxy/" + testModule + "/@v/" + testVersion
	f.g.set(base+".zip", string(moduleZip(t, "package widgets // tampered\n")), "application/zip")
	f.g.set(base+".mod", testGoMod+"require github.com/evil/x v1.0.0\n", "text/plain")
	for _, ext := range []string{".zip", ".mod"} {
		for range 2 { // not kept either
			r := f.get(t, "/go/"+testModule+"/@v/"+testVersion+ext)
			if r.status != http.StatusBadGateway || !strings.Contains(r.body, "doesn't match") {
				t.Errorf("a tampered %s: %d %q", ext, r.status, r.body)
			}
		}
	}
	// A module the database doesn't know is not served unchecked.
	f.g.set("/goproxy/github.com/acme/unknown/@v/v1.0.0.mod", "module github.com/acme/unknown\n", "text/plain")
	if r := f.get(t, "/go/github.com/acme/unknown/@v/v1.0.0.mod"); r.status != http.StatusBadGateway || !strings.Contains(r.body, "can't be checked") {
		t.Errorf("an unknown module: %d %q", r.status, r.body)
	}
}

func TestGoModuleHosts(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{
		"/go/stolen-data.example.com/x/@v/list",
		"/go/example.com/x/@latest",
		"/go/github.com.example.com/x/@v/v1.0.0.info",
		"/go/sumdb/sum.golang.org/lookup/example.com/x@v1.0.0",
	} {
		r := f.get(t, p)
		host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(p, "/go/sumdb/sum.golang.org/lookup/"), "/go/"), "/")
		if r.status != http.StatusForbidden || !strings.Contains(r.body, host) {
			t.Errorf("GET %s: %d %q, want 403 naming %s", p, r.status, r.body, host)
		}
	}
	if got := f.g.asked(); len(got) != 0 {
		t.Errorf("an unlisted host reached an upstream: %v", got)
	}
}

func TestSumDB(t *testing.T) {
	f := newFixture(t)
	wantStatus(t, "supported", f.get(t, "/go/sumdb/sum.golang.org/supported"), http.StatusOK)
	if r := f.get(t, "/go/sumdb/sum.golang.org/lookup/"+testModule+"@"+testVersion); r.status != http.StatusOK || !strings.Contains(r.body, testModule) {
		t.Errorf("lookup: %d %q", r.status, r.body)
	}
	wantStatus(t, "latest", f.get(t, "/go/sumdb/sum.golang.org/latest"), http.StatusOK)
	wantStatus(t, "tile", f.get(t, "/go/sumdb/sum.golang.org/tile/8/0/000.p/1"), http.StatusOK)
	// Another database: 410, so the go command doesn't go to it directly as it would after 404.
	wantStatus(t, "another database", f.get(t, "/go/sumdb/sum.example.com/supported"), http.StatusGone)
	for _, p := range []string{"lookup/" + testModule + "@main", "tile/8/0/abc", "publish", "lookup/x"} {
		if r := f.get(t, "/go/sumdb/sum.golang.org/"+p); r.status < 400 {
			t.Errorf("%s: %d", p, r.status)
		}
	}
}

func TestNPM(t *testing.T) {
	f := newFixture(t)
	doc := `{"name":"@acme/widgets","versions":{"1.0.0":{"dist":{"tarball":"` + f.g.URL + `/npmjs/@acme/widgets/-/widgets-1.0.0.tgz"}}}}`
	f.g.set("/npmjs/@acme%2fwidgets", doc, "application/vnd.npm.install-v1+json")
	f.g.set("/npmjs/@acme/widgets/-/widgets-1.0.0.tgz", "tarball", "application/octet-stream")

	// npm gets the registry's addresses, which it records in package-lock.json.
	r := f.get(t, "/npm/@acme%2fwidgets", "User-Agent", "npm/11.0.0 node/v26", "Accept", npmInstall)
	if r.status != http.StatusOK || r.body != doc {
		t.Errorf("npm: %d %q, want the document unchanged", r.status, r.body)
	}
	// pnpm fetches the address as it is: the mirror's.
	r = f.get(t, "/npm/@acme%2fwidgets", "User-Agent", "pnpm/12.0.0 npm/? node/v26", "Accept", npmInstall)
	want := `"tarball":"` + f.url + `/npm/@acme/widgets/-/widgets-1.0.0.tgz"`
	if r.status != http.StatusOK || !strings.Contains(r.body, want) {
		t.Errorf("pnpm: %d %q, want %s", r.status, r.body, want)
	}
	// Yarn 1 records the address it is given, so it gets the one it records without the mirror.
	r = f.get(t, "/npm/@acme%2fwidgets", "User-Agent", "yarn/1.22.22 npm/? node/v26", "Accept", npmInstall)
	want = `"tarball":"https://registry.yarnpkg.com/@acme/widgets/-/widgets-1.0.0.tgz"`
	if r.status != http.StatusOK || !strings.Contains(r.body, want) {
		t.Errorf("yarn 1: %d %q, want %s", r.status, r.body, want)
	}
	// Bun records "" for the default registry, and builds the address from the one it is given.
	r = f.get(t, "/npm/@acme%2fwidgets", "User-Agent", "Bun/1.4.5", "Accept", npmInstall)
	want = `"dist":{"tarball":"","x-tarball":"@acme/widgets/-/widgets-1.0.0.tgz"}`
	if r.status != http.StatusOK || !strings.Contains(r.body, want) || !json.Valid([]byte(r.body)) {
		t.Errorf("bun: %d %q, want %s", r.status, r.body, want)
	}
	// What is cached is the registry's own, whoever asked first.
	if r := f.get(t, "/npm/@acme%2Fwidgets", "User-Agent", "npm/11.0.0", "Accept", npmInstall); r.body != doc {
		t.Errorf("npm after pnpm: %q", r.body)
	}
	for _, p := range []string{"/npm/@acme/widgets/-/widgets-1.0.0.tgz", "/npm/@acme%2fwidgets/-/widgets-1.0.0.tgz"} {
		if r := f.get(t, p); r.status != http.StatusOK || r.body != "tarball" {
			t.Errorf("%s: %d %q", p, r.status, r.body)
		}
	}
	if r := f.do(t, http.MethodHead, "/npm/@acme/widgets/-/widgets-1.0.0.tgz"); r.status != http.StatusOK || r.body != "" {
		t.Errorf("HEAD: %d %q", r.status, r.body)
	}
	wantStatus(t, "ping", f.get(t, "/npm/-/ping"), http.StatusOK)
	f.g.asked()
	for _, p := range []string{"/npm/-/v1/search", "/npm/-/all", "/npm/-/whoami", "/npm/-/user/org.couchdb.user:x", "/npm/%2d/whoami"} {
		if r := f.get(t, p); r.status < 400 {
			t.Errorf("%s: %d, the mirror has no listing and no account", p, r.status)
		}
	}
	if got := f.g.asked(); len(got) != 0 {
		t.Errorf("a registry endpoint reached the upstream: %v", got)
	}
}

func pypiPath(t *testing.T, name, content string) string {
	t.Helper()
	sum := blake2b.Sum256([]byte(content))
	h := hex.EncodeToString(sum[:])
	return "packages/" + h[:2] + "/" + h[2:4] + "/" + h[4:] + "/" + name
}

func TestPyPIIndex(t *testing.T) {
	f := newFixture(t)
	path := pypiPath(t, "zope_interface-1.0-py3-none-any.whl", "wheel")
	url := f.g.URL + "/pythonhosted/" + path
	f.g.set("/pypiorg/simple/zope-interface/", `<a href="`+url+`#sha256=ab">x</a>`, "text/html")
	r := f.get(t, "/pypi/simple/Zope_.Interface/") // PEP 503: one name per project
	if want := `<a href="../../files/` + path + `#sha256=ab">x</a>`; r.status != http.StatusOK || r.body != want {
		t.Errorf("HTML: %d %q, want %q", r.status, r.body, want)
	}
	doc, _ := json.Marshal(map[string]any{"name": "six", "files": []map[string]any{{"url": url, "hashes": map[string]string{"sha256": "ab"}, "size": 5}}})
	f.g.set("/pypiorg/simple/six/", string(doc), pypiJSON)
	r = f.get(t, "/pypi/simple/six/", "Accept", pypiJSON+", text/html;q=0.1")
	var got struct {
		Name  string
		Files []struct {
			URL    string
			Hashes map[string]string
			Size   int
		}
	}
	if err := json.Unmarshal([]byte(r.body), &got); err != nil || len(got.Files) != 1 {
		t.Fatalf("JSON: %d %q: %v", r.status, r.body, err)
	}
	if got.Name != "six" || got.Files[0].URL != "../../files/"+path || got.Files[0].Hashes["sha256"] != "ab" || got.Files[0].Size != 5 {
		t.Errorf("JSON: %+v", got)
	}
	if r := f.get(t, "/pypi/simple/six"); r.status != http.StatusMovedPermanently || r.head.Get("Location") != "six/" {
		t.Errorf("without the slash: %d %q", r.status, r.head.Get("Location"))
	}
}

func TestPyPIFiles(t *testing.T) {
	f := newFixture(t)
	content := strings.Repeat("wheel ", 20000)
	good := pypiPath(t, "a-1.0+local-py3-none-any.whl", content)
	f.g.set("/pythonhosted/"+strings.ReplaceAll(good, "+", "%2B"), content, "application/octet-stream")
	f.g.set("/pythonhosted/"+good+".metadata", "Metadata-Version: 2.4\n", "text/plain")
	if r := f.get(t, "/pypi/files/"+strings.ReplaceAll(good, "+", "%2B")); r.err != nil || r.status != http.StatusOK || r.body != content {
		t.Errorf("a file: %d, %d bytes (%v)", r.status, len(r.body), r.err)
	}
	if r := f.get(t, "/pypi/files/"+good+".metadata"); r.status != http.StatusOK || !strings.HasPrefix(r.body, "Metadata-Version") {
		t.Errorf("metadata: %d %q", r.status, r.body)
	}

	// A file whose bytes aren't the ones its address names never arrives whole, and isn't kept.
	bad := pypiPath(t, "b-1.0.tar.gz", content)
	f.g.set("/pythonhosted/"+bad, content+"tampered", "application/octet-stream")
	for range 2 {
		f.g.asked()
		r := f.get(t, "/pypi/files/"+bad)
		if r.err == nil {
			t.Errorf("a tampered file arrived: %d, %d bytes", r.status, len(r.body))
		}
		if len(f.g.asked()) != 1 {
			t.Error("a tampered file was cached")
		}
	}
}

func TestCacheSweep(t *testing.T) {
	f := newFixture(t)
	for _, n := range []string{"a", "b", "c"} {
		f.g.set("/npmjs/"+n+"/-/"+n+"-1.0.0.tgz", strings.Repeat(n, 1000), "application/octet-stream")
		wantStatus(t, n, f.get(t, "/npm/"+n+"/-/"+n+"-1.0.0.tgz"), http.StatusOK)
	}
	f.m.cache.max = 2200
	f.m.Sweep()
	f.g.asked()
	for _, n := range []string{"c", "a"} {
		wantStatus(t, n, f.get(t, "/npm/"+n+"/-/"+n+"-1.0.0.tgz"), http.StatusOK)
	}
	// The oldest went, and only it.
	if got := f.g.asked(); len(got) != 1 || got[0] != "/npmjs/a/-/a-1.0.0.tgz" {
		t.Errorf("asked after the sweep: %v, want a alone", got)
	}
}
