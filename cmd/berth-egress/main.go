// Command berth-egress is what stands between org containers and the outside: today the package
// mirror (docs/guides/mirror.md). It runs in its own image, one container per engine host, which
// berth starts and attaches to the orgs that are in mirror mode.
//
//	berth-egress mirror [--listen :8080] [--cache /cache] [--max-size 20g] [--go-host HOST]...
//	berth-egress healthcheck [--url http://127.0.0.1:8080/healthz]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/berth/internal/mirror"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "berth-egress:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := ""
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "mirror":
		return serve(args)
	case "healthcheck":
		return healthcheck(args)
	}
	return errors.New("usage: berth-egress mirror|healthcheck")
}

// hosts is a repeatable flag.
type hosts []string

func (h *hosts) String() string     { return strings.Join(*h, ",") }
func (h *hosts) Set(v string) error { *h = append(*h, v); return nil }

func serve(args []string) error {
	fs := flag.NewFlagSet("mirror", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "address to serve on")
	cache := fs.String("cache", "/cache", "cache directory")
	size := fs.String("max-size", "20g", "cache size limit (bytes, or with k, m or g); 0 for none")
	var goHosts hosts
	fs.Var(&goHosts, "go-host", "a Go module host fetched besides the built-in list (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	limit, err := bytesOf(*size)
	if err != nil {
		return fmt.Errorf("--max-size %s: %w", *size, err)
	}
	logger := log.New(os.Stdout, "", log.LstdFlags|log.LUTC)
	m, err := mirror.New(mirror.Config{Cache: *cache, MaxBytes: limit, GoHosts: goHosts, Log: logger})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		for {
			m.Sweep()
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Minute):
			}
		}
	}()
	srv := &http.Server{Addr: *listen, Handler: m, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, ErrorLog: logger}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	logger.Printf("berth mirror: serving on %s", *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// bytesOf reads a size: a number of bytes, or of k, m or g.
func bytesOf(s string) (int64, error) {
	mult := int64(1)
	for suffix, n := range map[string]int64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30} {
		if v, found := strings.CutSuffix(strings.ToLower(s), suffix); found {
			s, mult = v, n
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("not a size")
	}
	return n * mult, nil
}

func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	url := fs.String("url", "http://127.0.0.1:8080"+mirror.Health, "what to ask")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *url, http.NoBody)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", *url, res.Status)
	}
	return nil
}
