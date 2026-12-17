package recovery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

// Exercise the operator's offline rehearsal with synthetic inputs. Running
// candidate migrations against a restored copy proves more than verifying
// the receipt alone, and leaves both the backup and source unchanged.
func TestOfflineUpgradeRehearsal(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, archive := filepath.Join(root, "source"), filepath.Join(root, "archive")
	for _, dir := range []string{archive, filepath.Join(source, "homes")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := Open(archive)
	if err != nil {
		t.Fatal(err)
	}

	v1 := &fstest.MapFile{Data: []byte("CREATE TABLE rehearsal (content TEXT); INSERT INTO rehearsal VALUES ('pinned fixture');")}
	old := store.MigrationSet{Module: "fixture", Layer: 1, FS: fstest.MapFS{"schema/001_base.sql": v1}}
	open := func(data string) *store.DB {
		t.Helper()
		db, err := store.Open(filepath.Join(data, database), store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	sourceDB := open(source)
	if err := sourceDB.Migrate(ctx, []store.MigrationSet{old}); err != nil {
		t.Fatal(err)
	}
	receipt, err := repo.Now(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := repo.Restore(ctx, receipt)
	if err != nil {
		t.Fatal(err)
	}
	candidate := open(dir)
	next := store.MigrationSet{Module: "fixture", Layer: 1, FS: fstest.MapFS{
		"schema/001_base.sql":      v1,
		"schema/002_candidate.sql": &fstest.MapFile{Data: []byte("ALTER TABLE rehearsal ADD COLUMN upgraded INTEGER NOT NULL DEFAULT 1;")},
	}}
	for range 2 {
		if err := candidate.Migrate(ctx, []store.MigrationSet{next}); err != nil {
			t.Fatal(err)
		}
	}
	var content string
	var upgraded int
	if err := candidate.Read(ctx).QueryRowContext(ctx, "SELECT content, upgraded FROM rehearsal").Scan(&content, &upgraded); err != nil || content != "pinned fixture" || upgraded != 1 {
		t.Fatalf("candidate content=%q upgraded=%d err=%v", content, upgraded, err)
	}
	broken := store.MigrationSet{Module: "fixture", Layer: 1, FS: fstest.MapFS{
		"schema/001_base.sql":      v1,
		"schema/002_candidate.sql": next.FS.(fstest.MapFS)["schema/002_candidate.sql"],
		"schema/003_broken.sql":    &fstest.MapFile{Data: []byte("UPDATE rehearsal SET content='bad'; SELECT * FROM missing_table;")},
	}}
	if err := candidate.Migrate(ctx, []store.MigrationSet{broken}); err == nil || !strings.Contains(err.Error(), "missing_table") {
		t.Fatalf("expected missing_table during candidate migration, got %v", err)
	}
	if err := candidate.Read(ctx).QueryRowContext(ctx, "SELECT content FROM rehearsal").Scan(&content); err != nil || content != "pinned fixture" {
		t.Fatalf("failed migration was not rolled back: %q %v", content, err)
	}
	var failedApplied int
	if err := candidate.Read(ctx).QueryRowContext(ctx, "SELECT count(*) FROM store_migrations WHERE module='fixture' AND name='003_broken.sql'").Scan(&failedApplied); err != nil || failedApplied != 0 {
		t.Fatalf("failed migration was recorded: %d (%v)", failedApplied, err)
	}

	if err := sourceDB.Read(ctx).QueryRowContext(ctx, "SELECT count(*) FROM pragma_table_info('rehearsal') WHERE name='upgraded'").Scan(&upgraded); err != nil || upgraded != 0 {
		t.Fatalf("source schema changed: %d (%v)", upgraded, err)
	}
	if err := repo.Verify(ctx, receipt); err != nil {
		t.Fatal("rehearsal damaged trusted backup", err)
	}
}
