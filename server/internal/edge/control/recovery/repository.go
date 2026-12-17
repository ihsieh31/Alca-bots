// Package recovery provides the opt-in local backup operations for control.
// Callers must quiesce writers and use trusted, private directories.
package recovery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

const (
	database    = "db/alca.sqlite"
	layout      = "20060102T150405.000000Z"
	marker      = ".alca-recovery"
	manifest    = "manifest.json"
	maxManifest = 64 << 20
)

var (
	idPattern   = regexp.MustCompile(`^[0-9]{8}T[0-9]{12}Z$`)
	hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	trees       = []string{"homes", "browser", "vault", "runs"}
	invalid     = errors.New("invalid recovery archive")
)

type Receipt struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}

type Repository struct{ dir string }

// Open accepts only an operator-owned private directory, with no symlink aliases.
func Open(dir string) (*Repository, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if real != dir || !info.IsDir() || info.Mode().Perm()&0077 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, errors.New("private repository required")
	}
	return &Repository{dir}, nil
}

func (r *Repository) lock() (*os.File, error) {
	f, err := os.Open(r.dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (r *Repository) list() ([]string, error) {
	files, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range files {
		if !d.IsDir() || !idPattern.MatchString(d.Name()) {
			continue
		}
		info, err := os.Lstat(filepath.Join(r.dir, d.Name(), marker))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() && info.Size() == 0 {
			ids = append(ids, d.Name())
		}
	}
	return ids, nil
}

func (r *Repository) List() ([]string, error) {
	lock, err := r.lock()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	return r.list()
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// transfer hashes the exact bytes read and never follows a final symlink.
func transfer(ctx context.Context, path string, out io.Writer) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() {
		return "", invalid
	}
	h := sha256.New()
	w := io.MultiWriter(h, out)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err = io.CopyN(w, f, 1<<20)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	after, err := f.Stat()
	if err != nil {
		return "", err
	}
	if before.Size() != after.Size() || before.ModTime() != after.ModTime() {
		return "", errors.New("source changed")
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func copyNew(ctx context.Context, src, dst string, mode fs.FileMode) (string, error) {
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		return "", err
	}
	key, err := transfer(ctx, src, out)
	return key, errors.Join(err, out.Close())
}

func add(ctx context.Context, src, stage, prev string) (string, error) {
	tmp := filepath.Join(stage, "incoming")
	hash, err := copyNew(ctx, src, tmp, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	dest := filepath.Join(stage, hash)
	if _, err = os.Lstat(dest); err == nil {
		return hash, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if prev != "" {
		old := filepath.Join(prev, hash)
		if got, err := transfer(ctx, old, io.Discard); err == nil && got == hash {
			return hash, os.Link(old, dest)
		}
	}
	return hash, os.Rename(tmp, dest)
}

func collect(ctx context.Context, data, stage, prev, id string) ([]byte, error) {
	entries := map[string]any{}
	dbDir, err := os.Lstat(filepath.Join(data, "db"))
	if err != nil || !dbDir.IsDir() {
		return nil, invalid
	}
	tmp := filepath.Join(stage, "snapshot")
	if err := store.SnapshotFile(ctx, filepath.Join(data, database), tmp); err != nil {
		return nil, err
	}
	key, err := add(ctx, tmp, stage, prev)
	if err != nil {
		return nil, err
	}
	if err = os.Remove(tmp); err != nil {
		return nil, err
	}
	entries[database] = []any{key, 0600}
	for _, tree := range trees {
		base := filepath.Join(data, tree)
		info, err := os.Lstat(base)
		if errors.Is(err, fs.ErrNotExist) && tree != "homes" {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, invalid
		}
		err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
			name, err := filepath.Rel(data, path)
			if err != nil || !utf8.ValidString(name) {
				return invalid
			}
			if d.IsDir() {
				entries[name] = nil
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
				return invalid
			}
			hash, err := add(ctx, path, stage, prev)
			if err != nil {
				return err
			}
			entries[name] = []any{hash, info.Mode().Perm() & 0700}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal([]any{id, entries})
}

// Now publishes a verified snapshot. A nonempty receipt plus error means pruning failed.
func (r *Repository) Now(ctx context.Context, data string) (Receipt, error) {
	var zero Receipt
	lock, err := r.lock()
	if err != nil {
		return zero, err
	}
	defer lock.Close()
	data, err = filepath.Abs(data)
	if err != nil {
		return zero, err
	}
	real, err := filepath.EvalSymlinks(data)
	if err != nil {
		return zero, err
	}
	if real != data || data == "/" || strings.HasPrefix(data+"/", r.dir+"/") || strings.HasPrefix(r.dir+"/", data+"/") {
		return zero, errors.New("separate data and repository directories required")
	}
	ids, err := r.list()
	if err != nil {
		return zero, err
	}
	id := strings.Replace(time.Now().UTC().Format(layout), ".", "", 1)
	var prev string
	if n := len(ids); n > 0 {
		if id <= ids[n-1] {
			return zero, errors.New("clock did not advance")
		}
		prev = filepath.Join(r.dir, ids[n-1])
	}
	stage, err := os.MkdirTemp(r.dir, ".create-")
	if err != nil {
		return zero, err
	}
	defer os.RemoveAll(stage)
	raw, err := collect(ctx, data, stage, prev, id)
	if err != nil {
		return zero, err
	}
	if len(raw) > maxManifest {
		return zero, invalid
	}
	if err = os.WriteFile(filepath.Join(stage, manifest), raw, 0600); err != nil {
		return zero, err
	}
	if err = os.WriteFile(filepath.Join(stage, marker), nil, 0600); err != nil {
		return zero, err
	}
	ref := Receipt{id, sum(raw)}
	if _, err = r.materialize(ctx, stage, ref, false); err != nil {
		return zero, err
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	if err = publishNew(stage, filepath.Join(r.dir, id)); err != nil {
		return zero, err
	}
	for len(ids) > 6 {
		if err = os.RemoveAll(filepath.Join(r.dir, ids[0])); err != nil {
			return ref, err
		}
		ids = ids[1:]
	}
	return ref, nil
}

func (r *Repository) Verify(ctx context.Context, ref Receipt) error {
	_, err := r.recover(ctx, ref, false)
	return err
}

func (r *Repository) Restore(ctx context.Context, ref Receipt) (string, error) {
	return r.recover(ctx, ref, true)
}

func (r *Repository) recover(ctx context.Context, ref Receipt, publish bool) (string, error) {
	lock, err := r.lock()
	if err != nil {
		return "", err
	}
	defer lock.Close()
	ids, err := r.list()
	if err != nil {
		return "", err
	}
	if !slices.Contains(ids, ref.ID) {
		return "", invalid
	}
	return r.materialize(ctx, filepath.Join(r.dir, ref.ID), ref, publish)
}
