//go:build linux && alca_m7

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLinuxProbe(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, home := range []string{a, b} {
		if err := os.Chmod(home, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := probe(a, b, true); err != nil {
		t.Fatal(err)
	}
	if err := probe(a, b, true); err == nil {
		t.Fatal("overwrote fixture")
	}
	if err := probe(a, b, false); err == nil {
		t.Fatal("missing peer counted as isolation")
	}
	if err := probe(b, a, true); err != nil {
		t.Fatal(err)
	}
	if err := probe(a, b, false); err == nil {
		t.Fatal("readable peer counted as isolation")
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(b, 0000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(b, 0700)
		if err := probe(a, b, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(a, 0755); err != nil {
		t.Fatal(err)
	}
	if err := probe(a, b, false); err == nil {
		t.Fatal("open home accepted")
	}
}

func TestLinuxSocketDrill(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	paths := [2]string{filepath.Join(dir, "a"), filepath.Join(dir, "b")}
	var sockets []*net.UnixListener
	for _, path := range paths {
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		sockets = append(sockets, ln)
		if err = os.Chmod(path, 0770); err != nil {
			t.Fatal(err)
		}
		uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
		if err = checkSocket(path, uid, gid); err != nil {
			t.Fatal(err)
		}
		if checkSocket(path, uid+1, gid) == nil || checkSocket(path, uid, gid+1) == nil {
			t.Fatal("untrusted socket owner")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := waitGone(canceled, paths, 0, time.Second, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if waitGone(ctx, paths, 0, 5*time.Millisecond, time.Millisecond) == nil {
		t.Fatal("stale sockets")
	}
	sockets[0].Close()
	if waitGone(ctx, paths, time.Minute, time.Minute, time.Second) == nil {
		t.Fatal("early exit")
	}
	sockets[1].Close()
	if err := waitGone(ctx, paths, 0, time.Second, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[0], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if waitGone(ctx, paths, 0, time.Second, time.Millisecond) == nil {
		t.Fatal("replaced socket")
	}
}

func TestLinuxWorkerHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	uid := uint32(os.Geteuid())
	if _, err = workerHandle(path, uid+1); err == nil {
		t.Fatal("wrong uid accepted")
	}
	fd, err := workerHandle(path, uid)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	ln.Close()
	if confirmExit([]int{fd}) == nil {
		t.Fatal("socket closure counted as process exit")
	}
}
