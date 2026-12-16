package mirror

import (
	"net/http"
	"regexp"
	"strings"
)

// rubygems.org, under GemsPath: the compact index (versions, names, info/<gem>), the old spec
// indexes, gemspecs and gems, and one gem's list of versions, which mise's gem tools read. bundler
// and gem are told the mirror stands in for rubygems.org, so Gemfile.lock keeps rubygems.org's
// address.

// gemName is a gem's name, or a file's: <name>-<version>[-<platform>].
var gemName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]{0,250}$`)

// gemSpecIndexes are the spec indexes gem reads where it doesn't use the compact index.
var gemSpecIndexes = map[string]bool{"specs.4.8.gz": true, "latest_specs.4.8.gz": true, "prerelease_specs.4.8.gz": true}

func (s *Server) serveGems(w http.ResponseWriter, r *http.Request, rest string) {
	// bundler and gem send names as they are: nothing is percent-encoded.
	segs, ok := cleanSegments(rest)
	if !ok || strings.Contains(rest, "%") {
		s.refuse(w, r, http.StatusBadRequest, "not a gem")
		return
	}
	d := document{url: s.up.Gems + "/" + rest, ttl: listTTL}
	switch {
	case len(segs) == 1 && (segs[0] == "versions" || segs[0] == "names"),
		len(segs) == 2 && segs[0] == "info" && gemName.MatchString(segs[1]),
		len(segs) == 1 && gemSpecIndexes[segs[0]]:
		// Sent whole, whatever the request asks: bundler asks for the end of a file it has
		// (Range), and the end of this copy may not fit the start of that one.
		s.serveRewritten(w, r, d, func(doc []byte, _ string) ([]byte, error) { return doc, nil })
	case len(segs) == 4 && segs[0] == "api" && segs[1] == "v1" && segs[2] == "versions" &&
		strings.HasSuffix(segs[3], ".json") && gemName.MatchString(segs[3]):
		s.serve(w, r, d)
	case len(segs) == 2 && segs[0] == "gems" && strings.HasSuffix(segs[1], ".gem") && gemName.MatchString(segs[1]),
		len(segs) == 3 && segs[0] == "quick" && segs[1] == "Marshal.4.8" && strings.HasSuffix(segs[2], ".gemspec.rz") && gemName.MatchString(segs[2]):
		d.ttl = 0
		s.stream(w, r, d, nil, nil)
	default:
		s.refuse(w, r, http.StatusNotFound, "the mirror serves the index and gems, not search, accounts or publishing")
	}
}
