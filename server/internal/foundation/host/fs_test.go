package host_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
)

func TestCloneCopiesIndependentBytes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(filepath.Join(src, "nested", "deep"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	original := []byte("原始內容 first copy")
	if err := os.WriteFile(filepath.Join(src, "a.txt"), original, 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	nested := bytes.Repeat([]byte("0123456789abcdef"), 4096)
	if err := os.WriteFile(filepath.Join(src, "nested", "deep", "b.bin"), nested, 0o600); err != nil {
		t.Fatalf("WriteFile nested: %v", err)
	}

	fs := host.NewFS()
	dst := filepath.Join(dir, "dst")
	if err := fs.Clone(context.Background(), src, dst); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "a.txt"))
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("複本 a.txt = %q, err = %v", got, err)
	}
	gotNested, err := os.ReadFile(filepath.Join(dst, "nested", "deep", "b.bin"))
	if err != nil || !bytes.Equal(gotNested, nested) {
		t.Fatalf("複本 b.bin 不符，err = %v", err)
	}

	// 修改來源不影響複本。
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("已修改來源"), 0o640); err != nil {
		t.Fatalf("WriteFile 來源: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(dst, "a.txt"))
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("來源變更後複本被影響: %q, err = %v", got, err)
	}

	// 修改複本不影響來源。
	if err := os.WriteFile(filepath.Join(dst, "nested", "deep", "b.bin"), []byte("changed"), 0o600); err != nil {
		t.Fatalf("WriteFile 複本: %v", err)
	}
	gotSrc, err := os.ReadFile(filepath.Join(src, "nested", "deep", "b.bin"))
	if err != nil || !bytes.Equal(gotSrc, nested) {
		t.Fatalf("複本變更後來源被影響，err = %v", err)
	}

	t.Run("單一檔案", func(t *testing.T) {
		fileSrc := filepath.Join(dir, "one.txt")
		fileDst := filepath.Join(dir, "one-copy.txt")
		if err := os.WriteFile(fileSrc, []byte("single"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := fs.Clone(context.Background(), fileSrc, fileDst); err != nil {
			t.Fatalf("Clone 單檔: %v", err)
		}
		got, err := os.ReadFile(fileDst)
		if err != nil || string(got) != "single" {
			t.Fatalf("單檔複本 = %q, err = %v", got, err)
		}
	})

	t.Run("目標已存在", func(t *testing.T) {
		existing := filepath.Join(dir, "existing")
		if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := fs.Clone(context.Background(), filepath.Join(src, "a.txt"), existing); err == nil {
			t.Fatal("目標已存在時應失敗")
		}
		got, err := os.ReadFile(existing)
		if err != nil || string(got) != "keep" {
			t.Fatalf("既有目標被覆寫: %q, err = %v", got, err)
		}
	})

	t.Run("取消 context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dst := filepath.Join(dir, "cancelled")
		if err := fs.Clone(ctx, src, dst); !errors.Is(err, context.Canceled) {
			t.Fatalf("取消 context 應回 context.Canceled，實際 %v", err)
		}
		if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("取消後不應建立目標，err = %v", err)
		}
	})
}

func TestCloneRejectsSymlink(t *testing.T) {
	fs := host.NewFS()

	t.Run("來源內含 symlink", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		if err := os.MkdirAll(src, 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(src, "real.txt"), []byte("real"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink("real.txt", filepath.Join(src, "link.txt")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		dst := filepath.Join(dir, "dst")
		if err := fs.Clone(context.Background(), src, dst); err == nil {
			t.Fatal("來源含 symlink 時應失敗")
		}
		if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("失敗後不應留下目標，err = %v", err)
		}
	})

	t.Run("來源本身是 symlink", func(t *testing.T) {
		dir := t.TempDir()
		real := filepath.Join(dir, "real")
		if err := os.MkdirAll(real, 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(real, "a.txt"), []byte("a"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		link := filepath.Join(dir, "link")
		if err := os.Symlink(real, link); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		dst := filepath.Join(dir, "dst")
		if err := fs.Clone(context.Background(), link, dst); err == nil {
			t.Fatal("來源本身是 symlink 時應失敗")
		}
		if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("失敗後不應留下目標，err = %v", err)
		}
	})

	t.Run("巢狀目錄中的 symlink", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		nested := filepath.Join(src, "nested")
		if err := os.MkdirAll(nested, 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink("/etc/passwd", filepath.Join(nested, "escape")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		dst := filepath.Join(dir, "dst")
		if err := fs.Clone(context.Background(), src, dst); err == nil {
			t.Fatal("巢狀 symlink 應被拒絕")
		}
		if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("失敗後不應留下目標，err = %v", err)
		}
	})
}
