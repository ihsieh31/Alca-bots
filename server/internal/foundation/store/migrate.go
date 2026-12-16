package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"
)

// ErrMigrationChanged 表示已套用的遷移檔案內容與紀錄的雜湊不同。
var ErrMigrationChanged = errors.New("migration_changed")

// MigrationSet 是一個模組的遷移檔集合。FS 的根目錄為 schema/，內含 *.sql。
type MigrationSet struct {
	Module string
	Layer  int
	FS     fs.FS
}

type migration struct {
	module string
	layer  int
	name   string
	sql    string
	sha256 string
}

const createMigrationsTableSQL = `CREATE TABLE IF NOT EXISTS store_migrations(
	module TEXT NOT NULL,
	name TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	applied_at TEXT NOT NULL,
	PRIMARY KEY(module, name)
);`

// Migrate 依 Layer、Module、檔名順序套用尚未執行的遷移，並記錄內容雜湊。
func (d *DB) Migrate(ctx context.Context, sets []MigrationSet) error {
	if ctx == nil {
		ctx = context.Background()
	}
	migrations, err := collectMigrations(sets)
	if err != nil {
		return err
	}
	if err := d.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, createMigrationsTableSQL)
		return err
	}); err != nil {
		return fmt.Errorf("store: 建立遷移紀錄表: %w", err)
	}

	for _, m := range migrations {
		m := m
		if err := d.Write(ctx, func(tx *sql.Tx) error {
			var appliedHash string
			err := tx.QueryRowContext(ctx,
				`SELECT sha256 FROM store_migrations WHERE module = ? AND name = ?`,
				m.module, m.name,
			).Scan(&appliedHash)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				if _, err := tx.ExecContext(ctx, m.sql); err != nil {
					return fmt.Errorf("store: 執行遷移 %s/%s: %w", m.module, m.name, err)
				}
				appliedAt := time.Now().UTC().Format(time.RFC3339)
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO store_migrations(module, name, sha256, applied_at) VALUES(?, ?, ?, ?)`,
					m.module, m.name, m.sha256, appliedAt,
				); err != nil {
					return fmt.Errorf("store: 記錄遷移 %s/%s: %w", m.module, m.name, err)
				}
				return nil
			case err != nil:
				return fmt.Errorf("store: 查詢遷移 %s/%s: %w", m.module, m.name, err)
			case appliedHash != m.sha256:
				return fmt.Errorf("%w: module=%s name=%s", ErrMigrationChanged, m.module, m.name)
			default:
				return nil
			}
		}); err != nil {
			return err
		}
	}
	return nil
}

func collectMigrations(sets []MigrationSet) ([]migration, error) {
	byKey := make(map[string]migration)
	moduleLayers := make(map[string]int)

	for _, set := range sets {
		module := strings.TrimSpace(set.Module)
		if module == "" {
			return nil, errors.New("store: 遷移集缺少模組名稱")
		}
		if set.FS == nil {
			return nil, fmt.Errorf("store: 模組 %s 的遷移集缺少 FS", module)
		}
		if layer, ok := moduleLayers[module]; ok && layer != set.Layer {
			return nil, fmt.Errorf("store: 模組 %s 的 Layer 不一致（%d 與 %d）", module, layer, set.Layer)
		}
		moduleLayers[module] = set.Layer

		paths, err := schemaFilePaths(set.FS)
		if err != nil {
			return nil, fmt.Errorf("store: 讀取模組 %s 的 schema: %w", module, err)
		}
		for _, p := range paths {
			content, err := fs.ReadFile(set.FS, p)
			if err != nil {
				return nil, fmt.Errorf("store: 讀取遷移 %s/%s: %w", module, path.Base(p), err)
			}
			sum := sha256.Sum256(content)
			hash := hex.EncodeToString(sum[:])
			name := path.Base(p)
			key := module + "\x00" + name
			if existing, ok := byKey[key]; ok {
				if existing.sha256 != hash {
					return nil, fmt.Errorf("store: 遷移 %s/%s 在多個遷移集中內容不一致", module, name)
				}
				continue
			}
			byKey[key] = migration{
				module: module,
				layer:  set.Layer,
				name:   name,
				sql:    string(content),
				sha256: hash,
			}
		}
	}

	out := make([]migration, 0, len(byKey))
	for _, m := range byKey {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].layer != out[j].layer {
			return out[i].layer < out[j].layer
		}
		if out[i].module != out[j].module {
			return out[i].module < out[j].module
		}
		return out[i].name < out[j].name
	})
	return out, nil
}

func schemaFilePaths(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var paths []string
	hasSchemaDir := false
	for _, entry := range entries {
		if entry.IsDir() {
			if entry.Name() == "schema" {
				hasSchemaDir = true
			}
			continue
		}
		if strings.HasSuffix(entry.Name(), ".sql") {
			paths = append(paths, entry.Name())
		}
	}
	if len(paths) > 0 || !hasSchemaDir {
		return paths, nil
	}

	nested, err := fs.ReadDir(fsys, "schema")
	if err != nil {
		return nil, err
	}
	for _, entry := range nested {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			paths = append(paths, path.Join("schema", entry.Name()))
		}
	}
	return paths, nil
}
