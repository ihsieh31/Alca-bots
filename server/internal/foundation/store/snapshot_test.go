package store_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

func TestSnapshotFile(t *testing.T) {
	db, source := openTestDB(t, store.Options{})
	createItemsTable(t, db)
	ctx := context.Background()
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO test_items(value) VALUES ('wal')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "snapshot #1?.db")
	if err := store.SnapshotFile(ctx, source, dst); err != nil {
		t.Fatal(err)
	}
	if err := store.SnapshotFile(ctx, source, dst); err == nil {
		t.Fatal("overwrote snapshot")
	}
	if err := store.VerifySnapshot(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dst); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("snapshot permissions", err)
	}
	copyDB, err := store.Open(dst, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	if got := countItems(t, copyDB, "value = ?", "wal"); got != 1 {
		t.Fatal(got)
	}
}

func TestSnapshotRejectsJournalLink(t *testing.T) {
	db, source := openTestDB(t, store.Options{})
	createItemsTable(t, db)
	if err := os.Symlink(source, source+"-journal"); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(source + "-journal")
	if err := store.SnapshotFile(context.Background(), source, filepath.Join(t.TempDir(), "db")); err == nil {
		t.Fatal("accepted journal link")
	}
}
