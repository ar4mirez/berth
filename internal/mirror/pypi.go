package mirror

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/crypto/blake2b"
)

// PyPI, under PyPIPath: the simple index (simple/<project>/), the files (files/packages/...) and
// a project's JSON (pypi/<project>/json), where mise's pipx tools read the versions. The index's file addresses are rewritten to the mirror's, relative to the
// page, which is what pip follows and what uv's proxy-index needs: the same path under the mirror
// as under files.pythonhosted.org, so uv.lock keeps PyPI's addresses.

// pypiEscapes are what pip and uv percent-encode in a file name.
var pypiEscapes = map[string]byte{"%21": '!', "%2b": '+'}

var (
	pypiProject = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,200}[A-Za-z0-9])?$`)
	pypiRuns    = regexp.MustCompile(`[-_.]+`)
	// pypiFile is a file's path: its blake2b-256 split in three, then its name.
	pypiFile = regexp.MustCompile(`^packages/([0-9a-f]{2})/([0-9a-f]{2})/([0-9a-f]{60})/[A-Za-z0-9][A-Za-z0-9._+!-]*$`)
)

// The simple index's two forms (PEP 691).
const (
	pypiJSON = "application/vnd.pypi.simple.v1+json"
	pypiHTML = "application/vnd.pypi.simple.v1+html"
)

// relativeFiles leads from simple/<project>/ to files/packages/.
const relativeFiles = "../../files/packages/"

func (s *Server) servePyPI(w http.ResponseWriter, r *http.Request, rest string) {
	p, ok := decode(rest, pypiEscapes)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a project or a file")
		return
	}
	if f, found := strings.CutPrefix(p, "files/"); found {
		s.servePyPIFile(w, r, f, strings.TrimPrefix(rest, "files/"))
		return
	}
	if project, found := strings.CutPrefix(p, "pypi/"); found {
		s.servePyPIProject(w, r, project)
		return
	}
	name, found := strings.CutPrefix(p, "simple/")
	slash := strings.HasSuffix(name, "/")
	name = strings.TrimSuffix(name, "/")
	if !found || !pypiProject.MatchString(name) {
		s.refuse(w, r, http.StatusNotFound, "the mirror serves simple/<project>/ and the files it names")
		return
	}
	if !slash { // the page's relative addresses need it
		w.Header().Set("Location", name+"/")
		w.WriteHeader(http.StatusMovedPermanently)
		return
	}
	name = strings.ToLower(pypiRuns.ReplaceAllString(name, "-")) // PEP 503's normalized name
	accept := pypiHTML
	if strings.Contains(r.Header.Get("Accept"), pypiJSON) {
		accept = pypiJSON
	}
	d := document{url: s.up.PyPI + "/simple/" + name + "/", accept: accept, ttl: listTTL}
	w.Header().Set("Vary", "Accept")
	s.serveRewritten(w, r, d, s.rewriteIndex)
}

// servePyPIProject serves pypi/<project>/json as PyPI sends it: the file addresses in it are
// left, since it is read for the versions and installs go through the simple index.
func (s *Server) servePyPIProject(w http.ResponseWriter, r *http.Request, rest string) {
	name, found := strings.CutSuffix(rest, "/json")
	if !found || !pypiProject.MatchString(name) {
		s.refuse(w, r, http.StatusNotFound, "not a project's JSON")
		return
	}
	s.serve(w, r, document{url: s.up.PyPI + "/pypi/" + name + "/json", accept: "application/json", ttl: listTTL})
}

// rewriteIndex points a simple index page's files at the mirror.
func (s *Server) rewriteIndex(page []byte, contentType string) ([]byte, error) {
	from := s.up.Files + "/packages/"
	if !strings.Contains(contentType, "json") {
		return bytes.ReplaceAll(page, []byte(`href="`+from), []byte(`href="`+relativeFiles)), nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(page, &doc); err != nil {
		return nil, err
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(doc["files"], &files); err != nil {
		return nil, err
	}
	for _, f := range files {
		var u string
		if err := json.Unmarshal(f["url"], &u); err != nil {
			return nil, err
		}
		if tail, found := strings.CutPrefix(u, from); found {
			b, err := json.Marshal(relativeFiles + tail)
			if err != nil {
				return nil, err
			}
			f["url"] = b
		}
	}
	b, err := json.Marshal(files)
	if err != nil {
		return nil, err
	}
	doc["files"] = b
	return json.Marshal(doc)
}

// servePyPIFile serves files/<p>. raw is p as it was sent, which goes upstream unchanged.
func (s *Server) servePyPIFile(w http.ResponseWriter, r *http.Request, p, raw string) {
	// A file's metadata (PEP 658) is beside it; its path's hash is the file's, not its own.
	file, isMeta := strings.CutSuffix(p, ".metadata")
	m := pypiFile.FindStringSubmatch(file)
	if m == nil {
		s.refuse(w, r, http.StatusNotFound, "not a PyPI file")
		return
	}
	d := document{url: s.up.Files + "/" + raw}
	if isMeta {
		s.stream(w, r, d, nil, nil)
		return
	}
	want, err := hex.DecodeString(m[1] + m[2] + m[3])
	if err != nil {
		s.refuse(w, r, http.StatusNotFound, "not a PyPI file")
		return
	}
	sum, err := blake2b.New256(nil)
	if err != nil {
		s.fail(w, r, d, err)
		return
	}
	s.stream(w, r, d, sum, want)
}
