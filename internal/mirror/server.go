// Package mirror is berth-egress's package mirror: the one component that org containers in mirror
// mode can reach for Go modules (with the checksum database), npm and PyPI, so that those
// registries leave their allowlist (docs/guides/mirror.md).
//
// It is an HTTP server with a fixed set of upstreams. It serves GET and HEAD only, forwards nothing
// of a request but the path it has validated (no query, header, cookie or body), follows a redirect
// only back to an upstream it knows, and keeps what it fetched in a cache keyed by the whole
// upstream URL. Go modules are checked against the checksum database before they are kept or served,
// as the go command checks them; PyPI files against the hash in their address.
package mirror

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/mod/sumdb"
)

// Path prefixes under which each ecosystem is served.
const (
	GoPath   = "/go"
	NPMPath  = "/npm"
	PyPIPath = "/pypi"
	Health   = "/healthz"
)

// listTTL is how long a document that can change (a version list, a package's metadata) is served
// from the cache before the upstream is asked again.
const listTTL = 5 * time.Minute

// sumDBName is the checksum database the Go toolchain uses, and the only one proxied.
const sumDBName = "sum.golang.org"

// Upstreams are the registries the mirror reads from. There is no flag or variable that changes
// them: Public is what the program serves, and only tests use others.
type Upstreams struct {
	GoProxy string // the Go module proxy
	SumDB   string // the checksum database
	NPM     string // the npm registry
	PyPI    string // PyPI, whose simple index is under /simple/
	Files   string // PyPI's files
	// SumDBKey is the checksum database's verifier key.
	SumDBKey string
	// Redirects are the other places an upstream may redirect to, as URL prefixes ending in "/".
	Redirects []string
}

// Public is the public registries. The key is sum.golang.org's, as in the Go toolchain
// (src/cmd/go/internal/modfetch/key.go); the go command in the org verifies on its own as well.
func Public() Upstreams {
	return Upstreams{
		GoProxy:  "https://proxy.golang.org",
		SumDB:    "https://sum.golang.org",
		NPM:      "https://registry.npmjs.org",
		PyPI:     "https://pypi.org",
		Files:    "https://files.pythonhosted.org",
		SumDBKey: "sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8",
		// Large module zips (a Go toolchain) are served from the proxy's bucket.
		Redirects: []string{"https://storage.googleapis.com/proxy-golang-org-prod/"},
	}
}

// Config configures a Server.
type Config struct {
	// Cache is the directory the mirror keeps what it fetched in. It alone writes there.
	Cache string
	// MaxBytes is the cache's size limit: the least recently used entries go first. 0: no limit.
	MaxBytes int64
	// GoHosts are module hosts fetched besides DefaultGoHosts.
	GoHosts []string
	// Upstreams are Public unless a test says otherwise.
	Upstreams Upstreams
	// Transport reaches the upstreams; nil is http.DefaultTransport's settings.
	Transport http.RoundTripper
	// Log receives refused requests and upstream failures; nil discards them.
	Log *log.Logger
}

// Server is the mirror.
type Server struct {
	up      Upstreams
	cache   *cache
	client  *http.Client
	goHosts map[string]bool
	sum     *sumdb.Client
	log     *log.Logger
}

// New prepares the cache and returns the mirror.
func New(c Config) (*Server, error) {
	if c.Upstreams.GoProxy == "" {
		c.Upstreams = Public()
	}
	if c.Log == nil {
		c.Log = log.New(io.Discard, "", 0)
	}
	cc, err := openCache(c.Cache, c.MaxBytes)
	if err != nil {
		return nil, err
	}
	s := &Server{up: c.Upstreams, cache: cc, log: c.Log, goHosts: map[string]bool{}}
	for _, h := range DefaultGoHosts {
		s.goHosts[h] = true
	}
	for _, h := range c.GoHosts {
		s.goHosts[strings.ToLower(strings.TrimSpace(h))] = true
	}
	allowed, err := redirectPrefixes(c.Upstreams)
	if err != nil {
		return nil, err
	}
	t := c.Transport
	if t == nil {
		d := http.DefaultTransport.(*http.Transport).Clone()
		d.ResponseHeaderTimeout = time.Minute
		t = d
	}
	s.client = &http.Client{Transport: t, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !redirectAllowed(allowed, req.URL) {
			return fmt.Errorf("refused a redirect to %s://%s", req.URL.Scheme, req.URL.Host)
		}
		return nil
	}}
	s.sum = sumdb.NewClient(&sumOps{s: s, key: c.Upstreams.SumDBKey})
	return s, nil
}

// redirectPrefixes are the URLs a redirect may lead to.
func redirectPrefixes(u Upstreams) ([]*url.URL, error) {
	var out []*url.URL
	for _, p := range append([]string{u.GoProxy, u.SumDB, u.NPM, u.PyPI, u.Files}, u.Redirects...) {
		x, err := url.Parse(strings.TrimSuffix(p, "/") + "/")
		if err != nil {
			return nil, fmt.Errorf("upstream %q: %w", p, err)
		}
		out = append(out, x)
	}
	return out, nil
}

// redirectAllowed is whether to is under one of the prefixes: the same scheme and host, exactly.
func redirectAllowed(prefixes []*url.URL, to *url.URL) bool {
	if to.User != nil {
		return false
	}
	p := to.Path
	if p == "" {
		p = "/"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	for _, a := range prefixes {
		if a.Scheme == to.Scheme && strings.EqualFold(a.Host, to.Host) && strings.HasPrefix(p, a.Path) {
			return true
		}
	}
	return false
}

// ServeHTTP routes a request. The path is taken as it was sent (EscapedPath) and matched against
// what each ecosystem asks for; nothing is cleaned up and nothing else is passed on.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.refuse(w, r, http.StatusMethodNotAllowed, "the mirror only serves GET and HEAD")
		return
	}
	p := r.URL.EscapedPath()
	switch {
	case p == Health:
		text(w, http.StatusOK, "ok")
	case strings.HasPrefix(p, GoPath+"/"):
		s.serveGo(w, r, strings.TrimPrefix(p, GoPath+"/"))
	case strings.HasPrefix(p, NPMPath+"/"):
		s.serveNPM(w, r, strings.TrimPrefix(p, NPMPath+"/"))
	case strings.HasPrefix(p, PyPIPath+"/"):
		s.servePyPI(w, r, strings.TrimPrefix(p, PyPIPath+"/"))
	default:
		s.refuse(w, r, http.StatusNotFound, "the mirror serves "+GoPath+"/, "+NPMPath+"/ and "+PyPIPath+"/")
	}
}

// text answers with a line of plain text, which the go command prints with its error.
func text(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg+"\n") //nolint:gosec // sent as text/plain, which no browser runs
}

// refuse answers a request the mirror doesn't serve, and logs it.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, status int, why string) {
	s.log.Printf("refused %s %q (%d): %s", r.Method, r.URL.EscapedPath(), status, why)
	text(w, status, "berth mirror: "+why)
}

// decode undoes the percent escapes named in allowed (lowercase hex, "%21" to "!") in an escaped
// path, and fails on any other. No separator or dot can be smuggled in that way: a caller lists
// only what its clients send.
func decode(p string, allowed map[string]byte) (string, bool) {
	if !strings.Contains(p, "%") {
		return p, true
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '%' {
			b.WriteByte(p[i])
			continue
		}
		if i+3 > len(p) {
			return "", false
		}
		c, ok := allowed[strings.ToLower(p[i:i+3])]
		if !ok {
			return "", false
		}
		b.WriteByte(c)
		i += 2
	}
	return b.String(), true
}

// cleanSegments splits a path into its segments, and fails on an empty one, "." or "..", or one
// with a backslash or a control character.
func cleanSegments(p string) ([]string, bool) {
	segs := strings.Split(p, "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return nil, false
		}
		for _, c := range s {
			if c == '\\' || c <= ' ' || c == 0x7f {
				return nil, false
			}
		}
	}
	return segs, true
}
