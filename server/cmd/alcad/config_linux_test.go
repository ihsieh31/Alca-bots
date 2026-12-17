//go:build linux && alca_m7

package main

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const linuxSample = `public_origin="https://example.test"
data_dir="/var/lib/alca"
helper_socket="/run/alca/helper.sock"
service_uid=501
admin_gid=81
`

func TestLinuxConfigPolicy(t *testing.T) {
	if _, err := loadConfig("/tmp/other.toml"); err == nil {
		t.Fatal("accepted arbitrary config path")
	}
	service := &user.User{Username: "_alca", Uid: "501", Gid: "502"}
	cfg, err := decodeSettings([]byte(linuxSample), service)
	if err != nil || cfg.Listen != "127.0.0.1:7800" || cfg.ShutdownSeconds != 30 || cfg.ClaudeBin != "/usr/local/bin/claude" {
		t.Fatal(cfg, err)
	}
	for _, change := range [][2]string{
		{"501", "502"}, {"81", "502"}, {"81", "0"}, {"81", "4294967295"},
		{"/var/lib/alca", "/tmp/data"}, {"helper.sock", "other.sock"},
		{"https://", "http://"},
		{"", "unknown=true"}, {"", `listen="0.0.0.0:8888"`}, {"", `listen="127.0.0.1:0"`},
		{"", "shutdown_seconds=60"}, {"", "shutdown_seconds=-1"}, {"", `claude_bin="/tmp/claude"`},
	} {
		sample := strings.Replace(linuxSample, change[0], change[1], 1)
		if change[0] == "" {
			sample = linuxSample + change[1]
		}
		if _, err := decodeSettings([]byte(sample), service); err == nil {
			t.Fatalf("accepted %v", change)
		}
	}
}

func TestLinuxSettingsDescriptors(t *testing.T) {
	dir := t.TempDir()
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	owner := uint32(os.Geteuid())
	path := filepath.Join(dir, "etc/alca/alca.toml")
	parent := filepath.Dir(path)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(parent, 0755))
	must(os.WriteFile(path, []byte(linuxSample), 0644))
	got, err := readSettings(root, owner)
	if err != nil || string(got) != linuxSample {
		t.Fatal(err)
	}
	reject := func() {
		t.Helper()
		if _, err := readSettings(root, owner); err == nil {
			t.Fatal("unsafe settings accepted")
		}
	}
	if _, err = readSettings(root, owner+1); err == nil {
		t.Fatal("wrong owner")
	}
	must(os.Chmod(path, 0664))
	reject()
	must(os.Chmod(path, 0644))
	must(os.Chmod(parent, 0777))
	reject()
	must(os.Chmod(parent, 0755))
	must(os.Rename(parent, parent+".real"))
	must(os.Symlink(parent+".real", parent))
	reject()
	must(os.Remove(parent))
	must(os.Rename(parent+".real", parent))
	must(os.Rename(path, path+".real"))
	must(os.Symlink(path+".real", path))
	reject()
	must(os.Remove(path))
	must(os.Link(path+".real", path))
	reject()
	must(os.Remove(path))
	must(unix.Mkfifo(path, 0600))
	reject()
	must(os.Remove(path))
	must(os.WriteFile(path, make([]byte, linuxConfigLimit+1), 0600))
	reject()
}

func TestLinuxCoordinatorIdentity(t *testing.T) {
	cfg := Config{ServiceUID: 501, AdminGID: 81}
	if err := validateCoordinator(cfg, 501, 501, 502, []int{502}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		uid, euid, gid int
		groups         []int
	}{
		{0, 0, 502, nil}, {501, 0, 502, nil}, {502, 502, 502, nil}, {501, 501, 0, nil}, {501, 501, 81, nil}, {501, 501, 502, []int{502, 81}}, {501, 501, 502, []int{0}},
	} {
		if err := validateCoordinator(cfg, tc.uid, tc.euid, tc.gid, tc.groups); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
}
