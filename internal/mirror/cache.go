package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The cache is one file per upstream URL (and Accept variant), named after the hash of both, so no
// part of a request is ever a file name. A sidecar says what it is. Both are written to a temporary
// file and renamed, so a half-written or unverified download is never served.

type cache struct {
	dir string
	max int64
}

// meta is an entry's sidecar.
type meta struct {
	URL         string    `json:"url"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	Stored      time.Time `json:"stored"`
}

func openCache(dir string, limit int64) (*cache, error) {
	if dir == "" {
		return nil, fmt.Errorf("the mirror needs a cache directory")
	}
	for _, d := range []string{"objects", "tmp", "sumdb"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, fmt.Errorf("the cache: %w", err)
		}
	}
	return &cache{dir: dir, max: limit}, nil
}

func (c *cache) file(url, accept string) string {
	sum := sha256.Sum256([]byte(accept + "\x00" + url))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(c.dir, "objects", h[:2], h)
}

// open returns the cached copy of url, if there is one no older than ttl (0: any age). The caller
// closes it.
func (c *cache) open(url, accept string, ttl time.Duration) (*os.File, meta, bool) {
	name := c.file(url, accept)
	var m meta
	b, err := os.ReadFile(name + ".json") //nolint:gosec // name is the hex hash of a URL, under the cache
	if err != nil || json.Unmarshal(b, &m) != nil || m.URL != url {
		return nil, meta{}, false
	}
	if ttl > 0 && time.Since(m.Stored) > ttl {
		return nil, meta{}, false
	}
	f, err := os.Open(name) //nolint:gosec // named by a hash under the cache
	if err != nil {
		return nil, meta{}, false
	}
	if st, err := f.Stat(); err != nil || st.Size() != m.Size {
		_ = f.Close()
		return nil, meta{}, false
	}
	now := time.Now()
	_ = os.Chtimes(name, now, now) // what eviction goes by
	return f, m, true
}

// temp is a new file to download into.
func (c *cache) temp() (*os.File, error) {
	return os.CreateTemp(filepath.Join(c.dir, "tmp"), "dl-*")
}

// commit makes the downloaded file the entry for url. The file is closed and moved.
func (c *cache) commit(f *os.File, url, accept, contentType string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	name := c.file(url, accept)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(meta{URL: url, ContentType: contentType, Size: st.Size(), Stored: time.Now()})
	if err != nil {
		return err
	}
	side, err := c.temp()
	if err != nil {
		return err
	}
	_, err = side.Write(b)
	if cerr := side.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), name)
	}
	if err == nil {
		err = os.Rename(side.Name(), name+".json")
	}
	if err != nil {
		_ = os.Remove(side.Name())
	}
	return err
}

// sweep removes downloads that were left behind, and, when the cache is over its limit, the least
// recently used entries until it is at nine tenths of it.
func (c *cache) sweep() {
	tmp := filepath.Join(c.dir, "tmp")
	if es, err := os.ReadDir(tmp); err == nil {
		for _, e := range es {
			if i, err := e.Info(); err == nil && time.Since(i.ModTime()) > 6*time.Hour {
				_ = os.Remove(filepath.Join(tmp, e.Name()))
			}
		}
	}
	if c.max <= 0 {
		return
	}
	type entry struct {
		name string
		size int64
		used time.Time
	}
	var all []entry
	var total int64
	_ = filepath.WalkDir(filepath.Join(c.dir, "objects"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".json") {
			return nil
		}
		if i, err := d.Info(); err == nil {
			all = append(all, entry{p, i.Size(), i.ModTime()})
			total += i.Size()
		}
		return nil
	})
	if total <= c.max {
		return
	}
	slices.SortFunc(all, func(a, b entry) int { return a.used.Compare(b.used) })
	for _, e := range all {
		if total <= c.max/10*9 {
			return
		}
		_ = os.Remove(e.name + ".json")
		if os.Remove(e.name) == nil {
			total -= e.size
		}
	}
}

// Sweep is one round of the cache's upkeep.
func (s *Server) Sweep() { s.cache.sweep() }
