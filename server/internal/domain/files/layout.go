// Package files 管理每位使用者的家目錄配置與邏輯路徑。
package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

var (
	// ErrNotFound 表示找不到使用者、檔案或版本。
	ErrNotFound = errors.New("files: 找不到資源")
	// ErrInvalidPath 表示邏輯路徑不在允許的區域或格式不合法。
	ErrInvalidPath = errors.New("files: 路徑不合法")
	// ErrForbidden 表示呼叫者沒有讀取該檔案的授權。
	ErrForbidden = errors.New("files: 沒有讀取權限")
	// ErrConflict 表示相同識別帶著不同內容重送。
	ErrConflict = errors.New("files: 請求衝突")
)

const (
	maxUploadSize = 100 << 20
	dirPerm       = 0o700
	filePerm      = 0o600
)

var botFileNames = map[string]bool{
	"persona.md":    true,
	"memory.md":     true,
	"team-notes.md": true,
}

// Users 是 files 從 identity 需要的窄介面。
type Users interface {
	GetUser(context.Context, string) (protocol.User, error)
	ActiveUsers(context.Context) ([]protocol.User, error)
}

type homeLayout struct {
	root   string
	home   string
	fsRoot *os.Root
}

type logicalTarget struct {
	rel  string
	area string
}

func normalizeLogical(logical string) (logicalTarget, error) {
	if logical == "" || strings.ContainsRune(logical, '\x00') || strings.HasPrefix(logical, "/") || filepath.IsAbs(logical) {
		return logicalTarget{}, ErrInvalidPath
	}
	if strings.HasPrefix(logical, "~") || strings.Contains(logical, "\\") {
		return logicalTarget{}, ErrInvalidPath
	}
	cleaned := path.Clean(filepath.ToSlash(logical))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return logicalTarget{}, ErrInvalidPath
	}
	parts := strings.Split(cleaned, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return logicalTarget{}, ErrInvalidPath
		}
	}

	for _, part := range parts {
		if part == ".alca" || strings.HasPrefix(part, ".") {
			return logicalTarget{}, ErrInvalidPath
		}
	}

	var area string
	switch {
	case parts[0] == "workspace":
		area = "workspace"
	case len(parts) >= 2 && parts[0] == "library" && parts[1] == "private":
		area = "library_private"
	case len(parts) >= 2 && parts[0] == "library" && parts[1] == "team":
		area = "library_team"
	case parts[0] == "library" && len(parts) == 1:
		return logicalTarget{}, ErrInvalidPath
	case parts[0] == "inbox":
		area = "inbox"
	default:
		return logicalTarget{}, ErrInvalidPath
	}
	if len(parts) == 1 && area != "workspace" {
		return logicalTarget{}, ErrInvalidPath
	}
	return logicalTarget{rel: cleaned, area: area}, nil
}

func homeRoot(dataRoot, name string) (string, error) {
	if dataRoot == "" || name == "" || strings.ContainsRune(name, '\x00') || filepath.IsAbs(name) {
		return "", ErrInvalidPath
	}
	home := filepath.Join(dataRoot, "homes", name)
	cleanRoot, err := filepath.Abs(dataRoot)
	if err != nil {
		return "", fmt.Errorf("files: 解析資料根目錄: %w", err)
	}
	cleanHome, err := filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("files: 解析家目錄: %w", err)
	}
	rel, err := filepath.Rel(cleanRoot, cleanHome)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", ErrInvalidPath
	}
	return cleanHome, nil
}

func openHome(home string) (*homeLayout, error) {
	info, err := os.Lstat(home)
	if err != nil {
		return nil, fmt.Errorf("files: 讀取家目錄: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: 家目錄不是普通目錄", ErrInvalidPath)
	}
	fsRoot, err := os.OpenRoot(home)
	if err != nil {
		return nil, fmt.Errorf("files: 開啟家目錄: %w", err)
	}
	return &homeLayout{root: filepath.Dir(filepath.Dir(home)), home: home, fsRoot: fsRoot}, nil
}

func (h *homeLayout) close() error {
	if h == nil || h.fsRoot == nil {
		return nil
	}
	err := h.fsRoot.Close()
	h.fsRoot = nil
	return err
}

func (h *homeLayout) resolve(logical string) (string, string, error) {
	target, err := normalizeLogical(logical)
	if err != nil {
		return "", "", err
	}
	rel := filepath.FromSlash(target.rel)
	info, err := h.fsRoot.Lstat(rel)
	if err != nil {
		return "", "", fmt.Errorf("files: 檢查 %q: %w", logical, err)
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%w: %q 不是普通檔案", ErrInvalidPath, logical)
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Sys() == nil {
		return "", "", fmt.Errorf("%w: %q 不是普通檔案", ErrInvalidPath, logical)
	}
	return filepath.Join(h.home, rel), target.area, nil
}

func (h *homeLayout) openFile(logical string) (*os.File, string, error) {
	target, err := normalizeLogical(logical)
	if err != nil {
		return nil, "", err
	}
	rel := filepath.FromSlash(target.rel)
	file, err := h.fsRoot.Open(rel)
	if err != nil {
		return nil, "", fmt.Errorf("files: 開啟 %q: %w", logical, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, "", fmt.Errorf("files: 檢查 %q: %w", logical, err)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, "", fmt.Errorf("%w: %q 不是普通檔案", ErrInvalidPath, logical)
	}
	return file, target.area, nil
}

func (h *homeLayout) ensureDir(rel string) error {
	info, err := h.fsRoot.Lstat(rel)
	switch {
	case err == nil:
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q 不是目錄", ErrInvalidPath, rel)
		}
		return nil
	case errors.Is(err, os.ErrNotExist):
		return h.fsRoot.MkdirAll(rel, dirPerm)
	default:
		return fmt.Errorf("files: 檢查目錄 %q: %w", rel, err)
	}
}

func (h *homeLayout) ensureBotFile(rel string, content []byte) error {
	info, err := h.fsRoot.Lstat(rel)
	switch {
	case err == nil:
		if !regularNonSymlink(info.Mode()) {
			return fmt.Errorf("%w: %q 不是普通檔案", ErrInvalidPath, rel)
		}
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("files: 檢查 bot 檔案 %q: %w", rel, err)
	}
	file, err := h.fsRoot.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("files: 建立 bot 檔案 %q: %w", rel, err)
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return fmt.Errorf("files: 寫入 bot 檔案 %q: %w", rel, err)
	}
	return file.Close()
}

func (h *homeLayout) openWrite(logical string) (*os.File, string, error) {
	target, err := normalizeLogical(logical)
	if err != nil {
		return nil, "", err
	}
	if err := validateWritableArea(target.area); err != nil {
		return nil, "", err
	}
	rel := filepath.FromSlash(target.rel)
	if err := h.ensureDir(filepath.Dir(rel)); err != nil {
		return nil, "", err
	}
	if info, err := h.fsRoot.Lstat(rel); err == nil {
		if !regularNonSymlink(info.Mode()) {
			return nil, "", fmt.Errorf("%w: %q 不是可覆寫的普通檔案", ErrInvalidPath, logical)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("files: 檢查 %q: %w", logical, err)
	}
	file, err := h.fsRoot.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, filePerm)
	if err != nil {
		return nil, "", fmt.Errorf("files: 寫入 %q: %w", logical, err)
	}
	return file, target.area, nil
}

func validateWritableArea(area string) error {
	switch area {
	case "workspace", "library_private", "library_team":
		return nil
	default:
		return fmt.Errorf("%w: 此區域不可上傳", ErrInvalidPath)
	}
}

func regularNonSymlink(mode os.FileMode) bool {
	return mode.IsRegular() && mode&os.ModeSymlink == 0
}
