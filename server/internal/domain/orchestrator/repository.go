// Package orchestrator 管理 run、觸發游標、attempt、輸入快照與收尾競爭。
package orchestrator

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schemaFS embed.FS

const (
	triggerKindMessage = "message"
	modeNormal         = "normal"
	attemptStateQueued = "queued"
	winnerCancel       = "cancel"
	winnerFinal        = "final"
	timeLayout         = time.RFC3339
)

// Migrations 回傳 orchestrator 模組自己的遷移集合。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "orchestrator", Layer: 6, FS: schemaFS}
}

// Trigger 是一則訊息觸發的 run 清單；Seq 是該訊息在房間中的序號。
type Trigger struct {
	OwnerUserID string
	RoomID      string
	MessageID   string
	Seq         int64
	BotIDs      []string
}

// Attempt 是一次嘗試的摘要；M1 只允許派給 run 擁有者自己的 worker。
type Attempt struct {
	ID             string
	OwnerUserID    string
	RunID          string
	WorkerMemberID string
	State          string
	ResumeKey      string
	N              int
}

// Finalization 是已承諾的最終回覆意圖；先持久化，再寫入房間。
type Finalization struct {
	OwnerUserID string
	RunID       string
	RoomID      string
	BotID       string
	Text        string
}

var (
	// ErrNotFound 表示資源不存在或呼叫者無權讀取（跨擁有者一律回此錯誤）。
	ErrNotFound = &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	// ErrInvalidRequest 表示請求欄位不合法。
	ErrInvalidRequest = &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_request"}
	// ErrConflict 表示狀態或請求鍵與目前資料衝突。
	ErrConflict = &protocol.Error{Code: "conflict", MessageKey: "errors.conflict"}
	// ErrNotAvailable 表示 M1 尚未啟用的能力。
	ErrNotAvailable = &protocol.Error{Code: "not_available", MessageKey: "errors.not_available"}
)

// Repository 是 orchestrator 自己的持久化狀態；所有寫入都經 store.DB.Write。
type Repository struct {
	db *store.DB
}

// NewRepository 建立 orchestrator 儲存庫。
func NewRepository(db *store.DB) *Repository {
	return &Repository{db: db}
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const runSelectColumns = `id, owner_user_id, bot_id, room_id, trigger_ref,
	COALESCE(input_snapshot_id, ''), COALESCE(current_attempt_id, ''),
	COALESCE(final_message_id, ''), error_code, trigger_seq, state`

func nowText() string {
	return time.Now().UTC().Truncate(time.Second).Format(timeLayout)
}

func scanRun(scanner interface{ Scan(...any) error }) (protocol.Run, error) {
	var run protocol.Run
	var state string
	if err := scanner.Scan(
		&run.ID,
		&run.OwnerUserID,
		&run.BotID,
		&run.RoomID,
		&run.TriggerMessageID,
		&run.InputSnapshotID,
		&run.CurrentAttemptID,
		&run.FinalMessageID,
		&run.ErrorCode,
		&run.TriggerSeq,
		&state,
	); err != nil {
		return protocol.Run{}, err
	}
	run.State = protocol.RunState(state)
	run.ResumeAvailable = run.State == protocol.RunInterrupted && run.InputSnapshotID != ""
	return run, nil
}

func (r *Repository) queryRuns(ctx context.Context, query string, args ...any) ([]protocol.Run, error) {
	rows, err := r.db.Read(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("orchestrator: 查詢 run: %w", err)
	}
	defer rows.Close()
	runs := []protocol.Run{}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("orchestrator: 掃描 run: %w", err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orchestrator: 讀取 run: %w", err)
	}
	return runs, nil
}

// Cursor 回傳指定擁有者房間已處理到的訊息序號；尚無游標時為 0。
func (r *Repository) Cursor(ctx context.Context, ownerID, roomID string) (int64, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" {
		return 0, fmt.Errorf("%w: 缺少擁有者或房間", ErrInvalidRequest)
	}
	var lastSeq int64
	err := r.db.Read(ctx).QueryRowContext(ctx,
		`SELECT last_seq FROM orchestrator_room_cursors WHERE owner_user_id = ? AND room_id = ?`,
		ownerID, roomID,
	).Scan(&lastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("orchestrator: 查詢房間游標: %w", err)
	}
	return lastSeq, nil
}

// RecordTrigger 在同一交易建立缺少的 bot run 並推進房間游標；重送只回原 run。
func (r *Repository) RecordTrigger(ctx context.Context, t Trigger) ([]protocol.Run, error) {
	if strings.TrimSpace(t.OwnerUserID) == "" || strings.TrimSpace(t.RoomID) == "" || strings.TrimSpace(t.MessageID) == "" || t.Seq <= 0 {
		return nil, fmt.Errorf("%w: 觸發必要欄位不完整", ErrInvalidRequest)
	}
	botIDs := make([]string, 0, len(t.BotIDs))
	seen := make(map[string]bool, len(t.BotIDs))
	for _, botID := range t.BotIDs {
		if strings.TrimSpace(botID) == "" {
			return nil, fmt.Errorf("%w: bot 識別碼不可為空", ErrInvalidRequest)
		}
		if seen[botID] {
			continue
		}
		seen[botID] = true
		botIDs = append(botIDs, botID)
	}

	now := nowText()
	runs := make([]protocol.Run, 0, len(botIDs))
	err := r.db.Write(ctx, func(tx *sql.Tx) error {
		var lastSeq int64
		err := tx.QueryRowContext(ctx,
			`SELECT last_seq FROM orchestrator_room_cursors WHERE owner_user_id = ? AND room_id = ?`,
			t.OwnerUserID, t.RoomID,
		).Scan(&lastSeq)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			lastSeq = 0
		case err != nil:
			return fmt.Errorf("orchestrator: 查詢房間游標: %w", err)
		}
		if t.Seq > lastSeq+1 {
			return fmt.Errorf("%w: 觸發序號不可跳過", ErrConflict)
		}

		for _, botID := range botIDs {
			existing, err := scanRun(tx.QueryRowContext(ctx,
				`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE trigger_ref = ? AND bot_id = ?`,
				t.MessageID, botID,
			))
			switch {
			case err == nil:
				if existing.OwnerUserID != t.OwnerUserID || existing.RoomID != t.RoomID || existing.TriggerSeq != t.Seq {
					return fmt.Errorf("%w: 觸發識別碼已被其他內容使用", ErrConflict)
				}
				runs = append(runs, existing)
				continue
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("orchestrator: 查詢既有 run: %w", err)
			}
			id, err := protocol.NewID("run")
			if err != nil {
				return fmt.Errorf("orchestrator: 產生 run 識別碼: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO orchestrator_runs(
				id, owner_user_id, bot_id, room_id, trigger_kind, trigger_ref, trigger_seq,
				mode, state, queued_at, error_code
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
				id, t.OwnerUserID, botID, t.RoomID, triggerKindMessage, t.MessageID, t.Seq,
				modeNormal, string(protocol.RunQueued), now,
			); err != nil {
				return fmt.Errorf("orchestrator: 寫入 run: %w", err)
			}
			runs = append(runs, protocol.Run{
				ID:               id,
				OwnerUserID:      t.OwnerUserID,
				BotID:            botID,
				RoomID:           t.RoomID,
				TriggerMessageID: t.MessageID,
				TriggerSeq:       t.Seq,
				State:            protocol.RunQueued,
			})
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO orchestrator_room_cursors(owner_user_id, room_id, last_seq)
			VALUES(?, ?, ?)
			ON CONFLICT(owner_user_id, room_id) DO UPDATE SET last_seq = MAX(last_seq, excluded.last_seq)`,
			t.OwnerUserID, t.RoomID, t.Seq,
		); err != nil {
			return fmt.Errorf("orchestrator: 更新房間游標: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// Queued 回傳所有等待執行的 run，依排入時間與序號排序。
func (r *Repository) Queued(ctx context.Context) ([]protocol.Run, error) {
	return r.queryRuns(ctx,
		`SELECT `+runSelectColumns+` FROM orchestrator_runs
		 WHERE state = ? ORDER BY queued_at ASC, trigger_seq ASC, id ASC`,
		string(protocol.RunQueued))
}

// Unfinished 回傳尚未終結的 run，以及已承諾最終回覆但尚未補完的 run。
func (r *Repository) Unfinished(ctx context.Context) ([]protocol.Run, error) {
	return r.queryRuns(ctx,
		`SELECT `+runSelectColumns+` FROM orchestrator_runs
		 WHERE state IN ('queued','starting','running','waiting_approval','parked')
		    OR (winner = 'final' AND (final_message_id IS NULL OR final_message_id = ''))
		 ORDER BY queued_at ASC, trigger_seq ASC, id ASC`)
}

// Get 依擁有者查詢單一 run；別人的 run 與不存在相同。
func (r *Repository) Get(ctx context.Context, ownerID, runID string) (protocol.Run, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" {
		return protocol.Run{}, ErrNotFound
	}
	run, err := scanRun(r.db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
		ownerID, runID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Run{}, ErrNotFound
	}
	if err != nil {
		return protocol.Run{}, fmt.Errorf("orchestrator: 查詢 run: %w", err)
	}
	return run, nil
}

// ListRuns 回傳擁有者在指定房間的 run，依觸發序號排序。
func (r *Repository) ListRuns(ctx context.Context, ownerID, roomID string) ([]protocol.Run, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" {
		return []protocol.Run{}, nil
	}
	return r.queryRuns(ctx,
		`SELECT `+runSelectColumns+` FROM orchestrator_runs
		 WHERE owner_user_id = ? AND room_id = ?
		 ORDER BY trigger_seq ASC, queued_at ASC, id ASC`,
		ownerID, roomID)
}

// ActiveRuns 一次查詢回傳指定房間的活動 run；沒有活動 run 的房間不出現在結果中。
// roomIDs 只來自呼叫者已授權的房間，並以擁有者條件限制。
func (r *Repository) ActiveRuns(ctx context.Context, ownerID string, roomIDs []string) (map[string]protocol.RoomActiveRun, error) {
	result := map[string]protocol.RoomActiveRun{}
	if strings.TrimSpace(ownerID) == "" || len(roomIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(roomIDs)+1)
	args = append(args, ownerID)
	placeholders := make([]string, 0, len(roomIDs))
	for _, roomID := range roomIDs {
		if strings.TrimSpace(roomID) == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, roomID)
	}
	if len(placeholders) == 0 {
		return result, nil
	}
	query := `SELECT room_id, id, state FROM orchestrator_runs
		WHERE owner_user_id = ? AND room_id IN (` + strings.Join(placeholders, ",") + `)
		  AND state IN ('queued','starting','running','waiting_approval','parked')
		ORDER BY queued_at ASC, trigger_seq ASC, id ASC`
	rows, err := r.db.Read(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("orchestrator: 批次查詢活動 run: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var roomID, runID, state string
		if err := rows.Scan(&roomID, &runID, &state); err != nil {
			return nil, fmt.Errorf("orchestrator: 讀取活動 run: %w", err)
		}
		if _, exists := result[roomID]; exists {
			continue
		}
		result[roomID] = protocol.RoomActiveRun{ID: runID, Status: protocol.RunState(state)}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orchestrator: 讀取活動 run: %w", err)
	}
	return result, nil
}

type storedSnapshot struct {
	snapshot protocol.Snapshot
	sha256   string
}

func snapshotContentHash(s protocol.Snapshot) (string, error) {
	s.ID = ""
	encoded, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("orchestrator: 序列化輸入快照: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func loadSnapshot(ctx context.Context, q queryRower, ownerID, runID string) (storedSnapshot, bool, error) {
	var id, raw, hash string
	err := q.QueryRowContext(ctx,
		`SELECT id, json, sha256 FROM orchestrator_input_snapshots WHERE owner_user_id = ? AND run_id = ?`,
		ownerID, runID,
	).Scan(&id, &raw, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return storedSnapshot{}, false, nil
	}
	if err != nil {
		return storedSnapshot{}, false, fmt.Errorf("orchestrator: 查詢輸入快照: %w", err)
	}
	var snapshot protocol.Snapshot
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		return storedSnapshot{}, false, fmt.Errorf("orchestrator: 解析輸入快照: %w", err)
	}
	if snapshot.ID == "" {
		snapshot.ID = id
	}
	if snapshot.ID != id || snapshot.OwnerUserID != ownerID || snapshot.RunID != runID {
		return storedSnapshot{}, false, fmt.Errorf("orchestrator: 輸入快照與索引不一致")
	}
	computed, err := snapshotContentHash(snapshot)
	if err != nil {
		return storedSnapshot{}, false, err
	}
	if computed != hash {
		return storedSnapshot{}, false, fmt.Errorf("orchestrator: 輸入快照雜湊不符")
	}
	return storedSnapshot{snapshot: snapshot, sha256: hash}, true, nil
}

// SaveSnapshot 以 CAS 保存不可變的輸入快照；相同內容重送回原快照，不同內容回 conflict。
func (r *Repository) SaveSnapshot(ctx context.Context, s protocol.Snapshot) (protocol.Snapshot, error) {
	if strings.TrimSpace(s.OwnerUserID) == "" || strings.TrimSpace(s.RunID) == "" {
		return protocol.Snapshot{}, fmt.Errorf("%w: 快照缺少擁有者或 run", ErrInvalidRequest)
	}
	contentHash, err := snapshotContentHash(s)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	createdAt := nowText()
	var saved protocol.Snapshot
	err = r.db.Write(ctx, func(tx *sql.Tx) error {
		run, err := scanRun(tx.QueryRowContext(ctx,
			`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			s.OwnerUserID, s.RunID,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}

		existing, found, err := loadSnapshot(ctx, tx, s.OwnerUserID, s.RunID)
		if err != nil {
			return err
		}
		if found {
			if existing.sha256 != contentHash {
				return fmt.Errorf("%w: 輸入快照不可覆寫", ErrConflict)
			}
			if run.InputSnapshotID == "" {
				if _, err := tx.ExecContext(ctx,
					`UPDATE orchestrator_runs SET input_snapshot_id = ? WHERE owner_user_id = ? AND id = ? AND input_snapshot_id IS NULL`,
					existing.snapshot.ID, s.OwnerUserID, s.RunID,
				); err != nil {
					return fmt.Errorf("orchestrator: 更新 run 快照參照: %w", err)
				}
			}
			saved = existing.snapshot
			return nil
		}
		if run.InputSnapshotID != "" {
			return fmt.Errorf("%w: run 已有快照參照", ErrConflict)
		}
		if s.ID == "" {
			s.ID, err = protocol.NewID("snap")
			if err != nil {
				return fmt.Errorf("orchestrator: 產生快照識別碼: %w", err)
			}
		}
		encoded, err := json.Marshal(s)
		if err != nil {
			return fmt.Errorf("orchestrator: 序列化輸入快照: %w", err)
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE orchestrator_runs SET input_snapshot_id = ? WHERE owner_user_id = ? AND id = ? AND input_snapshot_id IS NULL`,
			s.ID, s.OwnerUserID, s.RunID,
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 寫入 run 快照參照: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("orchestrator: 檢查 run 快照 CAS: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: 輸入快照 CAS 失敗", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO orchestrator_input_snapshots(id, owner_user_id, run_id, json, sha256, created_at)
			 VALUES(?, ?, ?, ?, ?, ?)`,
			s.ID, s.OwnerUserID, s.RunID, string(encoded), contentHash, createdAt,
		); err != nil {
			return fmt.Errorf("orchestrator: 寫入輸入快照: %w", err)
		}
		saved = s
		return nil
	})
	if err != nil {
		return protocol.Snapshot{}, err
	}
	return saved, nil
}

// Snapshot 讀取 run 已保存的不可變輸入快照。
func (r *Repository) Snapshot(ctx context.Context, ownerID, runID string) (protocol.Snapshot, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" {
		return protocol.Snapshot{}, ErrNotFound
	}
	stored, found, err := loadSnapshot(ctx, r.db.Read(ctx), ownerID, runID)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	if !found {
		return protocol.Snapshot{}, ErrNotFound
	}
	return stored.snapshot, nil
}

type attemptRecord struct {
	Attempt
	ExpectedAttemptID string
	ResumeHash        string
}

func loadAttemptByResumeKey(ctx context.Context, q queryRower, ownerID, runID, key string) (attemptRecord, bool, error) {
	var record attemptRecord
	err := q.QueryRowContext(ctx,
		`SELECT id, owner_user_id, run_id, n, worker_member_id, state,
		        COALESCE(resume_key, ''), COALESCE(expected_attempt_id, ''), COALESCE(resume_hash, '')
		 FROM orchestrator_run_attempts
		 WHERE owner_user_id = ? AND run_id = ? AND resume_key = ?`,
		ownerID, runID, key,
	).Scan(
		&record.ID,
		&record.OwnerUserID,
		&record.RunID,
		&record.N,
		&record.WorkerMemberID,
		&record.State,
		&record.ResumeKey,
		&record.ExpectedAttemptID,
		&record.ResumeHash,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return attemptRecord{}, false, nil
	}
	if err != nil {
		return attemptRecord{}, false, fmt.Errorf("orchestrator: 查詢續跑 attempt: %w", err)
	}
	return record, true, nil
}

func loadReservedAttempt(ctx context.Context, q queryRower, ownerID, runID string) (Attempt, bool, error) {
	var attempt Attempt
	err := q.QueryRowContext(ctx,
		`SELECT id, owner_user_id, run_id, n, worker_member_id, state, COALESCE(resume_key, '')
		 FROM orchestrator_run_attempts
		 WHERE owner_user_id = ? AND run_id = ? AND state = ? AND started_at IS NULL
		 ORDER BY n DESC LIMIT 1`,
		ownerID, runID, attemptStateQueued,
	).Scan(
		&attempt.ID,
		&attempt.OwnerUserID,
		&attempt.RunID,
		&attempt.N,
		&attempt.WorkerMemberID,
		&attempt.State,
		&attempt.ResumeKey,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, false, nil
	}
	if err != nil {
		return Attempt{}, false, fmt.Errorf("orchestrator: 查詢保留 attempt: %w", err)
	}
	return attempt, true, nil
}

func nextAttemptNumber(ctx context.Context, q queryRower, ownerID, runID string) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(n), 0) + 1 FROM orchestrator_run_attempts WHERE owner_user_id = ? AND run_id = ?`,
		ownerID, runID,
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("orchestrator: 計算 attempt 序號: %w", err)
	}
	return n, nil
}

// BeginAttempt 建立或取回一次嘗試。空意圖用於初次執行並沿用已保留的未啟動
// attempt；續跑意圖以 client key 與內容雜湊去重，成功時把 run 放回 queued。
func (r *Repository) BeginAttempt(ctx context.Context, ownerID, runID string, intent protocol.ResumeIntent) (Attempt, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" {
		return Attempt{}, fmt.Errorf("%w: 缺少擁有者或 run", ErrInvalidRequest)
	}
	resume := intent.ClientID != "" || intent.ExpectedAttemptID != "" || intent.AllowFreshAttempt
	if resume && (strings.TrimSpace(intent.ClientID) == "" || strings.TrimSpace(intent.ExpectedAttemptID) == "") {
		return Attempt{}, fmt.Errorf("%w: 續跑需要請求鍵與期望 attempt", ErrInvalidRequest)
	}
	var resumeHash string
	if resume {
		encoded, err := json.Marshal(struct {
			ClientID          string `json:"client_id"`
			ExpectedAttemptID string `json:"expected_attempt_id"`
			AllowFreshAttempt bool   `json:"allow_fresh_attempt"`
		}{ClientID: intent.ClientID, ExpectedAttemptID: intent.ExpectedAttemptID, AllowFreshAttempt: intent.AllowFreshAttempt})
		if err != nil {
			return Attempt{}, fmt.Errorf("orchestrator: 序列化續跑意圖: %w", err)
		}
		sum := sha256.Sum256(encoded)
		resumeHash = hex.EncodeToString(sum[:])
	}

	var result Attempt
	err := r.db.Write(ctx, func(tx *sql.Tx) error {
		run, err := scanRun(tx.QueryRowContext(ctx,
			`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}

		if resume {
			existing, found, err := loadAttemptByResumeKey(ctx, tx, ownerID, runID, intent.ClientID)
			if err != nil {
				return err
			}
			if found {
				if existing.ExpectedAttemptID != intent.ExpectedAttemptID || existing.ResumeHash != resumeHash {
					return fmt.Errorf("%w: 相同續跑鍵帶有不同內容", ErrConflict)
				}
				result = existing.Attempt
				return nil
			}
			if run.State != protocol.RunInterrupted {
				return fmt.Errorf("%w: 只有 interrupted 的 run 可以續跑", ErrConflict)
			}
			if run.CurrentAttemptID != intent.ExpectedAttemptID {
				return fmt.Errorf("%w: 期望 attempt 不符", ErrConflict)
			}
			var exists int
			err = tx.QueryRowContext(ctx,
				`SELECT 1 FROM orchestrator_run_attempts WHERE owner_user_id = ? AND run_id = ? AND id = ?`,
				ownerID, runID, intent.ExpectedAttemptID,
			).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: 期望 attempt 不存在", ErrConflict)
			}
			if err != nil {
				return fmt.Errorf("orchestrator: 查詢期望 attempt: %w", err)
			}
			n, err := nextAttemptNumber(ctx, tx, ownerID, runID)
			if err != nil {
				return err
			}
			id, err := protocol.NewID("att")
			if err != nil {
				return fmt.Errorf("orchestrator: 產生 attempt 識別碼: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO orchestrator_run_attempts(
				id, owner_user_id, run_id, n, worker_member_id, state,
				resume_key, expected_attempt_id, resume_hash
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, ownerID, runID, n, ownerID, attemptStateQueued,
				intent.ClientID, intent.ExpectedAttemptID, resumeHash,
			); err != nil {
				return fmt.Errorf("orchestrator: 寫入續跑 attempt: %w", err)
			}
			res, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs
				SET state = ?, current_attempt_id = ?, started_at = NULL, ended_at = NULL, error_code = ''
				WHERE owner_user_id = ? AND id = ? AND state = ? AND current_attempt_id = ? AND winner IS NULL`,
				string(protocol.RunQueued), id, ownerID, runID,
				string(protocol.RunInterrupted), intent.ExpectedAttemptID,
			)
			if err != nil {
				return fmt.Errorf("orchestrator: 保留續跑 attempt: %w", err)
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("orchestrator: 檢查續跑 CAS: %w", err)
			}
			if affected != 1 {
				return fmt.Errorf("%w: run 狀態已改變", ErrConflict)
			}
			result = Attempt{
				ID:             id,
				OwnerUserID:    ownerID,
				RunID:          runID,
				WorkerMemberID: ownerID,
				State:          attemptStateQueued,
				ResumeKey:      intent.ClientID,
				N:              n,
			}
			return nil
		}

		if run.State != protocol.RunQueued {
			return fmt.Errorf("%w: run 不在 queued", ErrConflict)
		}
		existing, found, err := loadReservedAttempt(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		if found {
			if run.CurrentAttemptID != existing.ID {
				if _, err := tx.ExecContext(ctx,
					`UPDATE orchestrator_runs SET current_attempt_id = ? WHERE owner_user_id = ? AND id = ?`,
					existing.ID, ownerID, runID,
				); err != nil {
					return fmt.Errorf("orchestrator: 更新目前 attempt: %w", err)
				}
			}
			result = existing
			return nil
		}
		n, err := nextAttemptNumber(ctx, tx, ownerID, runID)
		if err != nil {
			return err
		}
		id, err := protocol.NewID("att")
		if err != nil {
			return fmt.Errorf("orchestrator: 產生 attempt 識別碼: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO orchestrator_run_attempts(
			id, owner_user_id, run_id, n, worker_member_id, state
		) VALUES(?, ?, ?, ?, ?, ?)`,
			id, ownerID, runID, n, ownerID, attemptStateQueued,
		); err != nil {
			return fmt.Errorf("orchestrator: 寫入 attempt: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE orchestrator_runs SET current_attempt_id = ? WHERE owner_user_id = ? AND id = ?`,
			id, ownerID, runID,
		); err != nil {
			return fmt.Errorf("orchestrator: 更新目前 attempt: %w", err)
		}
		result = Attempt{
			ID:             id,
			OwnerUserID:    ownerID,
			RunID:          runID,
			WorkerMemberID: ownerID,
			State:          attemptStateQueued,
			N:              n,
		}
		return nil
	})
	if err != nil {
		return Attempt{}, err
	}
	return result, nil
}

func validRunState(state protocol.RunState) bool {
	switch state {
	case protocol.RunQueued, protocol.RunStarting, protocol.RunRunning, protocol.RunWaitingApproval,
		protocol.RunParked, protocol.RunCompleted, protocol.RunFailed, protocol.RunCancelled, protocol.RunInterrupted:
		return true
	default:
		return false
	}
}

func isTerminalState(state protocol.RunState) bool {
	switch state {
	case protocol.RunCompleted, protocol.RunFailed, protocol.RunCancelled, protocol.RunInterrupted:
		return true
	default:
		return false
	}
}

func isActiveState(state protocol.RunState) bool {
	switch state {
	case protocol.RunStarting, protocol.RunRunning, protocol.RunWaitingApproval, protocol.RunParked:
		return true
	default:
		return false
	}
}

// Transition 以目前 attempt 與 from 狀態做 CAS 更新 run 與 attempt；M1 禁止進入
// waiting_approval 與 parked，且不能覆寫已成立的最終回覆或取消。
func (r *Repository) Transition(ctx context.Context, ownerID, runID, attemptID string, from, to protocol.RunState, code string) error {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" || strings.TrimSpace(attemptID) == "" {
		return fmt.Errorf("%w: 缺少 run 或 attempt", ErrInvalidRequest)
	}
	if !validRunState(from) || !validRunState(to) {
		return fmt.Errorf("%w: 未知的 run 狀態", ErrInvalidRequest)
	}
	if to == protocol.RunWaitingApproval || to == protocol.RunParked {
		return fmt.Errorf("%w: M1 尚未啟用核准或等待狀態", ErrNotAvailable)
	}
	now := nowText()
	return r.db.Write(ctx, func(tx *sql.Tx) error {
		run, err := scanRun(tx.QueryRowContext(ctx,
			`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}
		if run.CurrentAttemptID != attemptID {
			return fmt.Errorf("%w: 嘗試已不是目前 attempt", ErrConflict)
		}
		if run.State != from {
			return fmt.Errorf("%w: run 狀態與預期不同", ErrConflict)
		}
		if run.State == to {
			return nil
		}

		var winner string
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(winner, '') FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		).Scan(&winner); err != nil {
			return fmt.Errorf("orchestrator: 查詢 winner: %w", err)
		}
		switch winner {
		case winnerFinal:
			if to != protocol.RunCompleted {
				return fmt.Errorf("%w: 最終回覆已成立", ErrConflict)
			}
		case winnerCancel:
			if to != protocol.RunCancelled {
				return fmt.Errorf("%w: 取消已成立", ErrConflict)
			}
		default:
			if to == protocol.RunCompleted {
				return fmt.Errorf("%w: 尚未成立最終回覆", ErrConflict)
			}
			if to == protocol.RunCancelled {
				return fmt.Errorf("%w: 尚未成立取消", ErrConflict)
			}
		}

		var startedAt, endedAt any
		if to == protocol.RunStarting || to == protocol.RunRunning {
			startedAt = now
		}
		if isTerminalState(to) {
			endedAt = now
		}
		res, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs SET
			state = ?,
			error_code = CASE WHEN ? <> '' THEN ? ELSE error_code END,
			started_at = COALESCE(started_at, ?),
			ended_at = ?
			WHERE owner_user_id = ? AND id = ? AND current_attempt_id = ? AND state = ?`,
			string(to), code, code, startedAt, endedAt, ownerID, runID, attemptID, string(from),
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 更新 run 狀態: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("orchestrator: 檢查 run 狀態 CAS: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: run 狀態 CAS 失敗", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orchestrator_run_attempts SET
			state = ?,
			started_at = COALESCE(started_at, ?),
			ended_at = ?
			WHERE owner_user_id = ? AND run_id = ? AND id = ?`,
			string(to), startedAt, endedAt, ownerID, runID, attemptID,
		); err != nil {
			return fmt.Errorf("orchestrator: 更新 attempt 狀態: %w", err)
		}
		return nil
	})
}

// ClaimCancel 以 CAS 取得取消權；queued 直接進終態，已啟動只寫入取消意圖等 worker 收完。
func (r *Repository) ClaimCancel(ctx context.Context, ownerID, runID string) (bool, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" {
		return false, ErrNotFound
	}
	now := nowText()
	claimed := false
	err := r.db.Write(ctx, func(tx *sql.Tx) error {
		run, err := scanRun(tx.QueryRowContext(ctx,
			`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}
		var winner string
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(winner, '') FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		).Scan(&winner); err != nil {
			return fmt.Errorf("orchestrator: 查詢 winner: %w", err)
		}
		if winner != "" || isTerminalState(run.State) {
			return nil
		}

		if run.State == protocol.RunQueued {
			res, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs
				SET state = ?, winner = ?, cancel_requested = 1, ended_at = ?
				WHERE owner_user_id = ? AND id = ? AND state = ? AND winner IS NULL`,
				string(protocol.RunCancelled), winnerCancel, now, ownerID, runID, string(protocol.RunQueued),
			)
			if err != nil {
				return fmt.Errorf("orchestrator: 取消排隊 run: %w", err)
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("orchestrator: 檢查取消 CAS: %w", err)
			}
			if affected == 1 {
				if _, err := tx.ExecContext(ctx, `UPDATE orchestrator_run_attempts
					SET state = ?, ended_at = COALESCE(ended_at, ?)
					WHERE owner_user_id = ? AND run_id = ? AND ended_at IS NULL`,
					string(protocol.RunCancelled), now, ownerID, runID,
				); err != nil {
					return fmt.Errorf("orchestrator: 取消保留 attempt: %w", err)
				}
				claimed = true
			}
			return nil
		}
		if !isActiveState(run.State) {
			return nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs
			SET winner = ?, cancel_requested = 1
			WHERE owner_user_id = ? AND id = ? AND winner IS NULL AND cancel_requested = 0
			  AND state IN('starting','running','waiting_approval','parked')`,
			winnerCancel, ownerID, runID,
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 記錄取消意圖: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("orchestrator: 檢查取消 CAS: %w", err)
		}
		claimed = affected == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return claimed, nil
}

// ClaimFinal 以目前 attempt 為 run 取得最終回覆權，並在同一交易保存 finalization 意圖。
func (r *Repository) ClaimFinal(ctx context.Context, attemptID string, f Finalization) (bool, error) {
	if strings.TrimSpace(attemptID) == "" || strings.TrimSpace(f.OwnerUserID) == "" || strings.TrimSpace(f.RunID) == "" ||
		strings.TrimSpace(f.RoomID) == "" || strings.TrimSpace(f.BotID) == "" {
		return false, fmt.Errorf("%w: 最終回覆缺少必要欄位", ErrInvalidRequest)
	}
	claimed := false
	err := r.db.Write(ctx, func(tx *sql.Tx) error {
		var attemptOwner, attemptRun string
		err := tx.QueryRowContext(ctx,
			`SELECT owner_user_id, run_id FROM orchestrator_run_attempts WHERE id = ?`, attemptID,
		).Scan(&attemptOwner, &attemptRun)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 attempt: %w", err)
		}
		if attemptOwner != f.OwnerUserID || attemptRun != f.RunID {
			return ErrNotFound
		}
		run, err := scanRun(tx.QueryRowContext(ctx,
			`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			f.OwnerUserID, f.RunID,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}
		if run.RoomID != f.RoomID || run.BotID != f.BotID {
			return fmt.Errorf("%w: 最終回覆與 run 不符", ErrInvalidRequest)
		}
		if run.CurrentAttemptID != attemptID || !isActiveState(run.State) {
			return nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs SET winner = ?
			WHERE owner_user_id = ? AND id = ? AND current_attempt_id = ? AND winner IS NULL
			  AND state IN('starting','running','waiting_approval','parked')`,
			winnerFinal, f.OwnerUserID, f.RunID, attemptID,
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 記錄最終回覆意圖: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("orchestrator: 檢查最終回覆 CAS: %w", err)
		}
		if affected != 1 {
			return nil
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO orchestrator_finalizations(owner_user_id, run_id, attempt_id, text) VALUES(?, ?, ?, ?)`,
			f.OwnerUserID, f.RunID, attemptID, f.Text,
		); err != nil {
			return fmt.Errorf("orchestrator: 保存最終回覆意圖: %w", err)
		}
		claimed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return claimed, nil
}

// PendingFinal 回傳已承諾但尚未補上最終訊息的 finalization 意圖。
func (r *Repository) PendingFinal(ctx context.Context, ownerID, runID string) (Finalization, bool, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" {
		return Finalization{}, false, ErrNotFound
	}
	var f Finalization
	err := r.db.Read(ctx).QueryRowContext(ctx, `
		SELECT f.text, r.room_id, r.bot_id
		FROM orchestrator_finalizations f
		JOIN orchestrator_runs r ON r.owner_user_id = f.owner_user_id AND r.id = f.run_id
		WHERE f.owner_user_id = ? AND f.run_id = ?
		  AND r.winner = ? AND (r.final_message_id IS NULL OR r.final_message_id = '')`,
		ownerID, runID, winnerFinal,
	).Scan(&f.Text, &f.RoomID, &f.BotID)
	if errors.Is(err, sql.ErrNoRows) {
		if _, getErr := r.Get(ctx, ownerID, runID); getErr != nil {
			return Finalization{}, false, getErr
		}
		return Finalization{}, false, nil
	}
	if err != nil {
		return Finalization{}, false, fmt.Errorf("orchestrator: 查詢待完成最終回覆: %w", err)
	}
	f.OwnerUserID = ownerID
	f.RunID = runID
	return f, true, nil
}

// CompleteFinal 在最終訊息已寫入房間後補上 final_message_id 並標記 completed。
func (r *Repository) CompleteFinal(ctx context.Context, ownerID, runID, messageID string) error {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" || strings.TrimSpace(messageID) == "" {
		return fmt.Errorf("%w: 完成最終回覆缺少必要欄位", ErrInvalidRequest)
	}
	now := nowText()
	return r.db.Write(ctx, func(tx *sql.Tx) error {
		run, err := scanRun(tx.QueryRowContext(ctx,
			`SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}
		var winner string
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(winner, '') FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
			ownerID, runID,
		).Scan(&winner); err != nil {
			return fmt.Errorf("orchestrator: 查詢 winner: %w", err)
		}
		if winner != winnerFinal {
			return fmt.Errorf("%w: 尚未成立最終回覆", ErrConflict)
		}
		if run.FinalMessageID != "" {
			if run.FinalMessageID == messageID {
				return nil
			}
			return fmt.Errorf("%w: 最終回覆訊息不一致", ErrConflict)
		}
		var exists int
		err = tx.QueryRowContext(ctx,
			`SELECT 1 FROM orchestrator_finalizations WHERE owner_user_id = ? AND run_id = ?`,
			ownerID, runID,
		).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: 缺少最終回覆意圖", ErrConflict)
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢最終回覆意圖: %w", err)
		}
		res, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs
			SET state = ?, final_message_id = ?, ended_at = COALESCE(ended_at, ?), error_code = ''
			WHERE owner_user_id = ? AND id = ? AND winner = ?
			  AND (final_message_id IS NULL OR final_message_id = '')`,
			string(protocol.RunCompleted), messageID, now, ownerID, runID, winnerFinal,
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 標記 run 完成: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("orchestrator: 檢查完成 CAS: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: 完成最終回覆 CAS 失敗", ErrConflict)
		}
		if run.CurrentAttemptID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE orchestrator_run_attempts
				SET state = ?, ended_at = COALESCE(ended_at, ?)
				WHERE owner_user_id = ? AND run_id = ? AND id = ?`,
				string(protocol.RunCompleted), now, ownerID, runID, run.CurrentAttemptID,
			); err != nil {
				return fmt.Errorf("orchestrator: 標記 attempt 完成: %w", err)
			}
		}
		return nil
	})
}

// RecordAttemptResult 先把用量結果持久化在 attempt.usage_json；重送相同結果為 no-op。
func (r *Repository) RecordAttemptResult(ctx context.Context, ownerID, runID, attemptID string, result protocol.UsageRecord) error {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" || strings.TrimSpace(attemptID) == "" {
		return fmt.Errorf("%w: 缺少 run 或 attempt", ErrInvalidRequest)
	}
	if result.ReceiptID == "" {
		result.ReceiptID = "rcp_usage_" + attemptID
	}
	if result.UserID == "" {
		result.UserID = ownerID
	}
	return r.db.Write(ctx, func(tx *sql.Tx) error {
		var botID string
		err := tx.QueryRowContext(ctx,
			`SELECT bot_id FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`, ownerID, runID,
		).Scan(&botID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 run: %w", err)
		}
		if result.BotID == "" {
			result.BotID = botID
		}
		var usageJSON sql.NullString
		err = tx.QueryRowContext(ctx,
			`SELECT usage_json FROM orchestrator_run_attempts WHERE owner_user_id = ? AND run_id = ? AND id = ?`,
			ownerID, runID, attemptID,
		).Scan(&usageJSON)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("orchestrator: 查詢 attempt: %w", err)
		}
		if usageJSON.Valid && usageJSON.String != "" {
			var existing protocol.UsageRecord
			if err := json.Unmarshal([]byte(usageJSON.String), &existing); err != nil {
				return fmt.Errorf("orchestrator: 解析既有用量結果: %w", err)
			}
			if existing == result {
				return nil
			}
			return fmt.Errorf("%w: attempt 已有不同的用量結果", ErrConflict)
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("orchestrator: 序列化用量結果: %w", err)
		}
		res, err := tx.ExecContext(ctx, `UPDATE orchestrator_run_attempts SET usage_json = ?
			WHERE owner_user_id = ? AND run_id = ? AND id = ? AND usage_json IS NULL`,
			string(encoded), ownerID, runID, attemptID,
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 保存用量結果: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("orchestrator: 檢查用量 CAS: %w", err)
		}
		if affected != 1 {
			return fmt.Errorf("%w: 保存用量結果 CAS 失敗", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs
			SET tokens_in = tokens_in + ?, tokens_out = tokens_out + ?
			WHERE owner_user_id = ? AND id = ?`,
			result.TokensIn, result.TokensOut, ownerID, runID,
		); err != nil {
			return fmt.Errorf("orchestrator: 累加 run 用量: %w", err)
		}
		return nil
	})
}

// UsageRecords 依 attempt 序號回傳 run 已持久化的用量結果。
func (r *Repository) UsageRecords(ctx context.Context, ownerID, runID string) ([]protocol.UsageRecord, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(runID) == "" {
		return []protocol.UsageRecord{}, nil
	}
	rows, err := r.db.Read(ctx).QueryContext(ctx,
		`SELECT usage_json FROM orchestrator_run_attempts
		 WHERE owner_user_id = ? AND run_id = ? AND usage_json IS NOT NULL AND usage_json <> ''
		 ORDER BY n ASC, id ASC`,
		ownerID, runID,
	)
	if err != nil {
		return nil, fmt.Errorf("orchestrator: 查詢用量結果: %w", err)
	}
	defer rows.Close()
	records := []protocol.UsageRecord{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("orchestrator: 掃描用量結果: %w", err)
		}
		var record protocol.UsageRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return nil, fmt.Errorf("orchestrator: 解析用量結果: %w", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orchestrator: 讀取用量結果: %w", err)
	}
	return records, nil
}
