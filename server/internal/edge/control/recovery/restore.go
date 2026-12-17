package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

type entry struct {
	path, hash string
	mode       fs.FileMode
}

// parse accepts the portable [id, {path: null | [sha256, mode]}] wire format.
// Decode object keys individually so duplicates cannot silently replace earlier files.
func parse(raw []byte, ref Receipt) ([]entry, error) {
	if !utf8.Valid(raw) || sum(raw) != ref.SHA256 {
		return nil, invalid
	}
	var header []json.RawMessage
	var id string
	if json.Unmarshal(raw, &header) != nil || len(header) != 2 || json.Unmarshal(header[0], &id) != nil || id != ref.ID {
		return nil, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(header[1]))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	seen := map[string]bool{}
	var result []entry
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok || !fs.ValidPath(name) || seen[name] || strings.ContainsRune(name, 0) {
			return nil, invalid
		}
		seen[name] = true
		root, child, _ := strings.Cut(name, "/")
		if name != database && !slices.Contains(trees, root) {
			return nil, invalid
		}
		e := entry{path: name}
		var pair []json.RawMessage
		if dec.Decode(&pair) != nil {
			return nil, invalid
		}
		if pair != nil {
			var mode *uint32
			if child == "" || len(pair) != 2 || json.Unmarshal(pair[0], &e.hash) != nil || !hashPattern.MatchString(e.hash) || json.Unmarshal(pair[1], &mode) != nil || mode == nil || *mode & ^uint32(0700) != 0 {
				return nil, invalid
			}
			e.mode = 0600 | fs.FileMode(*mode&0100)
		} else if name == database {
			return nil, invalid
		}
		result = append(result, e)
	}
	if _, err := dec.Token(); err != nil || !seen[database] || !seen["homes"] {
		return nil, invalid
	}
	slices.SortFunc(result, func(a, b entry) int { return strings.Compare(a.path, b.path) })
	return result, nil
}

func (r *Repository) materialize(ctx context.Context, source string, ref Receipt, publish bool) (string, error) {
	f, err := os.OpenFile(filepath.Join(source, manifest), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxManifest {
		return "", invalid
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil || len(raw) > maxManifest {
		return "", invalid
	}
	entries, err := parse(raw, ref)
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(r.dir, ".verify-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err = os.Mkdir(filepath.Join(stage, "db"), 0700); err != nil {
		return "", err
	}
	for _, e := range entries {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		dst := filepath.Join(stage, e.path)
		if e.hash == "" {
			if err = os.Mkdir(dst, 0700); err != nil {
				return "", err
			}
			continue
		}
		got, err := copyNew(ctx, filepath.Join(source, e.hash), dst, e.mode)
		if err != nil {
			return "", err
		}
		if got != e.hash {
			return "", invalid
		}
	}
	if err = store.VerifySnapshot(ctx, filepath.Join(stage, database)); err != nil {
		return "", err
	}
	if !publish {
		return "", nil
	}
	target := filepath.Join(r.dir, "restored-"+ref.ID)
	if err = publishNew(stage, target); err != nil {
		return "", err
	}
	return target, nil
}
