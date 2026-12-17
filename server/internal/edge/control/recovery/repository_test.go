package recovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

func TestPrivateRepository(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, archive := filepath.Join(parent, "data"), filepath.Join(parent, "archive")
	for _, dir := range []string{archive, filepath.Join(data, "homes")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(data, database), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	lock, err := repo.lock()
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.Now(ctx, data)
	lock.Close()
	if err == nil {
		t.Fatal("concurrent operation permitted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = repo.Now(canceled, data); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(archive); err != nil || len(files) != 0 {
		t.Fatal("staging leaked", err)
	}
	receipt, err := repo.Now(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := repo.Verify(ctx, receipt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = repo.Restore(canceled, receipt); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = repo.Restore(ctx, receipt); err != nil {
		t.Fatal(err)
	}
}
