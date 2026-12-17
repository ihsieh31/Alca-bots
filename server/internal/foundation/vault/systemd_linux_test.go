//go:build linux && alca_m7

package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

const synthetic = "0123456789abcdef0123456789abcdef"

func keyFixture(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	p := filepath.Join(base, "etc/alca/vault.key")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(synthetic), 0400); err != nil {
		t.Fatal(err)
	}
	return base, p
}

func openTest(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLinuxSystemdHandoff(t *testing.T) {
	env := map[string]string{"LISTEN_PID": "123", "LISTEN_FDS": "1", "LISTEN_FDNAMES": "alca-vault"}
	get := func(k string) string { return env[k] }
	if !validHandoff(501, 501, 501, 123, get) {
		t.Fatal("valid metadata denied")
	}
	for _, test := range [][3]int{{0, 0, 0}, {501, 502, 502}, {501, 501, 0}} {
		if validHandoff(uint32(test[0]), test[1], test[2], 123, get) {
			t.Fatal("invalid service identity")
		}
	}
	for k, v := range env {
		env[k] = "wrong"
		if validHandoff(501, 501, 501, 123, get) {
			t.Fatal("accepted invalid", k)
		}
		env[k] = v
	}
}

func TestLinuxSystemdInheritedFile(t *testing.T) {
	if os.Getenv("ALCA_UNIT_TEST_CHILD") == "1" {
		f, err := takeSystemdFile()
		if err != nil {
			t.Fatal(err)
		}
		flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatal("inherited descriptor can leak")
		}
		s, err := bindSystemdKey(os.NewFile(4, "fixture-root"), f, uint32(os.Geteuid()))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		k, err := s.Key(context.Background())
		if err != nil || !bytes.Equal(k, []byte(synthetic)) {
			t.Fatal("unexpected fixture result")
		}
		clear(k)
		return
	}
	base, path := keyFixture(t)
	f := openTest(t, path)
	defer f.Close()
	child := exec.Command(os.Args[0], "-test.run=^TestLinuxSystemdInheritedFile$")
	root := openTest(t, base)
	defer root.Close()
	child.ExtraFiles = []*os.File{f, root}
	child.Env = []string{"ALCA_UNIT_TEST_CHILD=1"}
	if out, err := child.CombinedOutput(); err != nil || bytes.Contains(out, []byte(synthetic)) {
		t.Fatal("inherited file test failed or leaked synthetic data")
	}
}

func TestLinuxSystemdVault(t *testing.T) {
	base, path := keyFixture(t)
	source, err := bindSystemdKey(openTest(t, base), openTest(t, path), uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	ctx := context.Background()
	v, err := New(t.TempDir(), source)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := v.Put(ctx, "fixture", []byte("test value"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			secret, err := v.Get(ctx, ref)
			if err != nil {
				t.Error(err)
				return
			}
			defer secret.Zero()
			if err := secret.Use(func(b []byte) error {
				if !bytes.Equal(b, []byte("test value")) {
					return errors.New("unexpected plaintext")
				}
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if k, err := source.Key(canceled); k != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	if err = os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte(synthetic), 0400); err != nil {
		t.Fatal(err)
	}
	if k, err := source.Key(ctx); k != nil || !errors.Is(err, errSystemdKey) {
		t.Fatal("rotated descriptor accepted")
	}
}

func TestLinuxSystemdKeyRejection(t *testing.T) {
	for _, name := range []string{"owner", "mode", "special", "writable-dir", "symlink-dir", "symlink-file", "hardlink", "short", "long", "wrong-file", "writable-fd", "metadata-only", "fifo", "missing"} {
		t.Run(name, func(t *testing.T) {
			base, p := keyFixture(t)
			must := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			owner := uint32(os.Geteuid())
			f := openTest(t, p)
			switch name {
			case "owner":
				owner++
			case "mode":
				must(os.Chmod(p, 0440))
			case "special":
				must(os.Chmod(p, os.ModeSetuid|0400))
			case "writable-dir":
				must(os.Chmod(filepath.Dir(p), 0770))
			case "symlink-dir", "symlink-file":
				target := p
				if name == "symlink-dir" {
					target = filepath.Dir(p)
				}
				must(os.Rename(target, target+".real"))
				must(os.Symlink(target+".real", target))
			case "hardlink":
				must(os.Link(p, p+".second"))
			case "short", "long":
				must(os.Chmod(p, 0600))
				size := int64(31)
				if name == "long" {
					size = 33
				}
				must(os.Truncate(p, size))
				must(os.Chmod(p, 0400))
			case "wrong-file":
				f.Close()
				must(os.WriteFile(p+".other", []byte(synthetic), 0400))
				f = openTest(t, p+".other")
			case "writable-fd":
				f.Close()
				must(os.Chmod(p, 0600))
				rw, err := os.OpenFile(p, os.O_RDWR, 0)
				must(err)
				f = rw
				must(os.Chmod(p, 0400))
			case "metadata-only":
				f.Close()
				fd, err := unix.Open(p, unix.O_PATH|unix.O_CLOEXEC, 0)
				must(err)
				f = os.NewFile(uintptr(fd), "fixture")
			case "fifo":
				must(os.Remove(p))
				must(unix.Mkfifo(p, 0400))
			case "missing":
				must(os.Remove(p))
			}
			s, err := bindSystemdKey(openTest(t, base), f, owner)
			if s != nil || err != errSystemdKey || strings.Contains(err.Error(), synthetic) {
				t.Fatal("unexpected key acceptance or unsafe error")
			}
			if _, err = f.Stat(); err == nil {
				t.Fatal("failed handoff leaked descriptor")
			}
		})
	}
}
