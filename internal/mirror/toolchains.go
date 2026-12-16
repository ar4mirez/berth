package mirror

import (
	"net/http"
	"regexp"
	"strings"
	"time"
)

// The toolchain downloads mise (and what it runs: rustup, corepack, node-gyp) needs for the tools
// berth's presets install: Node.js, Go, Rust, and the release files of the few GitHub projects mise
// takes Python, Ruby, uv and Bun from, with mise's own version and release lists
// (mise-versions.jdx.dev). The mirror reads files by name from these places and nothing else; mise,
// rustup and corepack check what they download as they do without it.

// releaseTTL is how long a GitHub release file is served before GitHub is asked again: an asset
// can be replaced under its name.
const releaseTTL = 24 * time.Hour

// releaseRepos are the GitHub projects whose release files the mirror serves: the ones mise takes
// the presets' tools from. Anything else mise downloads from GitHub goes to GitHub, which is on
// every org's allowlist.
var releaseRepos = []string{"astral-sh/python-build-standalone", "astral-sh/uv", "jdx/ruby", "oven-sh/bun"}

var (
	// fileSegment is one part of a download's path.
	fileSegment = regexp.MustCompile(`^[A-Za-z0-9_@~][A-Za-z0-9._+@~-]{0,200}$`)
	// nodeVersionDir is a release's folder under dist/, whose files don't change.
	nodeVersionDir = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	// goDownload is a Go distribution file, or its checksum.
	goDownload = regexp.MustCompile(`^go[0-9]+(\.[0-9]+)*((rc|beta)[0-9]+)?\.[a-z0-9]+(-[a-z0-9]+)?\.(tar\.gz|zip)(\.sha256)?$`)
	// rubySource is a Ruby source release.
	rubySource = regexp.MustCompile(`^ruby-[0-9][A-Za-z0-9.-]*\.(tar\.(gz|bz2|xz)|zip)$`)
	// rustDated is a dated folder under dist/, whose files don't change.
	rustDated = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	// digestSegment is an artifact's digest in an attestation request.
	digestSegment = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	// pageNumber is the one query the mirror passes on.
	pageNumber = regexp.MustCompile(`^page=[1-9][0-9]{0,3}$`)
)

// fileEscapes are what clients percent-encode in a file name. The path goes upstream as it was sent.
var fileEscapes = map[string]byte{"%2b": '+'}

// downloadSegments splits a download's path into its parts, and refuses one with a part a file
// wouldn't have.
func (s *Server) downloadSegments(w http.ResponseWriter, r *http.Request, rest string) ([]string, bool) {
	p, ok := decode(rest, fileEscapes)
	if ok {
		var segs []string
		if segs, ok = cleanSegments(p); ok {
			for _, seg := range segs {
				if !fileSegment.MatchString(seg) && !digestSegment.MatchString(seg) {
					ok = false
				}
			}
			if ok {
				return segs, true
			}
		}
	}
	s.refuse(w, r, http.StatusBadRequest, "not a file")
	return nil, false
}

// serveNodeDist serves nodejs.org/dist/: Node.js releases, their checksums and headers.
func (s *Server) serveNodeDist(w http.ResponseWriter, r *http.Request, rest string) {
	s.serveNodeReleases(w, r, s.up.NodeDist, rest)
}

// serveNodeMusl serves unofficial-builds.nodejs.org's releases, laid out as nodejs.org's.
func (s *Server) serveNodeMusl(w http.ResponseWriter, r *http.Request, rest string) {
	s.serveNodeReleases(w, r, s.up.NodeMusl, rest)
}

func (s *Server) serveNodeReleases(w http.ResponseWriter, r *http.Request, upstream, rest string) {
	segs, ok := s.downloadSegments(w, r, rest)
	if !ok {
		return
	}
	d := document{url: upstream + "/" + rest, ttl: listTTL}
	switch {
	case len(segs) == 1 && (segs[0] == "index.json" || segs[0] == "index.tab"):
	case len(segs) >= 2 && nodeVersionDir.MatchString(segs[0]):
		d.ttl = 0
	case len(segs) == 2 && strings.HasPrefix(segs[0], "latest"):
	default:
		s.refuse(w, r, http.StatusNotFound, "not a Node.js release file")
		return
	}
	s.stream(w, r, d, nil, nil)
}

// serveRubyDist serves cache.ruby-lang.org/pub/ruby/: the source releases and their index.
func (s *Server) serveRubyDist(w http.ResponseWriter, r *http.Request, rest string) {
	segs, ok := s.downloadSegments(w, r, rest)
	if !ok {
		return
	}
	d := document{url: s.up.RubyDist + "/" + rest}
	switch {
	case len(segs) == 1 && strings.HasPrefix(segs[0], "index"):
		d.ttl = listTTL
	case len(segs) <= 2 && rubySource.MatchString(segs[len(segs)-1]):
	default:
		s.refuse(w, r, http.StatusNotFound, "not a Ruby release file")
		return
	}
	s.stream(w, r, d, nil, nil)
}

// serveGoDist serves dl.google.com/go/: Go distributions and their checksums.
func (s *Server) serveGoDist(w http.ResponseWriter, r *http.Request, rest string) {
	segs, ok := s.downloadSegments(w, r, rest)
	if !ok {
		return
	}
	if len(segs) != 1 || !goDownload.MatchString(segs[0]) {
		s.refuse(w, r, http.StatusNotFound, "not a Go distribution file")
		return
	}
	s.stream(w, r, document{url: s.up.GoDist + "/" + rest}, nil, nil)
}

// serveRust serves static.rust-lang.org's dist/ (toolchains, what RUSTUP_DIST_SERVER names) and
// rustup/ (rustup itself, RUSTUP_UPDATE_ROOT). Files under a dated folder don't change; the channel
// manifests and rustup's current release do.
func (s *Server) serveRust(w http.ResponseWriter, r *http.Request, rest string) {
	segs, ok := s.downloadSegments(w, r, rest)
	if !ok {
		return
	}
	if len(segs) < 2 || (segs[0] != "dist" && segs[0] != "rustup") {
		s.refuse(w, r, http.StatusNotFound, "not a Rust distribution file")
		return
	}
	d := document{url: s.up.Rust + "/" + rest, ttl: listTTL}
	if (segs[0] == "dist" && len(segs) > 2 && rustDated.MatchString(segs[1])) || (segs[0] == "rustup" && segs[1] == "archive") {
		d.ttl = 0
	}
	s.stream(w, r, d, nil, nil)
}

// serveRelease serves <owner>/<repo>/releases/download/<tag>/<file> from GitHub, for releaseRepos.
func (s *Server) serveRelease(w http.ResponseWriter, r *http.Request, rest string) {
	segs, ok := s.downloadSegments(w, r, rest)
	if !ok {
		return
	}
	if len(segs) != 6 || segs[2] != "releases" || segs[3] != "download" || !releaseRepo(segs[0]+"/"+segs[1]) {
		s.refuse(w, r, http.StatusNotFound, "the mirror serves the release files of "+strings.Join(releaseRepos, ", "))
		return
	}
	s.stream(w, r, document{url: s.up.GitHub + "/" + rest, ttl: releaseTTL}, nil, nil)
}

func releaseRepo(name string) bool {
	for _, repo := range releaseRepos {
		if name == repo {
			return true
		}
	}
	return false
}

// serveMiseVersions serves mise-versions.jdx.dev's lists: tool versions (data/) and what it keeps
// of public GitHub releases and attestations (api/github/repos/). mise checks an attestation itself.
func (s *Server) serveMiseVersions(w http.ResponseWriter, r *http.Request, rest string) {
	segs, ok := s.downloadSegments(w, r, rest)
	if !ok {
		return
	}
	data := len(segs) >= 2 && segs[0] == "data"
	api := len(segs) >= 6 && segs[0] == "api" && segs[1] == "github" && segs[2] == "repos"
	if !data && !api {
		s.refuse(w, r, http.StatusNotFound, "not a version list")
		return
	}
	d := document{url: s.up.MiseVersions + "/" + rest, ttl: listTTL}
	// A release list comes in pages.
	if api && len(segs) == 6 && segs[5] == "releases" && pageNumber.MatchString(r.URL.RawQuery) {
		d.url += "?" + r.URL.RawQuery
	}
	s.serve(w, r, d)
}

// serveSigstore serves Sigstore's TUF repository, which mise reads to check an attestation. It is
// signed metadata that mise verifies against a root built into it: the mirror can't change it.
func (s *Server) serveSigstore(w http.ResponseWriter, r *http.Request, rest string) {
	if _, ok := s.downloadSegments(w, r, rest); !ok {
		return
	}
	s.serve(w, r, document{url: s.up.Sigstore + "/" + rest, ttl: listTTL})
}
