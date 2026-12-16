package mirror

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"
)

// The npm registry, under NPMPath: package metadata and tarballs.
//
// npm gets the metadata as it is, so its tarball addresses stay the registry's: npm records those
// in package-lock.json and fetches them from the registry it is configured with
// (replace-registry-host), which is the mirror. A lockfile made through the mirror is the one made
// without it. Other clients (pnpm) fetch the address the metadata names, so for them it is
// rewritten to the mirror's: pnpm leaves such an address out of its lockfile.

// npmEscapes are what npm percent-encodes: the slash of a scoped name (and, by some clients, its @).
var npmEscapes = map[string]byte{"%2f": '/', "%40": '@'}

var (
	// npmName is a package name's part; old packages have capitals. It can't start with "." or "_".
	npmName = regexp.MustCompile(`^[A-Za-z0-9~-][A-Za-z0-9._~!*'()-]{0,213}$`)
	// npmVersion is a version or a dist-tag.
	npmVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	// npmFile is a tarball's file name.
	npmFile = regexp.MustCompile(`^[A-Za-z0-9~-][A-Za-z0-9._~+!*'()-]*\.tgz$`)
	// hostHeader is a Host header that can be put in an address.
	hostHeader = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
)

// The two forms of a package's metadata: what an install asks for, and everything.
const (
	npmInstall = "application/vnd.npm.install-v1+json"
	npmFull    = "application/json"
)

func (s *Server) serveNPM(w http.ResponseWriter, r *http.Request, rest string) {
	if rest == "-/ping" {
		w.Header().Set("Content-Type", npmFull)
		_, _ = w.Write([]byte("{}"))
		return
	}
	p, ok := decode(rest, npmEscapes)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a package")
		return
	}
	segs, ok := cleanSegments(p)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a package")
		return
	}
	if segs[0] == "-" {
		s.refuse(w, r, http.StatusNotFound, "not a package: the mirror serves metadata and tarballs, not search, audit or accounts")
		return
	}
	// The name: "name", or "@scope" and "name".
	scope := ""
	if s0, found := strings.CutPrefix(segs[0], "@"); found {
		if len(segs) < 2 || !npmName.MatchString(s0) {
			s.refuse(w, r, http.StatusNotFound, "not a package")
			return
		}
		scope, segs = "@"+s0, segs[1:]
	}
	name := segs[0]
	if !npmName.MatchString(name) {
		s.refuse(w, r, http.StatusNotFound, "not a package")
		return
	}
	full, meta := name, name
	if scope != "" {
		full, meta = scope+"/"+name, scope+"%2f"+name
	}
	switch {
	case len(segs) == 3 && segs[1] == "-" && npmFile.MatchString(segs[2]):
		s.stream(w, r, document{url: s.up.NPM + "/" + full + "/-/" + segs[2]}, nil, nil)
	case len(segs) == 1:
		accept := npmFull
		if strings.Contains(r.Header.Get("Accept"), npmInstall) {
			accept = npmInstall
		}
		s.serveMetadata(w, r, document{url: s.up.NPM + "/" + meta, accept: accept, ttl: listTTL})
	case len(segs) == 2 && npmVersion.MatchString(segs[1]):
		s.serveMetadata(w, r, document{url: s.up.NPM + "/" + full + "/" + segs[1], accept: npmFull, ttl: listTTL})
	default:
		s.refuse(w, r, http.StatusNotFound, "not a package: the mirror serves metadata and tarballs, not search, audit or publishing")
	}
}

// serveMetadata answers with a package's metadata, its tarball addresses the mirror's for a client
// that isn't npm.
func (s *Server) serveMetadata(w http.ResponseWriter, r *http.Request, d document) {
	if strings.HasPrefix(r.UserAgent(), "npm/") || !hostHeader.MatchString(r.Host) {
		s.serve(w, r, d)
		return
	}
	s.serveRewritten(w, r, d, func(doc []byte, _ string) ([]byte, error) {
		// The registry's JSON is compact, and a quote inside a string is escaped, so this matches
		// the tarball fields and nothing else.
		return bytes.ReplaceAll(doc, []byte(`"tarball":"`+s.up.NPM+"/"), []byte(`"tarball":"http://`+r.Host+NPMPath+"/")), nil
	})
}
