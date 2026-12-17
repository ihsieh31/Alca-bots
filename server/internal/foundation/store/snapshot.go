package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"modernc.org/sqlite"
)

func snapshotURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// SnapshotFile copies a quiesced data tree's SQLite database, including committed WAL pages.
// Both paths must be absolute and the caller must own the private staging directory.
func SnapshotFile(ctx context.Context, source, target string) error {
	if !filepath.IsAbs(source) || !filepath.IsAbs(target) {
		return errors.New("absolute paths required")
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 512 {
		return errors.New("invalid source database")
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		sidecar, e := os.Lstat(source + suffix)
		if suffix != "" && errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return e
		}
		if !sidecar.Mode().IsRegular() || sidecar.Sys().(*syscall.Stat_t).Nlink != 1 {
			return errors.New("invalid database link or special file")
		}
	}
	db, err := sql.Open("sqlite", snapshotURI(source)+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	err = c.Raw(func(raw any) (result error) {
		driver, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("unsupported backup driver")
		}
		backup, err := driver.NewBackup(snapshotURI(target))
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, backup.Finish()) }()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			more, err := backup.Step(128)
			if err != nil || !more {
				return err
			}
		}
	})
	if err != nil {
		return err
	}
	return VerifySnapshot(ctx, target)
}

// VerifySnapshot checks a standalone, immutable database without creating sidecars.
func VerifySnapshot(ctx context.Context, path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("absolute path required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 512 {
		return errors.New("invalid snapshot database")
	}
	db, err := sql.Open("sqlite", snapshotURI(path)+"?mode=ro&immutable=1&_pragma=trusted_schema(OFF)")
	if err != nil {
		return err
	}
	defer db.Close()
	var status string
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&status); err != nil {
		return err
	}
	if status != "ok" {
		return errors.New("database integrity failure")
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("database foreign key violation")
	}
	return rows.Err()
}
