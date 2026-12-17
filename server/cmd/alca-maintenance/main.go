//go:build alca_m6 && (darwin || linux)

// Command alca-maintenance exercises admin-only recovery on a small synthetic fixture.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/ihsieh31/alca-bots/server/internal/edge/control"
	"github.com/ihsieh31/alca-bots/server/internal/edge/control/recovery"
)

var invalid = errors.New("expected a private local M6 offline drill directory")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, control.RequireMaintenanceAdmin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer, authorize func() error) error {
	if err := authorize(); err != nil {
		return err
	}
	if !(len(args) == 2 && args[0] == "backup" || len(args) == 4 && args[0] == "verify") {
		return errors.New("usage: alca-maintenance backup ROOT | verify ROOT ID SHA256")
	}
	root := args[1]
	if err := validate(ctx, root, args[0] == "backup"); err != nil {
		return err
	}
	repo, err := recovery.Open(filepath.Join(root, "archive"))
	if err != nil {
		return err
	}
	if args[0] == "verify" {
		return repo.Verify(ctx, recovery.Receipt{ID: args[2], SHA256: args[3]})
	}
	ref, err := repo.Now(ctx, filepath.Join(root, "fixture"))
	if ref.ID != "" {
		_, writeErr := fmt.Fprintln(out, ref.ID, ref.SHA256)
		return errors.Join(err, writeErr)
	}
	return err
}

func validate(ctx context.Context, root string, backup bool) error {
	if !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root {
		return invalid
	}
	actual, err := filepath.EvalSymlinks(root)
	if err != nil || actual != root || !localDisk(root) {
		return invalid
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return invalid
	}
	dev := info.Sys().(*syscall.Stat_t).Dev
	check := func(info fs.FileInfo) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		if st.Dev != dev || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0077 != 0 {
			return invalid
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return invalid
		}
		return nil
	}
	if err = check(info); err != nil {
		return err
	}
	flag := filepath.Join(root, ".alca-m6-drill")
	info, err = os.Lstat(flag)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return invalid
	}
	if err = check(info); err != nil {
		return err
	}
	walk := func(dir string, source bool) error {
		return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if err = check(info); err != nil {
				return err
			}
			if path == dir && !info.IsDir() {
				return invalid
			}
			if !source {
				return nil
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			switch rel {
			case ".", "db", "homes", "homes/test":
				if !info.IsDir() {
					return invalid
				}
			case "db/alca.sqlite", "db/alca.sqlite-wal", "db/alca.sqlite-shm", "homes/test/fixture.txt":
				if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > 32<<20 {
					return invalid
				}
			default:
				return invalid
			}
			return nil
		})
	}
	if err = walk(filepath.Join(root, "archive"), false); err != nil {
		return err
	}
	if backup {
		fixture := filepath.Join(root, "fixture")
		if err = walk(fixture, true); err != nil {
			return err
		}
		if _, err = os.Lstat(filepath.Join(fixture, "homes/test/fixture.txt")); err != nil {
			return invalid
		}
	}
	return nil
}
