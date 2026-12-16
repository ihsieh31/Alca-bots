package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

var (
	errCloneNotSupported = errors.New("host: 此平台不支援 clonefile")
	errSymlink           = errors.New("host: 拒絕複製 symlink")
)

// NewFS 回傳直接使用系統呼叫的檔案系統實作。
func NewFS() FS {
	return osFS{}
}

type osFS struct{}

// Clone 建立 src 的獨立複本到 dst。macOS 先嘗試 clonefile，檔案系統不支援
// （ENOTSUP）時退回一般複製；來源樹內任何 symlink 都會被拒絕，目標一律以
// exclusive 方式建立，已存在時失敗。
func (osFS) Clone(ctx context.Context, src, dst string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if src == "" || dst == "" {
		return errors.New("host: Clone 需要來源與目標路徑")
	}

	srcInfo, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("host: 讀取來源 %q: %w", src, err)
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", errSymlink, src)
	}
	if err := rejectSymlinks(ctx, src); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("host: 目標 %q 已存在: %w", dst, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("host: 檢查目標 %q: %w", dst, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := cloneFile(src, dst); err == nil {
		return nil
	} else if !isCloneNotSupported(err) {
		return fmt.Errorf("host: clonefile %q -> %q: %w", src, dst, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := copyTree(ctx, src, dst, srcInfo); err != nil {
		return err
	}
	return nil
}

func rejectSymlinks(ctx context.Context, src string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("host: 掃描來源 %q: %w", path, walkErr)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", errSymlink, path)
		}
		return nil
	})
}

func copyTree(ctx context.Context, src, dst string, srcInfo os.FileInfo) (retErr error) {
	switch {
	case srcInfo.IsDir():
		if err := os.Mkdir(dst, srcInfo.Mode().Perm()|0o700); err != nil {
			return fmt.Errorf("host: 建立目標目錄 %q: %w", dst, err)
		}
		defer func() {
			if retErr != nil {
				_ = os.RemoveAll(dst)
			}
		}()
		entries, err := os.ReadDir(src)
		if err != nil {
			return fmt.Errorf("host: 讀取來源目錄 %q: %w", src, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			childSrc := filepath.Join(src, entry.Name())
			childDst := filepath.Join(dst, entry.Name())
			info, err := os.Lstat(childSrc)
			if err != nil {
				return fmt.Errorf("host: 讀取來源項目 %q: %w", childSrc, err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", errSymlink, childSrc)
			}
			if err := copyTree(ctx, childSrc, childDst, info); err != nil {
				return err
			}
		}
		if err := os.Chmod(dst, srcInfo.Mode().Perm()); err != nil {
			return fmt.Errorf("host: 設定目標目錄權限 %q: %w", dst, err)
		}
		return nil
	case srcInfo.Mode().IsRegular():
		return copyFile(ctx, src, dst, srcInfo)
	default:
		return fmt.Errorf("host: 不支援複製檔案類型 %s: %s", srcInfo.Mode().Type(), src)
	}
}

func copyFile(ctx context.Context, src, dst string, srcInfo os.FileInfo) (retErr error) {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("host: 開啟來源檔案 %q: %w", src, err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, srcInfo.Mode().Perm()|0o600)
	if err != nil {
		return fmt.Errorf("host: 建立目標檔案 %q: %w", dst, err)
	}
	defer func() {
		if closeErr := out.Close(); retErr == nil && closeErr != nil {
			retErr = fmt.Errorf("host: 關閉目標檔案 %q: %w", dst, closeErr)
		}
		if retErr != nil {
			_ = os.Remove(dst)
		}
	}()

	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := in.Read(buf)
		if n > 0 {
			if err := writeAll(out, buf[:n]); err != nil {
				return fmt.Errorf("host: 寫入目標檔案 %q: %w", dst, err)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return fmt.Errorf("host: 讀取來源檔案 %q: %w", src, readErr)
		}
	}
	if err := out.Chmod(srcInfo.Mode().Perm()); err != nil {
		return fmt.Errorf("host: 設定目標檔案權限 %q: %w", dst, err)
	}
	return nil
}

// MemberAccess 與 Clone 由同一個檔案系統依賴提供，方便單元測試替換 OS 權限操作。
func (osFS) MemberAccess(ctx context.Context, path string, uid uint32, writable bool) error {
	return MemberAccess(ctx, path, uid, writable)
}
