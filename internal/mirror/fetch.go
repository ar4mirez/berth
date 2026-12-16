package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

// userAgent is what the mirror says to the registries; nothing of the client's is passed on.
const userAgent = "berth-mirror"

// document is what to fetch: an upstream URL and how to keep it.
type document struct {
	url string
	// accept is the Accept header sent upstream, "" for none. It is part of the cache's key.
	accept string
	// ttl is how long a cached copy serves; 0 for one that never changes.
	ttl time.Duration
	// verify, if set, checks a downloaded file before it is kept or served.
	verify func(ctx context.Context, file string) error
}

// upstreamStatus is an upstream's answer other than 200, passed on to the client: the go command
// tells 404 and 410 apart from a failure.
type upstreamStatus struct {
	code int
	body []byte
}

func (e *upstreamStatus) Error() string { return fmt.Sprintf("upstream answered %d", e.code) }

func (s *Server) request(ctx context.Context, method, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return s.client.Do(req) // #nosec G704 -- url is one of the fixed Upstreams plus a checked path; redirects are held to them (New)
}

// statusError reads a response that isn't 200.
func statusError(res *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	return &upstreamStatus{res.StatusCode, b}
}

// fetch returns d from the cache, else downloads it into the cache first, verified.
func (s *Server) fetch(ctx context.Context, d document) (*os.File, meta, error) {
	if f, m, ok := s.cache.open(d.url, d.accept, d.ttl); ok {
		return f, m, nil
	}
	res, err := s.request(ctx, http.MethodGet, d.url, d.accept)
	if err != nil {
		return nil, meta{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, meta{}, statusError(res)
	}
	tmp, err := s.cache.temp()
	if err != nil {
		return nil, meta{}, err
	}
	kept := false
	defer func() {
		if !kept {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	// A body cut short is an error here (by its length or its chunking), so it is never kept.
	if _, err := io.Copy(tmp, res.Body); err != nil {
		return nil, meta{}, err
	}
	if d.verify != nil {
		if err := d.verify(ctx, tmp.Name()); err != nil {
			return nil, meta{}, err
		}
	}
	if err := s.cache.commit(tmp, d.url, d.accept, res.Header.Get("Content-Type")); err != nil {
		return nil, meta{}, err
	}
	kept = true
	f, m, ok := s.cache.open(d.url, d.accept, 0)
	if !ok {
		return nil, meta{}, errors.New("the cache lost what was just stored")
	}
	return f, m, nil
}

// fail answers for an upstream that didn't give the document.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, d document, err error) {
	var st *upstreamStatus
	if errors.As(err, &st) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(st.code)
		_, _ = w.Write(st.body)
		return
	}
	s.log.Printf("%s %q: %s: %v", r.Method, r.URL.EscapedPath(), d.url, err)
	text(w, http.StatusBadGateway, "berth mirror: couldn't get it from "+d.url+": "+err.Error())
}

// serve answers with d, from the cache or the upstream.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, d document) {
	f, m, err := s.fetch(r.Context(), d)
	if err != nil {
		s.fail(w, r, d, err)
		return
	}
	defer func() { _ = f.Close() }()
	serveFile(w, r, f, m)
}

// serveRewritten answers with d as rewrite makes it. What is cached is what the upstream sent.
func (s *Server) serveRewritten(w http.ResponseWriter, r *http.Request, d document, rewrite func(page []byte, contentType string) ([]byte, error)) {
	f, m, err := s.fetch(r.Context(), d)
	if err != nil {
		s.fail(w, r, d, err)
		return
	}
	defer func() { _ = f.Close() }()
	page, err := io.ReadAll(f)
	if err == nil {
		page, err = rewrite(page, m.ContentType)
	}
	if err != nil {
		s.fail(w, r, d, err)
		return
	}
	if m.ContentType != "" {
		w.Header().Set("Content-Type", m.ContentType)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(page)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(page)
	}
}

func serveFile(w http.ResponseWriter, r *http.Request, f *os.File, m meta) {
	if m.ContentType != "" {
		w.Header().Set("Content-Type", m.ContentType)
	}
	http.ServeContent(w, r, "", time.Time{}, f)
}

// holdBack is how much of a streamed file waits for the file to be checked: a client that gets
// less than the length it was told has a failed download, not a wrong file.
const holdBack = 32 << 10

// stream answers with d, sending it on while it downloads, so a client doesn't time out waiting for
// a large file. sum, if set, is fed the body and checked before the last of it is sent: when it, or
// the download, fails, the connection is cut and nothing is kept.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, d document, sum hash.Hash, want []byte) {
	if f, m, ok := s.cache.open(d.url, d.accept, d.ttl); ok {
		defer func() { _ = f.Close() }()
		serveFile(w, r, f, m)
		return
	}
	res, err := s.request(r.Context(), r.Method, d.url, d.accept)
	if err != nil {
		s.fail(w, r, d, err)
		return
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		s.fail(w, r, d, statusError(res))
		return
	}
	header := func() {
		if t := res.Header.Get("Content-Type"); t != "" {
			w.Header().Set("Content-Type", t)
		}
		if res.ContentLength >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
		}
		w.WriteHeader(http.StatusOK)
	}
	if r.Method == http.MethodHead {
		header()
		return
	}
	tmp, err := s.cache.temp()
	if err != nil {
		s.fail(w, r, d, err)
		return
	}
	kept := false
	defer func() {
		if !kept {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	cut := func(why error) {
		s.log.Printf("%s %q: %s: %v", r.Method, r.URL.EscapedPath(), d.url, why)
		panic(http.ErrAbortHandler) // the server drops the connection, and logs nothing of its own
	}
	header()
	var held bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			if _, err := tmp.Write(buf[:n]); err != nil {
				cut(err)
			}
			if sum != nil {
				_, _ = sum.Write(buf[:n])
			}
			held.Write(buf[:n])
			if extra := held.Len() - holdBack; extra > 0 {
				if _, err := w.Write(held.Next(extra)); err != nil {
					cut(err)
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			cut(rerr)
		}
	}
	if sum != nil && !bytes.Equal(sum.Sum(nil), want) {
		cut(errors.New("the file doesn't match the hash in its address: not served"))
	}
	if _, err := w.Write(held.Bytes()); err != nil {
		return
	}
	if err := s.cache.commit(tmp, d.url, d.accept, res.Header.Get("Content-Type")); err != nil {
		s.log.Printf("keeping %s: %v", d.url, err)
		return
	}
	kept = true
}
