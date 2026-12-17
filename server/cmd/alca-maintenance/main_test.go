//go:build alca_m6 && (darwin || linux)

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

func allow() error { return nil }

func setup(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"archive", "fixture/homes/test", "fixture/db"} {
		if err = os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(root, ".alca-m6-drill"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "fixture/homes/test/fixture.txt"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(root, "fixture/db/alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE events(value TEXT); INSERT INTO events VALUES ('fixture')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestDeniedBeforeIO(t *testing.T) {
	denied := errors.New("denied")
	for _, op := range []string{"backup", "verify", "restore"} {
		if err := run(context.Background(), []string{op, "/missing"}, io.Discard, func() error { return denied }); !errors.Is(err, denied) {
			t.Fatal(err)
		}
	}
}

func TestMaintenanceRestrictions(t *testing.T) {
	root := setup(t)
	ctx := context.Background()
	reject := func(args ...string) {
		t.Helper()
		if err := run(ctx, args, io.Discard, allow); err == nil {
			t.Fatal("accepted", args)
		}
	}
	reject("restore", root, "id", "hash")
	reject("backup", root, "alternate")
	reject("backup", root+"/../")
	flag := filepath.Join(root, ".alca-m6-drill")
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	reject("backup", root)
	if err := os.WriteFile(flag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	reject("backup", root)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "fixture/vault"), 0700); err != nil {
		t.Fatal(err)
	}
	reject("backup", root)
	if err := os.Remove(filepath.Join(root, "fixture/vault")); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "fixture/homes/test/fixture.txt")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(flag, file); err != nil {
		t.Fatal(err)
	}
	reject("backup", root)
}

// Interrupt when the repository has written a snapshot but is still verifying it.
type interrupt struct {
	context.Context
	archive string
	cancel  context.CancelFunc
}

func (c interrupt) Err() error {
	entries, _ := os.ReadDir(c.archive)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".verify-") {
			c.cancel()
		}
	}
	return c.Context.Err()
}

func TestInterruptedBackupAndRetry(t *testing.T) {
	root := setup(t)
	archive := filepath.Join(root, "archive")
	args := []string{"backup", root}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	if err := run(interrupt{ctx, archive, cancel}, args, &out, allow); !errors.Is(err, context.Canceled) {
		t.Fatal("expected interrupted verification", err)
	}
	files, err := os.ReadDir(archive)
	if err != nil || len(files) != 0 || out.Len() != 0 {
		t.Fatal("unpublished stage leaked", files, err)
	}
	ctx = context.Background()
	if err = run(ctx, args, &out, allow); err != nil {
		t.Fatal(err)
	}
	receipt := strings.Fields(out.String())
	if len(receipt) != 2 {
		t.Fatal("invalid receipt")
	}
	if err = os.Rename(filepath.Join(root, "fixture"), filepath.Join(root, "offline")); err != nil {
		t.Fatal(err)
	}
	verify := append([]string{"verify", root}, receipt...)
	if err = run(ctx, verify, io.Discard, allow); err != nil {
		t.Fatal(err)
	}
	verify[3] = strings.Repeat("0", 64)
	if err = run(ctx, verify, io.Discard, allow); err == nil {
		t.Fatal("incorrect hash accepted")
	}
}
