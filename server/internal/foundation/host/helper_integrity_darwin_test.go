//go:build darwin

package host

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestACLUsesPinnedFileAfterAncestorReplacement(t *testing.T) {
	root, err := os.MkdirTemp("/private/tmp", "alca-acl-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, "member")
	outside := filepath.Join(root, "outside")
	for _, p := range []string{dir, outside} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "file"), []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ops := &darwinHelperOps{root: root}
	file, err := ops.openDataPath(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyDarwinACEFile(context.Background(), file, "user:"+current.Username+" allow read"); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("/bin/ls", "-le", filepath.Join(outside, "file")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(output), "allow read") {
		t.Fatal("ACL 不得加到置換後的核准範圍外檔案")
	}
	output, err = exec.Command("/bin/ls", "-le", filepath.Join(dir+"-old", "file")).Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "allow read") {
		t.Fatal("ACL 必須套用原本固定的 inode")
	}
	if _, err := ops.openDataPath(filepath.Join(dir, "file")); err == nil {
		t.Fatal("逐段走訪必須拒絕 symlink 祖先")
	}
}

func TestFrozenAccessRemovesInheritedWriteACL(t *testing.T) {
	dir, err := os.MkdirTemp("/private/tmp", "alca-inherit-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("/bin/chmod", "+a", "user:"+current.Username+" allow read,write,file_inherit,directory_inherit", dir).Run(); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "file")
	if err := os.WriteFile(name, []byte("ok"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := MemberAccess(context.Background(), name, uint32(os.Geteuid()), false); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("/bin/ls", "-le", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(output), "write") {
		t.Fatal("frozen 複本不得保留來源繼承的寫入 ACL")
	}
}
