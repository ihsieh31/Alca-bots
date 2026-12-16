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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema/002_delivery.sql
var deliverySchemaFS embed.FS

const (
	deliveryStagingDir   = ".alca/delivery-staging"
	deliveryTmpDir       = ".alca/delivery-tmp"
	deliveryDirPerm      = 0o700
	deliveryReadOnlyFile = 0o444
	deliveryReadOnlyDir  = 0o555
)

// StagedDelivery 是尚未公開的交付，供 Sharing 重啟時補做公開或清理。
type StagedDelivery struct {
	RequestID  string
	FromUserID string
	ToUserID   string
}

// Deliveries 負責跨人檔案交付的暫存、公開、讀取與清理。
type Deliveries struct {
	db       *store.DB
	library  *Library
	fs       host.FS
	accounts host.Accounts
	events   *bus.Client
	mu       sync.Mutex
}

// MigrationsDelivery 回傳交付表的遷移集合。
func MigrationsDelivery() store.MigrationSet {
	return store.MigrationSet{Module: "files", Layer: 2, FS: deliverySchemaFS}
}

// NewDeliveries 建立 Deliveries。
func NewDeliveries(db *store.DB, library *Library, fs host.FS, accounts host.Accounts, events *bus.Client) *Deliveries {
	if fs == nil {
		fs = host.NewFS()
	}
	return &Deliveries{db: db, library: library, fs: fs, accounts: accounts, events: events}
}

type deliveryStageRow struct {
	RequestID     string
	FromUserID    string
	ToUserID      string
	SelectionHash string
	FilesJSON     string
	State         string
	CreatedAt     string
}

type deliverySource struct {
	logical     string
	hostPath    string
	displayName string
}

// StageDelivery 把來源使用者的 library 檔案複製到收件者家目錄的隱藏暫存區。
// 同一 requestID 與相同選取內容重送時回傳同一份 manifest；不同選取內容回衝突。
func (d *Deliveries) StageDelivery(ctx context.Context, fromUser, toUser, requestID string, paths []string) ([]protocol.FileHash, error) {
	if err := validateDeliveryToken(fromUser, "from_user"); err != nil {
		return nil, err
	}
	if err := validateDeliveryToken(toUser, "to_user"); err != nil {
		return nil, err
	}
	if err := validateDeliveryToken(requestID, "request_id"); err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%w: 沒有選取檔案", ErrInvalidPath)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	normalized, selectionHash, err := normalizeSelection(paths)
	if err != nil {
		return nil, err
	}

	row, err := d.stageByRequest(ctx, requestID)
	if err == nil {
		if row.FromUserID != fromUser || row.ToUserID != toUser || row.SelectionHash != selectionHash {
			return nil, fmt.Errorf("%w: 相同請求的選取內容不同", ErrConflict)
		}
		files, err := decodeFileHashes(row.FilesJSON)
		if err != nil {
			return nil, err
		}
		home, err := d.library.homeForUser(ctx, toUser)
		if err != nil {
			return nil, err
		}
		layout, err := openHome(home)
		if err != nil {
			return nil, err
		}
		defer layout.close()

		if row.State == "published" {
			publishedRel := filepath.FromSlash(publishedRelPath(row.FromUserID, requestID))
			if err := checkNoSymlinkPath(layout, publishedRel, true); err != nil {
				return nil, err
			}
			if err := verifyDeliveryDir(layout, publishedRel, files); err != nil {
				return nil, err
			}
			return files, nil
		}
		stagingRel := filepath.FromSlash(stagingRelPath(requestID))
		if err := checkNoSymlinkPath(layout, stagingRel, true); err != nil {
			return nil, err
		}
		if _, err := layout.fsRoot.Lstat(stagingRel); err == nil {
			if err := verifyDeliveryDir(layout, stagingRel, files); err != nil {
				return nil, err
			}
			return files, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("files: 檢查暫存交付: %w", err)
		}
		// 公開的 rename 已完成但 DB 尚未更新時，仍視為同一份暫存。
		publishedRel := filepath.FromSlash(publishedRelPath(row.FromUserID, requestID))
		if err := checkNoSymlinkPath(layout, publishedRel, true); err != nil {
			return nil, err
		}
		if _, err := layout.fsRoot.Lstat(publishedRel); err == nil {
			if err := verifyDeliveryDir(layout, publishedRel, files); err != nil {
				return nil, err
			}
			return files, nil
		}
		return nil, fmt.Errorf("%w: 暫存交付檔案遺失", ErrConflict)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	sources, err := d.resolveSources(ctx, fromUser, normalized)
	if err != nil {
		return nil, err
	}

	home, err := d.library.homeForUser(ctx, toUser)
	if err != nil {
		return nil, err
	}
	layout, err := openHome(home)
	if err != nil {
		return nil, err
	}
	defer layout.close()

	publishedRel := filepath.FromSlash(publishedRelPath(fromUser, requestID))
	if err := checkNoSymlinkPath(layout, publishedRel, true); err != nil {
		return nil, err
	}
	if _, err := layout.fsRoot.Lstat(publishedRel); err == nil {
		return nil, fmt.Errorf("%w: 交付目錄已存在", ErrConflict)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("files: 檢查交付目錄: %w", err)
	}

	if err := checkNoSymlinkPath(layout, filepath.FromSlash(deliveryStagingDir), true); err != nil {
		return nil, err
	}
	if err := layout.ensureDir(filepath.FromSlash(deliveryStagingDir)); err != nil {
		return nil, err
	}
	suffix, err := protocol.NewID("tmp")
	if err != nil {
		return nil, fmt.Errorf("files: 產生暫存目錄名稱: %w", err)
	}
	tmpRel := filepath.Join(filepath.FromSlash(deliveryStagingDir), requestID+".tmp-"+suffix)
	if err := layout.fsRoot.Mkdir(tmpRel, deliveryDirPerm); err != nil {
		return nil, fmt.Errorf("files: 建立暫存目錄: %w", err)
	}
	tmpAbs := filepath.Join(home, tmpRel)
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = layout.fsRoot.RemoveAll(tmpRel)
		}
	}()

	for _, source := range sources {
		if err := d.fs.Clone(ctx, source.hostPath, filepath.Join(tmpAbs, source.displayName)); err != nil {
			return nil, fmt.Errorf("files: 複製交付檔案: %w", err)
		}
	}

	files := make([]protocol.FileHash, 0, len(sources))
	for _, source := range sources {
		clonedPath := filepath.Join(tmpAbs, source.displayName)
		info, err := os.Lstat(clonedPath)
		if err != nil {
			return nil, fmt.Errorf("files: 檢查暫存檔案: %w", err)
		}
		if !regularNonSymlink(info.Mode()) {
			return nil, fmt.Errorf("%w: 暫存檔案不是普通檔案", ErrInvalidPath)
		}
		sum, size, err := hashFile(clonedPath)
		if err != nil {
			return nil, err
		}
		files = append(files, protocol.FileHash{Name: source.displayName, SHA256: sum, Size: size})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	finalStagingRel := filepath.FromSlash(stagingRelPath(requestID))
	if err := layout.fsRoot.RemoveAll(finalStagingRel); err != nil {
		return nil, fmt.Errorf("files: 清除孤兒暫存: %w", err)
	}
	if err := layout.fsRoot.Rename(tmpRel, finalStagingRel); err != nil {
		return nil, fmt.Errorf("files: 放置暫存交付: %w", err)
	}
	cleanupTmp = false
	cleanupFinal := true
	defer func() {
		if cleanupFinal {
			_ = layout.fsRoot.RemoveAll(finalStagingRel)
		}
	}()

	filesJSON, err := json.Marshal(files)
	if err != nil {
		return nil, fmt.Errorf("files: 序列化交付 manifest: %w", err)
	}
	createdAt := time.Now().UTC().Format(time.RFC3339)
	if err := d.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO files_delivery_stages(request_id, from_user_id, to_user_id, selection_hash, files_json, state, created_at)
			VALUES(?, ?, ?, ?, ?, 'staged', ?)`,
			requestID, fromUser, toUser, selectionHash, string(filesJSON), createdAt,
		)
		return err
	}); err != nil {
		return nil, fmt.Errorf("files: 記錄暫存交付: %w", err)
	}
	cleanupFinal = false
	return files, nil
}

// PublishDelivery 把已暫存的交付原子 rename 到收件者的 inbox，設為唯讀並記錄為已公開。
// rename 成功但狀態尚未更新時重試仍可完成。
func (d *Deliveries) PublishDelivery(ctx context.Context, toUser, requestID string) error {
	if err := validateDeliveryToken(toUser, "to_user"); err != nil {
		return err
	}
	if err := validateDeliveryToken(requestID, "request_id"); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	row, err := d.stageForUser(ctx, toUser, requestID)
	if err != nil {
		return err
	}
	files, err := decodeFileHashes(row.FilesJSON)
	if err != nil {
		return err
	}
	home, err := d.library.homeForUser(ctx, toUser)
	if err != nil {
		return err
	}
	layout, err := openHome(home)
	if err != nil {
		return err
	}
	defer layout.close()

	stagingRel := filepath.FromSlash(stagingRelPath(requestID))
	publishedRel := filepath.FromSlash(publishedRelPath(row.FromUserID, requestID))
	if err := checkNoSymlinkPath(layout, stagingRel, true); err != nil {
		return err
	}
	if err := checkNoSymlinkPath(layout, publishedRel, true); err != nil {
		return err
	}

	_, stagingErr := layout.fsRoot.Lstat(stagingRel)
	stagingExists := stagingErr == nil
	if stagingErr != nil && !errors.Is(stagingErr, os.ErrNotExist) {
		return fmt.Errorf("files: 檢查暫存交付: %w", stagingErr)
	}
	_, publishedErr := layout.fsRoot.Lstat(publishedRel)
	publishedExists := publishedErr == nil
	if publishedErr != nil && !errors.Is(publishedErr, os.ErrNotExist) {
		return fmt.Errorf("files: 檢查交付目錄: %w", publishedErr)
	}

	switch {
	case publishedExists:
		if err := verifyDeliveryDir(layout, publishedRel, files); err != nil {
			return err
		}
		if stagingExists {
			if err := layout.fsRoot.RemoveAll(stagingRel); err != nil {
				return fmt.Errorf("files: 清除重複暫存: %w", err)
			}
		}
	case stagingExists:
		if err := verifyDeliveryDir(layout, stagingRel, files); err != nil {
			return err
		}
		if err := checkNoSymlinkPath(layout, filepath.Join("inbox", row.FromUserID), true); err != nil {
			return err
		}
		if err := layout.ensureDir(filepath.Join("inbox", row.FromUserID)); err != nil {
			return err
		}
		if err := layout.fsRoot.Rename(stagingRel, publishedRel); err != nil {
			return fmt.Errorf("files: 公開交付: %w", err)
		}
	default:
		return fmt.Errorf("%w: 交付檔案不存在", ErrNotFound)
	}

	if err := setDeliveryReadOnly(layout, publishedRel, files); err != nil {
		return err
	}
	if err := d.applyDeliveryACL(ctx, toUser, row.FromUserID, home, publishedRel, files); err != nil {
		return err
	}

	if row.State != "published" {
		if err := d.db.Write(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `
				UPDATE files_delivery_stages SET state = 'published'
				WHERE request_id = ? AND to_user_id = ? AND state = 'staged'`,
				requestID, toUser)
			if err != nil {
				return err
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if affected == 0 {
				var state string
				err := tx.QueryRowContext(ctx, `
					SELECT state FROM files_delivery_stages WHERE request_id = ? AND to_user_id = ?`,
					requestID, toUser).Scan(&state)
				if errors.Is(err, sql.ErrNoRows) {
					return ErrNotFound
				}
				if err != nil {
					return err
				}
				if state != "published" {
					return fmt.Errorf("%w: 交付狀態衝突", ErrConflict)
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("files: 更新交付狀態: %w", err)
		}
	}

	return d.publishDelivered(ctx, row)
}

// DiscardDelivery 清掉尚未公開的暫存交付；已公開的交付不受影響。重複呼叫為無操作。
func (d *Deliveries) DiscardDelivery(ctx context.Context, toUser, requestID string) error {
	if err := validateDeliveryToken(toUser, "to_user"); err != nil {
		return err
	}
	if err := validateDeliveryToken(requestID, "request_id"); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	row, err := d.stageForUser(ctx, toUser, requestID)
	if errors.Is(err, ErrNotFound) {
		return d.removeStagingDir(ctx, toUser, requestID)
	}
	if err != nil {
		return err
	}
	if row.State == "published" {
		return nil
	}
	if err := d.removeStagingDir(ctx, toUser, requestID); err != nil {
		return err
	}
	if err := d.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			DELETE FROM files_delivery_stages
			WHERE request_id = ? AND to_user_id = ? AND state = 'staged'`, requestID, toUser)
		return err
	}); err != nil {
		return fmt.Errorf("files: 清除暫存交付紀錄: %w", err)
	}
	return nil
}

// OpenDelivery 先完整核對 manifest 與內容雜湊，再把可讀的檔案交給呼叫者。
func (d *Deliveries) OpenDelivery(ctx context.Context, toUser, requestID, name, wantSHA256 string) (io.ReadCloser, error) {
	if err := validateDeliveryToken(toUser, "to_user"); err != nil {
		return nil, err
	}
	if err := validateDeliveryToken(requestID, "request_id"); err != nil {
		return nil, err
	}
	if err := validateDisplayName(name); err != nil {
		return nil, err
	}

	row, err := d.stageForUser(ctx, toUser, requestID)
	if err != nil {
		return nil, err
	}
	if row.State != "published" {
		return nil, ErrNotFound
	}
	files, err := decodeFileHashes(row.FilesJSON)
	if err != nil {
		return nil, err
	}
	var target *protocol.FileHash
	for index := range files {
		if files[index].Name == name {
			target = &files[index]
			break
		}
	}
	if target == nil {
		return nil, ErrNotFound
	}
	if wantSHA256 != "" && wantSHA256 != target.SHA256 {
		return nil, fmt.Errorf("%w: 下載雜湊與交付 manifest 不符", ErrConflict)
	}

	home, err := d.library.homeForUser(ctx, toUser)
	if err != nil {
		return nil, err
	}
	layout, err := openHome(home)
	if err != nil {
		return nil, err
	}
	cleanupLayout := true
	defer func() {
		if cleanupLayout {
			_ = layout.close()
		}
	}()

	file, err := openPublishedFile(layout, row.FromUserID, requestID, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if err := checkNoSymlinkPath(layout, filepath.FromSlash(deliveryTmpDir), true); err != nil {
		return nil, err
	}
	if err := layout.ensureDir(filepath.FromSlash(deliveryTmpDir)); err != nil {
		return nil, err
	}
	tmpID, err := protocol.NewID("dlv")
	if err != nil {
		return nil, fmt.Errorf("files: 產生下載暫存檔名稱: %w", err)
	}
	tmpRel := filepath.Join(filepath.FromSlash(deliveryTmpDir), tmpID)
	tmpFile, err := layout.fsRoot.OpenFile(tmpRel, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("files: 建立下載暫存檔: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = layout.fsRoot.Remove(tmpRel)
		}
	}()

	hasher := sha256.New()
	limit := target.Size + 1
	if limit < 1 || limit > int64(maxUploadSize)+1 {
		limit = int64(maxUploadSize) + 1
	}
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(file, limit))
	if copyErr != nil {
		return nil, fmt.Errorf("files: 讀取交付檔案: %w", copyErr)
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if written != target.Size || sum != target.SHA256 {
		return nil, fmt.Errorf("%w: 交付檔案雜湊不符", ErrConflict)
	}
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("files: 重設下載暫存檔: %w", err)
	}
	cleanupTmp = false
	cleanupLayout = false
	return &deliveryReader{File: tmpFile, layout: layout, rel: tmpRel}, nil
}

// Staged 列出所有尚未公開的交付。
func (d *Deliveries) Staged(ctx context.Context) ([]StagedDelivery, error) {
	rows, err := d.db.Read(ctx).QueryContext(ctx, `
		SELECT request_id, from_user_id, to_user_id
		FROM files_delivery_stages
		WHERE state = 'staged'
		ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("files: 查詢暫存交付: %w", err)
	}
	defer rows.Close()
	result := []StagedDelivery{}
	for rows.Next() {
		var item StagedDelivery
		if err := rows.Scan(&item.RequestID, &item.FromUserID, &item.ToUserID); err != nil {
			return nil, fmt.Errorf("files: 讀取暫存交付: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("files: 讀取暫存交付: %w", err)
	}
	return result, nil
}

func normalizeSelection(paths []string) ([]string, string, error) {
	seen := make(map[string]struct{}, len(paths))
	normalized := make([]string, 0, len(paths))
	for _, raw := range paths {
		if raw == "" {
			return nil, "", fmt.Errorf("%w: 路徑不可為空", ErrInvalidPath)
		}
		if strings.ContainsAny(raw, "\x00\r\n") {
			return nil, "", fmt.Errorf("%w: 路徑含不合法字元", ErrInvalidPath)
		}
		target, err := normalizeLogical(raw)
		if err != nil {
			return nil, "", err
		}
		if target.area != "library_private" && target.area != "library_team" {
			return nil, "", fmt.Errorf("%w: 只能選取來源的 library 檔案", ErrInvalidPath)
		}
		if _, ok := seen[target.rel]; ok {
			continue
		}
		seen[target.rel] = struct{}{}
		normalized = append(normalized, target.rel)
	}
	if len(normalized) == 0 {
		return nil, "", fmt.Errorf("%w: 沒有選取檔案", ErrInvalidPath)
	}
	sort.Strings(normalized)
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, "", fmt.Errorf("files: 計算選取指紋: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return normalized, hex.EncodeToString(sum[:]), nil
}

func (d *Deliveries) resolveSources(ctx context.Context, fromUser string, normalized []string) ([]deliverySource, error) {
	names, err := assignDisplayNames(normalized)
	if err != nil {
		return nil, err
	}
	home, err := d.library.homeForUser(ctx, fromUser)
	if err != nil {
		return nil, err
	}
	layout, err := openHome(home)
	if err != nil {
		return nil, err
	}
	defer layout.close()
	sources := make([]deliverySource, 0, len(normalized))
	for index, logical := range normalized {
		hostPath, area, err := d.library.Resolve(ctx, fromUser, logical)
		if err != nil {
			return nil, err
		}
		if area != "library_private" && area != "library_team" {
			return nil, fmt.Errorf("%w: 只能選取來源的 library 檔案", ErrInvalidPath)
		}
		if err := checkNoSymlinkPath(layout, logical, false); err != nil {
			return nil, err
		}
		sources = append(sources, deliverySource{logical: logical, hostPath: hostPath, displayName: names[index]})
	}
	return sources, nil
}

func (d *Deliveries) stageByRequest(ctx context.Context, requestID string) (deliveryStageRow, error) {
	var row deliveryStageRow
	err := d.db.Read(ctx).QueryRowContext(ctx, `
		SELECT request_id, from_user_id, to_user_id, selection_hash, files_json, state, created_at
		FROM files_delivery_stages WHERE request_id = ?`, requestID,
	).Scan(&row.RequestID, &row.FromUserID, &row.ToUserID, &row.SelectionHash, &row.FilesJSON, &row.State, &row.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, fmt.Errorf("files: 查詢交付: %w", err)
	}
	if err := validateDeliveryRow(row); err != nil {
		return row, err
	}
	return row, nil
}

func (d *Deliveries) stageForUser(ctx context.Context, toUser, requestID string) (deliveryStageRow, error) {
	var row deliveryStageRow
	err := d.db.Read(ctx).QueryRowContext(ctx, `
		SELECT request_id, from_user_id, to_user_id, selection_hash, files_json, state, created_at
		FROM files_delivery_stages WHERE request_id = ? AND to_user_id = ?`, requestID, toUser,
	).Scan(&row.RequestID, &row.FromUserID, &row.ToUserID, &row.SelectionHash, &row.FilesJSON, &row.State, &row.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, fmt.Errorf("files: 查詢交付: %w", err)
	}
	if err := validateDeliveryRow(row); err != nil {
		return row, err
	}
	return row, nil
}

func (d *Deliveries) removeStagingDir(ctx context.Context, toUser, requestID string) error {
	home, err := d.library.homeForUser(ctx, toUser)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	layout, err := openHome(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer layout.close()
	if err := checkNoSymlinkPath(layout, stagingRelPath(requestID), true); err != nil {
		return err
	}
	if err := layout.fsRoot.RemoveAll(filepath.FromSlash(stagingRelPath(requestID))); err != nil {
		return fmt.Errorf("files: 清除暫存交付: %w", err)
	}
	return nil
}

func (d *Deliveries) publishDelivered(ctx context.Context, row deliveryStageRow) error {
	if d.events == nil {
		return nil
	}
	payload, err := bus.MarshalPayload(bus.FileDeliveredEvent{
		ToUser:   row.ToUserID,
		FromUser: row.FromUserID,
		Path:     logicalDeliveryPath(row.FromUserID, row.RequestID),
	})
	if err != nil {
		return fmt.Errorf("files: 序列化 file.delivered: %w", err)
	}
	event, err := bus.NewEvent(bus.FileDelivered, []string{row.ToUserID}, payload)
	if err != nil {
		return fmt.Errorf("files: 建立 file.delivered: %w", err)
	}
	if err := d.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("files: 發佈 file.delivered: %w", err)
	}
	return nil
}

func (d *Deliveries) applyDeliveryACL(ctx context.Context, toUser, fromUser, home, publishedRel string, files []protocol.FileHash) error {
	if d.accounts == nil {
		return nil
	}
	user, err := d.library.users.GetUser(ctx, toUser)
	if err != nil {
		return fmt.Errorf("files: 查詢交付收件者: %w", err)
	}
	member := memberUnixName(user)
	if member == "" {
		return fmt.Errorf("%w: 收件者沒有帳號名稱", ErrInvalidPath)
	}
	readOnlyDir := "user:" + member + " allow read,execute,readattr,readextattr,list,search,file_inherit,directory_inherit"
	maintainDir := "user:_alca allow read,write,execute,delete,append,readattr,writeattr,readextattr,writeextattr,list,search,add_file,add_subdirectory,delete_child,file_inherit,directory_inherit"
	readOnlyFile := "user:" + member + " allow read,readattr,readextattr"
	maintainFile := "user:_alca allow read,write,execute,delete,append,readattr,writeattr,readextattr,writeextattr"

	for _, rel := range []string{"inbox", filepath.Join("inbox", fromUser)} {
		abs := filepath.Join(home, rel)
		if _, err := os.Lstat(abs); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("files: 檢查收件匣目錄: %w", err)
		}
		if err := d.accounts.SetACL(ctx, abs, host.ACL{Entries: []string{readOnlyDir, maintainDir}}); err != nil {
			return fmt.Errorf("files: 設定收件匣 ACL: %w", err)
		}
	}
	publishedAbs := filepath.Join(home, publishedRel)
	if err := d.accounts.SetACL(ctx, publishedAbs, host.ACL{Entries: []string{readOnlyDir, maintainDir}}); err != nil {
		return fmt.Errorf("files: 設定交付目錄 ACL: %w", err)
	}
	for _, item := range files {
		if err := d.accounts.SetACL(ctx, filepath.Join(publishedAbs, item.Name), host.ACL{Entries: []string{readOnlyFile, maintainFile}}); err != nil {
			return fmt.Errorf("files: 設定交付檔案 ACL: %w", err)
		}
	}
	return nil
}

func setDeliveryReadOnly(layout *homeLayout, publishedRel string, files []protocol.FileHash) error {
	for _, item := range files {
		rel := filepath.Join(publishedRel, item.Name)
		if err := layout.fsRoot.Chmod(rel, deliveryReadOnlyFile); err != nil {
			return fmt.Errorf("files: 設定交付檔案唯讀: %w", err)
		}
	}
	if err := layout.fsRoot.Chmod(publishedRel, deliveryReadOnlyDir); err != nil {
		return fmt.Errorf("files: 設定交付目錄唯讀: %w", err)
	}
	return nil
}

func openPublishedFile(layout *homeLayout, fromUser, requestID, name string) (*os.File, error) {
	components := []string{
		"inbox",
		filepath.Join("inbox", fromUser),
		filepath.Join("inbox", fromUser, requestID),
	}
	for _, rel := range components {
		info, err := layout.fsRoot.Lstat(rel)
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("files: 檢查交付目錄: %w", err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: 交付目錄不是普通目錄", ErrInvalidPath)
		}
	}
	relFile := filepath.Join("inbox", fromUser, requestID, name)
	info, err := layout.fsRoot.Lstat(relFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("files: 檢查交付檔案: %w", err)
	}
	if !regularNonSymlink(info.Mode()) {
		return nil, fmt.Errorf("%w: 交付檔案不是普通檔案", ErrInvalidPath)
	}
	file, err := layout.fsRoot.Open(relFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("files: 開啟交付檔案: %w", err)
	}
	stat, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("files: 檢查交付檔案: %w", err)
	}
	if !regularNonSymlink(stat.Mode()) || !os.SameFile(info, stat) {
		_ = file.Close()
		return nil, fmt.Errorf("%w: 交付檔案在開啟期間被替換", ErrInvalidPath)
	}
	return file, nil
}

type deliveryReader struct {
	*os.File
	layout *homeLayout
	rel    string
	closed bool
}

func (r *deliveryReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	var closeErr error
	if r.File != nil {
		closeErr = r.File.Close()
	}
	var removeErr error
	if r.layout != nil && r.layout.fsRoot != nil {
		removeErr = r.layout.fsRoot.Remove(r.rel)
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
	}
	var layoutErr error
	if r.layout != nil {
		layoutErr = r.layout.close()
	}
	if err := errors.Join(closeErr, removeErr, layoutErr); err != nil {
		return fmt.Errorf("files: 關閉下載檔案: %w", err)
	}
	return nil
}

func verifyDeliveryDir(layout *homeLayout, rel string, files []protocol.FileHash) error {
	if err := checkNoSymlinkPath(layout, rel, true); err != nil {
		return err
	}
	info, err := layout.fsRoot.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("files: 檢查交付目錄: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: 交付目錄不是普通目錄", ErrConflict)
	}
	dir, err := layout.fsRoot.Open(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("files: 開啟交付目錄: %w", err)
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil {
		return fmt.Errorf("files: 讀取交付目錄: %w", readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("files: 關閉交付目錄: %w", closeErr)
	}
	if len(entries) != len(files) {
		return fmt.Errorf("%w: 交付檔案數量不符", ErrConflict)
	}
	want := make(map[string]protocol.FileHash, len(files))
	for _, item := range files {
		want[item.Name] = item
	}
	for _, entry := range entries {
		item, ok := want[entry.Name()]
		if !ok {
			return fmt.Errorf("%w: 交付目錄含未登記檔案", ErrConflict)
		}
		sum, size, err := hashRootFile(layout.fsRoot, filepath.Join(rel, entry.Name()))
		if err != nil {
			return err
		}
		if sum != item.SHA256 || size != item.Size {
			return fmt.Errorf("%w: 交付檔案雜湊不符", ErrConflict)
		}
		delete(want, entry.Name())
	}
	if len(want) != 0 {
		return fmt.Errorf("%w: 交付檔案缺少", ErrConflict)
	}
	return nil
}

func hashRootFile(root *os.Root, rel string) (string, int64, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return "", 0, fmt.Errorf("files: 檢查交付檔案: %w", err)
	}
	if !regularNonSymlink(info.Mode()) {
		return "", 0, fmt.Errorf("%w: 交付檔案不是普通檔案", ErrConflict)
	}
	file, err := root.Open(rel)
	if err != nil {
		return "", 0, fmt.Errorf("files: 讀取交付檔案: %w", err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("files: 檢查交付檔案: %w", err)
	}
	if !regularNonSymlink(stat.Mode()) || !os.SameFile(info, stat) {
		return "", 0, fmt.Errorf("%w: 交付檔案在讀取期間被替換", ErrConflict)
	}
	hasher := sha256.New()
	written, err := io.Copy(hasher, file)
	if err != nil {
		return "", 0, fmt.Errorf("files: 讀取交付檔案: %w", err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), written, nil
}

func decodeFileHashes(raw string) ([]protocol.FileHash, error) {
	var files []protocol.FileHash
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return nil, fmt.Errorf("files: 解析交付 manifest: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%w: 交付 manifest 為空", ErrConflict)
	}
	seen := make(map[string]struct{}, len(files))
	for _, item := range files {
		if err := validateDisplayName(item.Name); err != nil {
			return nil, err
		}
		if len(item.SHA256) != 64 || item.Size < 0 {
			return nil, fmt.Errorf("%w: 交付 manifest 不完整", ErrConflict)
		}
		if _, ok := seen[item.Name]; ok {
			return nil, fmt.Errorf("%w: 交付 manifest 檔名重複", ErrConflict)
		}
		seen[item.Name] = struct{}{}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, nil
}

func assignDisplayNames(logicalPaths []string) ([]string, error) {
	baseCount := make(map[string]int, len(logicalPaths))
	for _, logical := range logicalPaths {
		baseCount[path.Base(logical)]++
	}
	seenBase := make(map[string]int, len(logicalPaths))
	used := make(map[string]struct{}, len(logicalPaths))
	names := make([]string, len(logicalPaths))
	for index, logical := range logicalPaths {
		base := path.Base(logical)
		if err := validateDisplayName(base); err != nil {
			return nil, err
		}
		candidate := base
		if baseCount[base] > 1 {
			seenBase[base]++
			candidate = fmt.Sprintf("%d-%s", seenBase[base], base)
		}
		if _, exists := used[candidate]; exists {
			candidate = fmt.Sprintf("%d-%s", index+1, candidate)
			for suffix := 2; ; suffix++ {
				if _, exists := used[candidate]; !exists {
					break
				}
				candidate = fmt.Sprintf("%d-%d-%s", index+1, suffix, base)
			}
		}
		if err := validateDisplayName(candidate); err != nil {
			return nil, err
		}
		used[candidate] = struct{}{}
		names[index] = candidate
	}
	return names, nil
}

var reservedDisplayNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

func validateDisplayName(name string) error {
	if name == "" || len(name) > 255 {
		return fmt.Errorf("%w: 檔名不合法", ErrInvalidPath)
	}
	if name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return fmt.Errorf("%w: 檔名不可為隱藏檔或保留名", ErrInvalidPath)
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: 檔名含不合法字元", ErrInvalidPath)
		}
	}
	if strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return fmt.Errorf("%w: 檔名不可尾隨空白或句點", ErrInvalidPath)
	}
	stem := name
	if index := strings.IndexByte(stem, '.'); index >= 0 {
		stem = stem[:index]
	}
	if _, reserved := reservedDisplayNames[strings.ToUpper(stem)]; reserved {
		return fmt.Errorf("%w: 檔名為系統保留名", ErrInvalidPath)
	}
	return nil
}

func validateDeliveryToken(value, field string) error {
	if value == "" || len(value) > 128 {
		return fmt.Errorf("%w: %s 不合法", ErrInvalidPath, field)
	}
	if value == "." || value == ".." || strings.HasPrefix(value, ".") {
		return fmt.Errorf("%w: %s 不合法", ErrInvalidPath, field)
	}
	for _, r := range value {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: %s 不合法", ErrInvalidPath, field)
		}
	}
	return nil
}

func validateDeliveryRow(row deliveryStageRow) error {
	if err := validateDeliveryToken(row.RequestID, "request_id"); err != nil {
		return err
	}
	if err := validateDeliveryToken(row.FromUserID, "from_user"); err != nil {
		return err
	}
	if err := validateDeliveryToken(row.ToUserID, "to_user"); err != nil {
		return err
	}
	if row.State != "staged" && row.State != "published" {
		return fmt.Errorf("%w: 交付狀態不合法", ErrConflict)
	}
	return nil
}

func checkNoSymlinkPath(layout *homeLayout, rel string, wantDir bool) error {
	cleaned := filepath.Clean(rel)
	if cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: 路徑不合法", ErrInvalidPath)
	}
	parts := strings.Split(filepath.ToSlash(cleaned), "/")
	current := ""
	for index, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return fmt.Errorf("%w: 路徑不合法", ErrInvalidPath)
		}
		current = filepath.Join(current, part)
		info, err := layout.fsRoot.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("files: 檢查路徑 %q: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q 不可為 symlink", ErrInvalidPath, current)
		}
		last := index == len(parts)-1
		if last {
			if wantDir {
				if !info.IsDir() {
					return fmt.Errorf("%w: %q 不是目錄", ErrInvalidPath, current)
				}
			} else if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: %q 不是普通檔案", ErrInvalidPath, current)
			}
		} else if !info.IsDir() {
			return fmt.Errorf("%w: %q 不是目錄", ErrInvalidPath, current)
		}
	}
	return nil
}

func memberUnixName(user protocol.User) string {
	name := user.UnixUser
	if name == "" {
		name = user.Name
	}
	if name == "" {
		return ""
	}
	if strings.HasPrefix(name, "alca-") {
		return name
	}
	return "alca-" + name
}

func stagingRelPath(requestID string) string {
	return filepath.Join(filepath.FromSlash(deliveryStagingDir), requestID)
}

func publishedRelPath(fromUser, requestID string) string {
	return filepath.Join("inbox", fromUser, requestID)
}

func logicalDeliveryPath(fromUser, requestID string) string {
	return path.Join("inbox", fromUser, requestID)
}
