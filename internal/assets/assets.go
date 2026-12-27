// Package assets writes berth's embedded image/ and compose.yml to <state>/berth/, stamped with a
// content hash, and names the image after that hash (berth/claude-env:<hash>). ccenv's own copies in
// a legacy checkout (<state>/compose.yml, <state>/image/) are never touched, and berth never tags
// claude-env:latest (plan, decisions 5 and 8).
package assets

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/ar4mirez/berth"
	"github.com/ar4mirez/berth/internal/host"
)

// Dir is berth's assets directory under the state root.
const Dir = "berth"

// PublishedImage is the released image for this build's image/, as <registry>/<name>@sha256:<digest>
// (#41). The release workflow sets it with -ldflags; it's empty in development builds.
var PublishedImage = ""

// PublishedEgressImage is the released berth-egress image (the package mirror), as PublishedImage.
var PublishedEgressImage = ""

// ImageRepo is the repository berth tags its images in.
const ImageRepo = "berth/claude-env"

// EgressRepo is the repository berth tags berth-egress in, and egressDir its build context under
// Dir: the files the image is built from, as they lie in the repo.
const (
	EgressRepo = "berth/egress"
	egressDir  = "egress/"
)

const stampFile = ".berth-assets"

// executable are the image/ files git records as 0755 (embed.FS keeps no modes).
// TestModesMatchGit keeps this in step with the repo.
var executable = map[string]bool{
	"image/archive.sh": true, "image/bashrc.sh": true, "image/berth-asks": true, "image/berth-egress-proxy": true, "image/berth-proc": true, "image/berth-tools": true, "image/entrypoint.sh": true, "image/init-firewall.sh": true,
}

// Set is a materialized (or overridden) set of assets.
type Set struct {
	Compose  string // compose.yml path
	Mediated string // compose.mediated.yml path: compose.yml for an org with mediated credentials
	ImageDir string // the image build context
	Tag      string // berth/claude-env:<12 hex>
	// EgressDir is berth-egress's build context, EgressTag its image (berth/egress:<12 hex>).
	EgressDir string
	EgressTag string
}

type file struct {
	path string // "compose.yml", "image/Dockerfile", ...
	mode fs.FileMode
	data []byte
}

func files() ([]file, error) {
	var out []file
	err := fs.WalkDir(berth.Assets, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := berth.Assets.ReadFile(p)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if executable[p] {
			mode = 0o755
		}
		switch {
		case strings.HasPrefix(p, "cmd/"), strings.HasPrefix(p, "internal/"), p == "go.mod", p == "go.sum":
			p = egressDir + p // berth-egress's build context
		}
		out = append(out, file{p, mode, b})
		return nil
	})
	out = append(out, file{".gitignore", 0o644, []byte(gitignore)})
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, err
}

// gitignore keeps <state>/berth out of git: at cutover the state root is the legacy checkout, a git
// repo, and berth's generated files must not show up in it (nor need an edit to its .gitignore).
// It's part of the stamp, not of the image tag.
const gitignore = "# berth's generated files (its image build context and compose.yml); not part of this checkout.\n*\n"

// hashOf is a stable content hash over (path, mode, content) of the files under prefix ("" = all).
func hashOf(all []file, prefix string) string {
	h := sha256.New()
	for _, f := range all {
		if !strings.HasPrefix(f.path, prefix) {
			continue
		}
		fmt.Fprintf(h, "%s\x00%o\x00%d\x00", f.path, f.mode, len(f.data))
		h.Write(f.data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Embedded describes the embedded assets as they would be materialized under stateRoot, without
// writing anything.
func Embedded(stateRoot string) (Set, error) {
	all, err := files()
	if err != nil {
		return Set{}, err
	}
	dir := path.Join(stateRoot, Dir)
	return Set{Compose: path.Join(dir, "compose.yml"), Mediated: path.Join(dir, "compose.mediated.yml"), ImageDir: path.Join(dir, "image"), Tag: ImageRepo + ":" + hashOf(all, "image/")[:12],
		EgressDir: path.Join(dir, "egress"), EgressTag: EgressRepo + ":" + hashOf(all, egressDir)[:12]}, nil
}

// LockFile is the state root's lock, in berth's own directory (git-ignored with the rest of it).
const LockFile = ".lock"

// LeaseDir holds the active-host lease markers (#47), in berth's own directory too.
const LeaseDir = "lease"

// EgressLockDir holds what serializes changes to each org's held narrowing (#261), there too.
const EgressLockDir = "egress-lock"

// LockPath returns <stateRoot>/berth/.lock, creating the directory (with its .gitignore) if needed,
// so a lock taken before the first materialization doesn't show up in a git checkout either.
func LockPath(fsys host.FS, stateRoot string) (string, error) {
	dir := path.Join(stateRoot, Dir)
	if err := fsys.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	gi := path.Join(dir, ".gitignore")
	if _, err := fsys.Stat(gi); err != nil {
		// Two commands can get here at once; the loser's create fails with ErrExist, which is fine.
		if err := fsys.WriteFile(gi, []byte(gitignore), 0o644); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return path.Join(dir, LockFile), nil
}

// Materialized reports whether <stateRoot>/berth holds the current embedded assets.
func Materialized(fsys host.FS, stateRoot string) bool {
	all, err := files()
	if err != nil {
		return false
	}
	b, err := fsys.ReadFile(path.Join(stateRoot, Dir, stampFile))
	return err == nil && strings.TrimSpace(string(b)) == hashOf(all, "")
}

// Materialize writes the embedded assets to <stateRoot>/berth unless they're already there. Stale
// image/ files are removed. The stamp is written last, so an interrupted write is redone next time.
// A <stateRoot>/berth that has files but no stamp isn't berth's, and is refused.
func Materialize(fsys host.FS, stateRoot string) (Set, error) {
	set, err := Embedded(stateRoot)
	if err != nil {
		return Set{}, err
	}
	if Materialized(fsys, stateRoot) {
		return set, nil
	}
	all, _ := files()
	dir := path.Join(stateRoot, Dir)
	if _, err := fsys.ReadFile(path.Join(dir, stampFile)); err != nil {
		if entries, rerr := fsys.ReadDir(dir); rerr == nil {
			for _, e := range entries {
				if n := e.Name(); n != LockFile && n != LeaseDir && n != EgressLockDir && n != ".gitignore" {
					return Set{}, fmt.Errorf("%s exists and isn't berth's (no %s stamp); move it away", dir, stampFile)
				}
			}
		}
	}
	if err := fsys.MkdirAll(path.Join(dir, "image"), 0o755); err != nil {
		return Set{}, err
	}
	want := map[string]bool{}
	// A Go file left from another build would be compiled with this one's.
	if err := removeTree(fsys, path.Join(dir, "egress")); err != nil {
		return Set{}, err
	}
	for _, f := range all {
		want[f.path] = true
		p := path.Join(dir, f.path)
		if err := fsys.MkdirAll(path.Dir(p), 0o755); err != nil {
			return Set{}, err
		}
		if err := fsys.WriteFileAtomic(p, f.data, f.mode); err != nil {
			return Set{}, err
		}
	}
	if entries, err := fsys.ReadDir(path.Join(dir, "image")); err == nil {
		for _, e := range entries {
			if p := "image/" + e.Name(); !e.IsDir() && !want[p] {
				if err := fsys.Remove(path.Join(dir, p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return Set{}, err
				}
			}
		}
	}
	if err := fsys.WriteFileAtomic(path.Join(dir, stampFile), []byte(hashOf(all, "")+"\n"), 0o644); err != nil {
		return Set{}, err
	}
	return set, nil
}

// removeTree removes dir and what is under it, if it is there.
func removeTree(fsys host.FS, dir string) error {
	entries, err := fsys.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if e.IsDir() {
			if err := removeTree(fsys, p); err != nil {
				return err
			}
		} else if err := fsys.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return fsys.Remove(dir)
}

// Override is BERTH_IMAGE_DIR: build from dir (a flat image/ directory) instead of the embedded
// copy. The tag is a hash of its files, read through fsys.
func Override(fsys host.FS, set Set, dir string) (Set, error) {
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return Set{}, fmt.Errorf("BERTH_IMAGE_DIR: %w", err)
	}
	var all []file
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fi, err := fsys.Stat(path.Join(dir, e.Name()))
		if err != nil {
			return Set{}, err
		}
		b, err := fsys.ReadFile(path.Join(dir, e.Name()))
		if err != nil {
			return Set{}, err
		}
		all = append(all, file{"image/" + e.Name(), fi.Mode().Perm(), b})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].path < all[j].path })
	set.ImageDir, set.Tag = dir, ImageRepo+":"+hashOf(all, "image/")[:12]
	return set, nil
}
