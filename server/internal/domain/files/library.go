package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schemaFS embed.FS

// Authorizer 由 sharing 實作；files 只問是否可讀，不自己判斷跨人規則。
type Authorizer interface {
	CanRead(context.Context, protocol.Principal, string, string) (bool, string)
}

// Library 是 files 模組的擁有者。
type Library struct {
	db           *store.DB
	users        Users
	fs           host.FS
	memberAccess func(context.Context, string, uint32, bool) error
	root         string
	auth         Authorizer
	mu           sync.Mutex
	events       *bus.Client
	unsub        bus.Unsubscribe
}

// NewLibrary 建立 Library；root 是 ALCA_DATA 根目錄。
func NewLibrary(db *store.DB, users Users, filesystem host.FS, root string, auth Authorizer) *Library {
	access := host.MemberAccess
	if permissions, ok := filesystem.(interface {
		MemberAccess(context.Context, string, uint32, bool) error
	}); ok {
		access = permissions.MemberAccess
	}
	return &Library{db: db, users: users, fs: filesystem, memberAccess: access, root: filepath.Clean(root), auth: auth}
}

// Migrations 回傳 files 模組自己的遷移集合。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "files", Layer: 2, FS: schemaFS}
}

// SubscribeCreated 向 bus 訂閱 user.created；組裝層呼叫後由 Close 一併取消。
func (l *Library) SubscribeCreated(events *bus.Client) error {
	if events == nil {
		return errors.New("files: 事件 client 不可為 nil")
	}
	unsub, err := events.Subscribe([]bus.EventType{bus.UserCreated}, func(ctx context.Context, ev bus.Event) {
		var payload bus.UserCreatedEvent
		if err := decodePayload(ev.Payload, &payload); err != nil || payload.UserID == "" {
			return
		}
		if err := l.EnsureHome(ctx, payload.UserID); err != nil && ctx.Err() == nil {
			return
		}
	}, bus.SubOptions{Capacity: 16})
	if err != nil {
		return fmt.Errorf("files: 訂閱 user.created: %w", err)
	}
	l.mu.Lock()
	previous := l.unsub
	l.events = events
	l.unsub = unsub
	l.mu.Unlock()
	if previous != nil {
		previous()
	}
	return nil
}

// Recover 補查所有 active 使用者的家目錄，用來補上遺漏的事件。
func (l *Library) Recover(ctx context.Context) error {
	users, err := l.users.ActiveUsers(ctx)
	if err != nil {
		return fmt.Errorf("files: 查詢 active 使用者: %w", err)
	}
	for _, user := range users {
		if err := l.EnsureHome(ctx, user.ID); err != nil {
			return fmt.Errorf("files: 補建 %s 的家目錄: %w", user.ID, err)
		}
	}
	return nil
}

// Close 取消事件訂閱。
func (l *Library) Close() error {
	l.mu.Lock()
	unsub := l.unsub
	l.unsub = nil
	l.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	return nil
}

// EnsureHome 只配置 helper 已建立的本人家目錄，不建立 OS 帳號。
// 重複呼叫可回放；未建立的目錄只回 INFO，不會自行 mkdir。
func (l *Library) EnsureHome(ctx context.Context, userID string) error {
	if userID == "" {
		return fmt.Errorf("%w: 缺少使用者識別碼", ErrInvalidPath)
	}
	user, err := l.users.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("files: 查詢使用者: %w", err)
	}
	if user.Name == "" {
		return fmt.Errorf("%w: 使用者沒有帳號名稱", ErrInvalidPath)
	}
	home, err := homeRoot(l.root, user.Name)
	if err != nil {
		return err
	}
	info, err := os.Lstat(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("files: 讀取家目錄: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: 家目錄不是普通目錄", ErrInvalidPath)
	}
	for _, rel := range []string{"workspace", "library", "library/private", "library/team", "inbox", "bots", ".alca", ".alca/workspaces", ".alca/runs", ".alca/worker-state"} {
		if err := ensureHomeDir(home, rel); err != nil {
			return err
		}
		writable := rel != ".alca" && rel != ".alca/workspaces"
		if err := l.memberAccess(ctx, filepath.Join(home, rel), user.UnixUID, writable); err != nil {
			return err
		}
	}
	return nil
}

// Resolve 把邏輯路徑轉成宿主機路徑與區域；只接受家目錄內的普通檔案。
func (l *Library) Resolve(ctx context.Context, userID, logical string) (string, string, error) {
	home, err := l.homeForUser(ctx, userID)
	if err != nil {
		return "", "", err
	}
	layout, err := openHome(home)
	if err != nil {
		return "", "", err
	}
	defer layout.close()
	resolved, area, err := layout.resolve(logical)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", ErrNotFound
	}
	return resolved, area, err
}

// List 列出目錄，並以目前目錄內容重算索引。
func (l *Library) List(ctx context.Context, principal protocol.Principal, ownerID, dir string) ([]protocol.FileEntry, error) {
	if err := l.authorize(ctx, principal, ownerID, dir); err != nil {
		return nil, err
	}
	home, err := l.homeForUser(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	layout, err := openHome(home)
	if err != nil {
		return nil, err
	}
	defer layout.close()

	target, err := normalizeLogical(dir)
	if err != nil {
		return nil, err
	}
	info, err := layout.fsRoot.Lstat(filepath.FromSlash(target.rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("files: 讀取目錄 %q: %w", dir, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %q 不是目錄", ErrInvalidPath, dir)
	}

	entries, err := os.ReadDir(filepath.Join(home, filepath.FromSlash(target.rel)))
	if err != nil {
		return nil, fmt.Errorf("files: 列出 %q: %w", dir, err)
	}
	result := make([]protocol.FileEntry, 0, len(entries))
	for _, entry := range entries {
		logicalPath := path.Join(target.rel, entry.Name())
		if !regularNonSymlink(entry.Type()) && !entry.IsDir() {
			continue
		}
		if entry.IsDir() {
			if err := l.refreshDirIndex(ctx, ownerID, logicalPath, layout); err != nil {
				return nil, err
			}
			continue
		}
		item, err := l.indexFile(ctx, ownerID, logicalPath, layout)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

// Open 以 os.Root 的相對描述開檔，避免 EvalSymlinks 與 Open 之間被替換。
func (l *Library) Open(ctx context.Context, principal protocol.Principal, ownerID, logical string) (io.ReadCloser, error) {
	if err := l.authorize(ctx, principal, ownerID, logical); err != nil {
		return nil, err
	}
	home, err := l.homeForUser(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	layout, err := openHome(home)
	if err != nil {
		return nil, err
	}
	file, _, err := layout.openFile(logical)
	if errors.Is(err, os.ErrNotExist) {
		layout.close()
		return nil, ErrNotFound
	}
	if err != nil {
		layout.close()
		return nil, err
	}
	return &rootFile{File: file, layout: layout}, nil
}

// Upload 寫入單檔；workspace 完成後建立完整 frozen version。
func (l *Library) Upload(ctx context.Context, principal protocol.Principal, dest string, reader io.Reader, size int64) (protocol.FileEntry, error) {
	if path.Clean(dest) == "workspace/manifest.json" {
		return protocol.FileEntry{}, fmt.Errorf("%w: manifest.json 為版本保留名稱", ErrInvalidPath)
	}
	if size < 0 || size > maxUploadSize {
		return protocol.FileEntry{}, fmt.Errorf("%w: 檔案大小超過 100MB", ErrInvalidPath)
	}
	if err := l.authorize(ctx, principal, principal.UserID, dest); err != nil {
		return protocol.FileEntry{}, err
	}
	home, err := l.homeForUser(ctx, principal.UserID)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	layout, err := openHome(home)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	defer layout.close()

	file, area, err := layout.openWrite(dest)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(file, hasher), io.LimitReader(reader, maxUploadSize+1))
	closeErr := file.Close()
	if copyErr != nil {
		return protocol.FileEntry{}, fmt.Errorf("files: 寫入 %q: %w", dest, copyErr)
	}
	if closeErr != nil {
		return protocol.FileEntry{}, fmt.Errorf("files: 關閉 %q: %w", dest, closeErr)
	}
	if written != size || written > maxUploadSize {
		return protocol.FileEntry{}, fmt.Errorf("%w: 檔案大小不符", ErrInvalidPath)
	}

	entry, err := l.indexFile(ctx, principal.UserID, dest, layout)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	if area == "workspace" {
		version, err := l.freeze(ctx, layout, principal.UserID, "workspace", &entry)
		if err != nil {
			return protocol.FileEntry{}, err
		}
		entry.WorkspaceVersion = version.Version
	}
	return entry, nil
}

// ReadBotFile 只讀取 bot 的三個固定檔案。
func (l *Library) ReadBotFile(ctx context.Context, ownerID, botID, name string) ([]byte, error) {
	if !botFileNames[name] {
		return nil, fmt.Errorf("%w: 不允許讀取 %q", ErrInvalidPath, name)
	}
	if ownerID == "" || botID == "" || strings.Contains(botID, "/") || strings.Contains(botID, "\\") {
		return nil, ErrInvalidPath
	}
	home, err := l.homeForUser(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	layout, err := openHome(home)
	if err != nil {
		return nil, err
	}
	defer layout.close()
	rel := path.Join("bots", botID, name)
	data, err := layout.fsRoot.ReadFile(filepath.FromSlash(rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("files: 讀取 bot 檔案: %w", err)
	}
	return data, nil
}

// EnsureBotFiles 建立 bot 目錄與兩個預設檔案；既有內容一律保留。
func (l *Library) EnsureBotFiles(ctx context.Context, ownerID, botID string) error {
	if ownerID == "" || botID == "" || strings.Contains(botID, "/") || strings.Contains(botID, "\\") {
		return ErrInvalidPath
	}
	home, err := l.homeForUser(ctx, ownerID)
	if err != nil {
		return err
	}
	layout, err := openHome(home)
	if err != nil {
		return err
	}
	defer layout.close()
	dir := filepath.Join("bots", botID)
	if err := layout.ensureDir(dir); err != nil {
		return err
	}
	for _, name := range []string{"persona.md", "memory.md"} {
		if err := layout.ensureBotFile(filepath.Join(dir, name), defaultBotFile(name)); err != nil {
			return err
		}
	}
	return nil
}

func defaultBotFile(name string) []byte {
	if name == "persona.md" {
		return []byte("# persona\n你是 Alca 平台上的主 bot，請用繁體中文與擁有者協作。\n")
	}
	return []byte("")
}

func (l *Library) homeForUser(ctx context.Context, userID string) (string, error) {
	user, err := l.users.GetUser(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("files: 查詢使用者: %w", err)
	}
	if user.Name == "" {
		return "", fmt.Errorf("%w: 使用者沒有帳號名稱", ErrInvalidPath)
	}
	return homeRoot(l.root, user.Name)
}

func (l *Library) authorize(ctx context.Context, principal protocol.Principal, ownerID, logical string) error {
	if _, err := normalizeLogical(logical); err != nil {
		return err
	}
	if principal.UserID == ownerID {
		return nil
	}
	if l.auth == nil {
		return ErrNotFound
	}
	allowed, _ := l.auth.CanRead(ctx, principal, ownerID, logical)
	if !allowed {
		return ErrNotFound
	}
	return nil
}

func (l *Library) indexFile(ctx context.Context, ownerID, logical string, layout *homeLayout) (protocol.FileEntry, error) {
	rel := filepath.FromSlash(logical)
	info, err := layout.fsRoot.Lstat(rel)
	if err != nil {
		return protocol.FileEntry{}, fmt.Errorf("files: 索引 %q: %w", logical, err)
	}
	target, err := normalizeLogical(logical)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	if !regularNonSymlink(info.Mode()) {
		return protocol.FileEntry{}, fmt.Errorf("%w: %q 不是普通檔案", ErrInvalidPath, logical)
	}
	file, err := layout.fsRoot.Open(rel)
	if err != nil {
		return protocol.FileEntry{}, fmt.Errorf("files: 讀取 %q: %w", logical, err)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		_ = file.Close()
		return protocol.FileEntry{}, fmt.Errorf("files: 雜湊 %q: %w", logical, err)
	}
	if err := file.Close(); err != nil {
		return protocol.FileEntry{}, fmt.Errorf("files: 關閉 %q: %w", logical, err)
	}

	entry := protocol.FileEntry{
		Path:   logical,
		Name:   path.Base(logical),
		Area:   target.area,
		SHA256: hex.EncodeToString(hasher.Sum(nil)),
		Size:   info.Size(),
		MTime:  info.ModTime().UTC(),
	}
	if err := l.writeIndex(ctx, ownerID, entry, target.area); err != nil {
		return protocol.FileEntry{}, err
	}
	return entry, nil
}

func (l *Library) writeIndex(ctx context.Context, ownerID string, entry protocol.FileEntry, area string) error {
	return l.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO files_file_index(user_id, path, size, mtime, sha256, area, indexed_at)
			VALUES(?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(user_id, path) DO UPDATE SET
				size = excluded.size, mtime = excluded.mtime, sha256 = excluded.sha256,
				area = excluded.area, indexed_at = excluded.indexed_at`,
			ownerID, entry.Path, entry.Size, entry.MTime.UTC().Format(time.RFC3339), entry.SHA256, area,
			time.Now().UTC().Format(time.RFC3339),
		)
		return err
	})
}

func (l *Library) refreshDirIndex(ctx context.Context, ownerID, dir string, layout *homeLayout) error {
	target, err := normalizeLogical(dir)
	if err != nil {
		return err
	}
	absDir := filepath.Join(layout.home, filepath.FromSlash(target.rel))
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return fmt.Errorf("files: 列出 %q: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if _, err := l.indexFile(ctx, ownerID, path.Join(target.rel, entry.Name()), layout); err != nil {
			return err
		}
	}
	return nil
}

func ensureHomeDir(home, rel string) error {
	target := filepath.Join(home, filepath.FromSlash(rel))
	info, err := os.Lstat(target)
	switch {
	case err == nil:
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q 不是目錄", ErrInvalidPath, rel)
		}
		return nil
	case errors.Is(err, os.ErrNotExist):
		return os.MkdirAll(target, dirPerm)
	default:
		return fmt.Errorf("files: 檢查 %q: %w", rel, err)
	}
}

type rootFile struct {
	*os.File
	layout *homeLayout
}

func (f *rootFile) Close() error {
	err := f.File.Close()
	layoutErr := f.layout.close()
	if err != nil {
		return err
	}
	return layoutErr
}

func decodePayload(raw []byte, target any) error {
	if len(raw) == 0 {
		return errors.New("空的事件 payload")
	}
	return jsonUnmarshal(raw, target)
}

func jsonUnmarshal(raw []byte, target any) error {
	return json.Unmarshal(raw, target)
}
