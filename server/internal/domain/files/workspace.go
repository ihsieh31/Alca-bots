package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type workspaceManifest struct {
	Version string              `json:"version"`
	Root    string              `json:"-"`
	Logical string              `json:"logical_path"`
	Files   []protocol.FileHash `json:"files"`
}

// FreezeWorkspace 把目前的 workspace 完整複製到唯讀版本目錄。
func (l *Library) FreezeWorkspace(ctx context.Context, principal protocol.Principal, logical string) (protocol.Workspace, error) {
	if _, err := normalizeLogical(logical); err != nil {
		return protocol.Workspace{}, err
	}
	if target, err := normalizeLogical(logical); err != nil || target.area != "workspace" {
		return protocol.Workspace{}, fmt.Errorf("%w: 只能凍結 workspace", ErrInvalidPath)
	}
	if err := l.authorize(ctx, principal, principal.UserID, logical); err != nil {
		return protocol.Workspace{}, err
	}
	home, err := l.homeForUser(ctx, principal.UserID)
	if err != nil {
		return protocol.Workspace{}, err
	}
	layout, err := openHome(home)
	if err != nil {
		return protocol.Workspace{}, err
	}
	defer layout.close()
	return l.freeze(ctx, layout, principal.UserID, logical, nil)
}

// Workspace 依 owner 與 version 查詢不可變版本。
func (l *Library) Workspace(ctx context.Context, ownerID, version string) (protocol.Workspace, error) {
	if ownerID == "" || version == "" || strings.Contains(version, "/") || strings.Contains(version, "\\") {
		return protocol.Workspace{}, ErrInvalidPath
	}
	home, err := l.homeForUser(ctx, ownerID)
	if err != nil {
		return protocol.Workspace{}, err
	}
	var logical, manifestJSON, manifestHash, createdAt string
	err = l.db.Read(ctx).QueryRowContext(ctx, `
		SELECT logical_path, manifest_json, manifest_sha256, created_at
		FROM files_workspace_versions WHERE owner_user_id = ? AND version = ?`, ownerID, version,
	).Scan(&logical, &manifestJSON, &manifestHash, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Workspace{}, ErrNotFound
	}
	if err != nil {
		return protocol.Workspace{}, fmt.Errorf("files: 查詢 workspace 版本: %w", err)
	}
	if err := verifyManifestJSON(manifestJSON, manifestHash, version); err != nil {
		return protocol.Workspace{}, err
	}
	root := filepath.Join(home, ".alca", "workspaces", version)
	if _, err := os.Stat(root); err != nil {
		return protocol.Workspace{}, fmt.Errorf("files: 讀取版本目錄: %w", err)
	}
	return protocol.Workspace{Version: version, OwnerUserID: ownerID, Root: root, ManifestSHA256: manifestHash}, nil
}

func (l *Library) freeze(ctx context.Context, layout *homeLayout, ownerID, logical string, expected *protocol.FileEntry) (protocol.Workspace, error) {
	target, err := normalizeLogical(logical)
	if err != nil || target.area != "workspace" {
		return protocol.Workspace{}, fmt.Errorf("%w: 只能凍結 workspace", ErrInvalidPath)
	}
	source := filepath.Join(layout.home, filepath.FromSlash(target.rel))
	if _, err := layout.fsRoot.Lstat(filepath.FromSlash(target.rel)); errors.Is(err, os.ErrNotExist) {
		if err := layout.fsRoot.MkdirAll(filepath.FromSlash(target.rel), dirPerm); err != nil {
			return protocol.Workspace{}, err
		}
	} else if err != nil {
		return protocol.Workspace{}, fmt.Errorf("files: 讀取工作區: %w", err)
	}
	if err := l.EnsureHome(ctx, ownerID); err != nil {
		return protocol.Workspace{}, err
	}
	hashes, err := hashTree(source)
	if err != nil {
		return protocol.Workspace{}, err
	}
	if expected != nil {
		name := strings.TrimPrefix(expected.Path, "workspace/")
		found := false
		for _, item := range hashes {
			if item.Name == name && item.SHA256 == expected.SHA256 && item.Size == expected.Size {
				found = true
				break
			}
		}
		if !found {
			return protocol.Workspace{}, ErrConflict
		}
	}

	manifestBytes, version, manifestHash, err := buildManifest(logical, hashes)
	if err != nil {
		return protocol.Workspace{}, err
	}
	versionDir := filepath.Join(layout.home, ".alca", "workspaces", version)
	exists := false
	if _, err := os.Lstat(versionDir); err == nil {
		exists = true
		data, err := os.ReadFile(filepath.Join(versionDir, "manifest.json"))
		if err != nil || string(data) != string(manifestBytes) {
			return protocol.Workspace{}, ErrConflict
		}
		if err := verifyFrozenHashes(versionDir, hashes); err != nil {
			return protocol.Workspace{}, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return protocol.Workspace{}, fmt.Errorf("files: 檢查版本目錄: %w", err)
	}

	if !exists {
		if err := l.fs.Clone(ctx, source, versionDir); err != nil {
			return protocol.Workspace{}, fmt.Errorf("files: 建立唯讀版本: %w", err)
		}
		if err := verifyTreeHashes(versionDir, hashes); err != nil {
			_ = os.RemoveAll(versionDir)
			return protocol.Workspace{}, err
		}
		if err := os.WriteFile(filepath.Join(versionDir, "manifest.json"), manifestBytes, 0o400); err != nil {
			_ = os.RemoveAll(versionDir)
			return protocol.Workspace{}, err
		}
		if err := makeReadOnly(versionDir); err != nil {
			_ = os.RemoveAll(versionDir)
			return protocol.Workspace{}, err
		}
	}
	user, err := l.users.GetUser(ctx, ownerID)
	if err != nil {
		return protocol.Workspace{}, err
	}
	if err := filepath.WalkDir(versionDir, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return l.memberAccess(ctx, name, user.UnixUID, false)
	}); err != nil {
		return protocol.Workspace{}, err
	}

	createdAt := time.Now().UTC().Format(time.RFC3339)
	err = l.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO files_workspace_versions(version, owner_user_id, logical_path, manifest_sha256, manifest_json, created_at)
			VALUES(?, ?, ?, ?, ?, ?)
			ON CONFLICT(owner_user_id, version) DO NOTHING`,
			version, ownerID, logical, manifestHash, string(manifestBytes), createdAt,
		)
		return err
	})
	if err != nil {
		if !exists {
			_ = os.RemoveAll(versionDir)
		}
		return protocol.Workspace{}, err
	}
	return protocol.Workspace{Version: version, OwnerUserID: ownerID, Root: versionDir, ManifestSHA256: manifestHash}, nil
}

func hashTree(root string) ([]protocol.FileHash, error) { return hashTreeContent(root, false) }

func hashTreeContent(root string, frozen bool) ([]protocol.FileHash, error) {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return []protocol.FileHash{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("files: 讀取工作區: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: 工作區不是普通目錄", ErrInvalidPath)
	}
	var hashes []protocol.FileHash
	err = filepath.WalkDir(root, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: 工作區含 symlink: %s", ErrInvalidPath, filePath)
		}
		if entry.IsDir() {
			return nil
		}
		if filePath == filepath.Join(root, "manifest.json") {
			if frozen {
				return nil
			}
			return fmt.Errorf("%w: manifest.json 為保留名稱", ErrInvalidPath)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%w: 工作區含特殊檔案: %s", ErrInvalidPath, filePath)
		}
		rel, err := filepath.Rel(root, filePath)
		if err != nil {
			return err
		}
		hash, size, err := hashFile(filePath)
		if err != nil {
			return err
		}
		hashes = append(hashes, protocol.FileHash{Name: filepath.ToSlash(rel), SHA256: hash, Size: size})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("files: 計算工作區內容: %w", err)
	}
	sort.Slice(hashes, func(i, j int) bool { return hashes[i].Name < hashes[j].Name })
	return hashes, nil
}

func hashFile(name string) (string, int64, error) {
	file, err := os.Open(name)
	if err != nil {
		return "", 0, fmt.Errorf("files: 開啟 %q: %w", name, err)
	}
	defer file.Close()
	hasher := sha256.New()
	size, err := io.Copy(hasher, file)
	if err != nil {
		return "", 0, fmt.Errorf("files: 讀取 %q: %w", name, err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, nil
}

func buildManifest(logical string, hashes []protocol.FileHash) ([]byte, string, string, error) {
	if hashes == nil {
		hashes = []protocol.FileHash{}
	}
	manifest := workspaceManifest{Logical: logical, Files: hashes}
	final, err := json.Marshal(manifest)
	if err != nil {
		return nil, "", "", fmt.Errorf("files: 序列化 manifest: %w", err)
	}
	sum := sha256.Sum256(final)
	version := hex.EncodeToString(sum[:])
	manifest.Version = version
	final, err = json.Marshal(manifest)
	if err != nil {
		return nil, "", "", fmt.Errorf("files: 序列化 manifest: %w", err)
	}
	sum = sha256.Sum256(final)
	manifestHash := hex.EncodeToString(sum[:])
	return final, version, manifestHash, nil
}

func verifyManifestJSON(raw, expectedHash, version string) error {
	var manifest workspaceManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		return fmt.Errorf("files: 解析 manifest: %w", err)
	}
	sum := sha256.Sum256([]byte(raw))
	if hex.EncodeToString(sum[:]) != expectedHash || manifest.Version != version {
		return fmt.Errorf("%w: manifest 版本不符", ErrConflict)
	}
	return nil
}

func verifyTreeHashes(root string, hashes []protocol.FileHash) error {
	actual, err := hashTree(root)
	if err != nil {
		return err
	}
	if len(actual) != len(hashes) {
		return fmt.Errorf("%w: 版本內容與 manifest 不符", ErrConflict)
	}
	for index := range actual {
		if actual[index] != hashes[index] {
			return fmt.Errorf("%w: 版本內容與 manifest 不符", ErrConflict)
		}
	}
	return nil
}

func makeReadOnly(root string) error {
	return filepath.WalkDir(root, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		mode := os.FileMode(0o400)
		if entry.IsDir() {
			mode = 0o700
		}
		if err := os.Chmod(name, mode); err != nil {
			return fmt.Errorf("files: 設定唯讀 %q: %w", name, err)
		}
		return nil
	})
}

var _ = path.Base

func verifyFrozenHashes(root string, hashes []protocol.FileHash) error {
	actual, err := hashTreeContent(root, true)
	if err != nil {
		return err
	}
	if len(actual) != len(hashes) {
		return ErrConflict
	}
	for i := range actual {
		if actual[i] != hashes[i] {
			return ErrConflict
		}
	}
	return nil
}
