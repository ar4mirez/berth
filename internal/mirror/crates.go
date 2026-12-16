package mirror

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// crates.io, under CratesPath: the sparse index (index/) and the crate files (dl/). cargo replaces
// the crates-io source with this index, so Cargo.lock keeps crates.io's own source line. cargo checks
// each crate against the checksum the index gives.

var (
	// crateName is a crate's name, as crates.io allows them.
	crateName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// crateVersion is a version, with its pre-release and build parts.
	crateVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z][0-9A-Za-z.+-]{0,100})?$`)
)

// cratesEscapes are what a client may percent-encode in a version's build part.
var cratesEscapes = map[string]byte{"%2b": '+'}

// indexPath is where a crate's entry is in the index: by the length and first letters of its name.
func indexPath(name string) string {
	switch len(name) {
	case 1:
		return "1/" + name
	case 2:
		return "2/" + name
	case 3:
		return "3/" + name[:1] + "/" + name
	}
	return name[:2] + "/" + name[2:4] + "/" + name
}

func (s *Server) serveCrates(w http.ResponseWriter, r *http.Request, rest string) {
	p, ok := decode(rest, cratesEscapes)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a crate")
		return
	}
	segs, ok := cleanSegments(p)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a crate")
		return
	}
	switch {
	case p == "index/config.json":
		// The index's own config, not crates.io's: its downloads come through the mirror too.
		s.serveCratesConfig(w, r)
	case segs[0] == "index" && len(segs) >= 3:
		name := segs[len(segs)-1]
		if !crateName.MatchString(name) || name != strings.ToLower(name) || strings.Join(segs[1:], "/") != indexPath(name) {
			s.refuse(w, r, http.StatusNotFound, "not an index entry")
			return
		}
		s.serve(w, r, document{url: s.up.CratesIndex + "/" + indexPath(name), ttl: listTTL})
	case segs[0] == "dl" && len(segs) == 4 && segs[3] == "download":
		name, version := segs[1], segs[2]
		if !crateName.MatchString(name) || !crateVersion.MatchString(version) {
			s.refuse(w, r, http.StatusNotFound, "not a crate version")
			return
		}
		s.stream(w, r, document{url: s.up.Crates + "/crates/" + name + "/" + name + "-" + version + ".crate"}, nil, nil)
	default:
		s.refuse(w, r, http.StatusNotFound, "the mirror serves the index and crate files, not search or publishing")
	}
}

func (s *Server) serveCratesConfig(w http.ResponseWriter, r *http.Request) {
	if !hostHeader.MatchString(r.Host) {
		s.refuse(w, r, http.StatusBadRequest, "no usable Host header")
		return
	}
	b, err := json.Marshal(map[string]string{"dl": "http://" + r.Host + CratesPath + "/dl"})
	if err != nil {
		s.refuse(w, r, http.StatusInternalServerError, "no index config")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}
