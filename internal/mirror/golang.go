package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/dirhash"
)

// The Go module proxy protocol (go.dev/ref/mod#goproxy-protocol), under GoPath, with the checksum
// database behind <GoPath>/sumdb/, which is how the go command reaches it through a proxy.

// goEscapes are what the go command percent-encodes in a module path or version.
var goEscapes = map[string]byte{"%21": '!', "%2b": '+'}

// tilePath is a checksum database tile.
var tilePath = regexp.MustCompile(`^tile/[0-9]{1,2}/(data|[0-9]{1,2})/(x[0-9]{3}/)*[0-9]{3}(\.p/[0-9]{1,3})?$`)

func (s *Server) serveGo(w http.ResponseWriter, r *http.Request, rest string) {
	p, ok := decode(rest, goEscapes)
	if !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a module path")
		return
	}
	if _, ok := cleanSegments(p); !ok {
		s.refuse(w, r, http.StatusBadRequest, "not a module path")
		return
	}
	if db, found := strings.CutPrefix(p, "sumdb/"); found {
		s.serveSumDB(w, r, db)
		return
	}
	var escPath, file string
	latest := false
	if before, found := strings.CutSuffix(p, "/@latest"); found {
		escPath, latest = before, true
	} else if before, after, found := strings.Cut(p, "/@v/"); found {
		escPath, file = before, after
	} else {
		s.refuse(w, r, http.StatusNotFound, "not a module proxy request")
		return
	}
	mod, err := module.UnescapePath(escPath)
	if err != nil {
		s.refuse(w, r, http.StatusNotFound, "not a module path")
		return
	}
	if !s.allowedModule(w, r, mod) {
		return
	}
	d := document{url: s.up.GoProxy + "/" + escPath + "/@v/" + file}
	switch {
	case latest:
		d.url, d.ttl = s.up.GoProxy+"/"+escPath+"/@latest", listTTL
	case file == "list":
		d.ttl = listTTL
	default:
		ext := filepath.Ext(file)
		ver, err := module.UnescapeVersion(strings.TrimSuffix(file, ext))
		if err != nil || strings.Contains(ver, "/") {
			s.refuse(w, r, http.StatusNotFound, "not a module version")
			return
		}
		canonical := module.CanonicalVersion(ver) == ver
		switch {
		case ext == ".info":
			// A branch or a commit asks what version it is now.
			if !canonical {
				d.ttl = listTTL
			}
		case (ext == ".mod" || ext == ".zip") && canonical:
			zip := ext == ".zip"
			d.verify = func(_ context.Context, name string) error { return s.verifyModule(mod, ver, name, zip) }
		default:
			s.refuse(w, r, http.StatusNotFound, "not a module version")
			return
		}
	}
	s.serve(w, r, d)
}

// allowedModule refuses a module whose host isn't listed. 403 ends the go command's search: it is
// not the 404 that would send it elsewhere.
func (s *Server) allowedModule(w http.ResponseWriter, r *http.Request, mod string) bool {
	h, _, _ := strings.Cut(mod, "/")
	if s.goHosts[h] {
		return true
	}
	s.refuse(w, r, http.StatusForbidden, fmt.Sprintf("%s is not on the Go module host list, so %s isn't fetched. "+
		"Its owner can add it: mirror_go_hosts in berth's config.yaml (docs/guides/mirror.md)", h, mod))
	return false
}

func (s *Server) serveSumDB(w http.ResponseWriter, r *http.Request, p string) {
	p, found := strings.CutPrefix(p, sumDBName+"/")
	if !found {
		// 404 to "supported" would send the go command to the database directly, which the org's
		// firewall refuses: the answer is that this one isn't proxied.
		s.refuse(w, r, http.StatusGone, "only "+sumDBName+" is proxied")
		return
	}
	d := document{url: s.up.SumDB + "/" + p}
	switch {
	case p == "supported":
		w.WriteHeader(http.StatusOK)
		return
	case p == "latest":
		d.ttl = time.Minute
	case tilePath.MatchString(p):
	case strings.HasPrefix(p, "lookup/"):
		escPath, escVer, found := strings.Cut(strings.TrimPrefix(p, "lookup/"), "@")
		mod, err := module.UnescapePath(escPath)
		ver, verr := module.UnescapeVersion(escVer)
		if !found || err != nil || verr != nil || strings.Contains(ver, "/") || module.CanonicalVersion(ver) != ver {
			s.refuse(w, r, http.StatusNotFound, "not a module version")
			return
		}
		// The database fetches a module it hasn't seen from its host, as the proxy does.
		if !s.allowedModule(w, r, mod) {
			return
		}
	default:
		s.refuse(w, r, http.StatusNotFound, "not a checksum database request")
		return
	}
	s.serve(w, r, d)
}

// verifyModule checks a downloaded .zip or .mod against the checksum database, as the go command
// does: the database's answer is verified against its signed tree, and the file must have the hash
// recorded there.
func (s *Server) verifyModule(mod, ver, file string, zip bool) error {
	var got, want string
	var err error
	if zip {
		got, err = dirhash.HashZip(file, dirhash.Hash1)
		want = ver
	} else {
		got, err = dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) { return os.Open(file) }) //nolint:gosec // the mirror's own temporary file
		want = ver + "/go.mod"
	}
	if err != nil {
		return fmt.Errorf("hashing %s@%s: %w", mod, ver, err)
	}
	lines, err := s.sum.Lookup(mod, want)
	if err != nil {
		return fmt.Errorf("%s@%s can't be checked against %s, so it isn't served: %w", mod, ver, sumDBName, err)
	}
	for _, l := range lines {
		if l == mod+" "+want+" "+got {
			return nil
		}
	}
	return fmt.Errorf("SECURITY: %s@%s from the module proxy doesn't match %s: not served", mod, ver, sumDBName)
}

// sumOps is the checksum database client's storage and network (sumdb.ClientOps), the same client
// the go command uses.
type sumOps struct {
	s   *Server
	key string
	mu  sync.Mutex
}

// remoteTimeout bounds one request of the checksum database client, which takes no context.
const remoteTimeout = time.Minute

func (o *sumOps) ReadRemote(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteTimeout)
	defer cancel()
	d := document{url: o.s.up.SumDB + path}
	if path == "/latest" {
		d.ttl = time.Minute
	}
	f, _, err := o.s.fetch(ctx, d)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 8<<20))
}

// path is where the client's file lives; its names come from the client, under the database's name.
func (o *sumOps) path(kind, file string) (string, error) {
	if !filepath.IsLocal(file) {
		return "", fmt.Errorf("checksum database file %q: not a local name", file)
	}
	return filepath.Join(o.s.cache.dir, "sumdb", kind, file), nil
}

func (o *sumOps) read(kind, file string) ([]byte, error) {
	p, err := o.path(kind, file)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p) //nolint:gosec // under the cache
}

func (o *sumOps) write(kind, file string, data []byte) error {
	p, err := o.path(kind, file)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := o.s.cache.temp()
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

func (o *sumOps) ReadConfig(file string) ([]byte, error) {
	if file == "key" {
		return []byte(o.key), nil
	}
	b, err := o.read("config", file)
	if errors.Is(err, fs.ErrNotExist) {
		return []byte{}, nil // no tree seen yet
	}
	return b, err
}

func (o *sumOps) WriteConfig(file string, old, data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	cur, err := o.ReadConfig(file)
	if err != nil {
		return err
	}
	if !bytes.Equal(cur, old) {
		return sumdb.ErrWriteConflict
	}
	return o.write("config", file, data)
}

func (o *sumOps) ReadCache(file string) ([]byte, error) { return o.read("cache", file) }
func (o *sumOps) WriteCache(file string, data []byte)   { _ = o.write("cache", file, data) }
func (o *sumOps) Log(msg string)                        { o.s.log.Print(msg) }
func (o *sumOps) SecurityError(msg string)              { o.s.log.Printf("SECURITY: %s", msg) }
