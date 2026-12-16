package orchestrator_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	ownerA = "usr_alice"
	ownerB = "usr_bob"
	roomID = "room_main"
)

type fixture struct {
	ctx  context.Context
	db   *store.DB
	repo *orchestrator.Repository
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "db", "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	if err := db.Migrate(ctx, []store.MigrationSet{orchestrator.Migrations()}); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return &fixture{ctx: ctx, db: db, repo: orchestrator.NewRepository(db)}
}

func requireProtocolError(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("預期錯誤代碼 %s，得到 nil", code)
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Code != code {
		t.Fatalf("預期錯誤代碼 %s，得到 %v", code, err)
	}
}

func (f *fixture) trigger(t *testing.T, ownerID, room, messageID string, seq int64, botIDs ...string) []protocol.Run {
	t.Helper()
	runs, err := f.repo.RecordTrigger(f.ctx, orchestrator.Trigger{
		OwnerUserID: ownerID,
		RoomID:      room,
		MessageID:   messageID,
		Seq:         seq,
		BotIDs:      botIDs,
	})
	if err != nil {
		t.Fatalf("RecordTrigger(%s, seq=%d): %v", messageID, seq, err)
	}
	return runs
}

func (f *fixture) countAttempts(t *testing.T, ownerID, runID string) int {
	t.Helper()
	var count int
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx,
		`SELECT COUNT(*) FROM orchestrator_run_attempts WHERE owner_user_id = ? AND run_id = ?`,
		ownerID, runID,
	).Scan(&count); err != nil {
		t.Fatalf("查詢 attempt 數量: %v", err)
	}
	return count
}

func (f *fixture) attemptState(t *testing.T, ownerID, runID, attemptID string) string {
	t.Helper()
	var state string
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx,
		`SELECT state FROM orchestrator_run_attempts WHERE owner_user_id = ? AND run_id = ? AND id = ?`,
		ownerID, runID, attemptID,
	).Scan(&state); err != nil {
		t.Fatalf("查詢 attempt 狀態: %v", err)
	}
	return state
}

func (f *fixture) runTokens(t *testing.T, ownerID, runID string) (int64, int64) {
	t.Helper()
	var tokensIn, tokensOut int64
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx,
		`SELECT tokens_in, tokens_out FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
		ownerID, runID,
	).Scan(&tokensIn, &tokensOut); err != nil {
		t.Fatalf("查詢 run 用量: %v", err)
	}
	return tokensIn, tokensOut
}

func (f *fixture) runWinnerAndCancel(t *testing.T, ownerID, runID string) (string, int) {
	t.Helper()
	var winner string
	var cancelRequested int
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx,
		`SELECT COALESCE(winner, ''), cancel_requested FROM orchestrator_runs WHERE owner_user_id = ? AND id = ?`,
		ownerID, runID,
	).Scan(&winner, &cancelRequested); err != nil {
		t.Fatalf("查詢 run winner: %v", err)
	}
	return winner, cancelRequested
}

func (f *fixture) startRun(t *testing.T, ownerID, room, messageID string, seq int64, botID string) (protocol.Run, orchestrator.Attempt) {
	t.Helper()
	runs := f.trigger(t, ownerID, room, messageID, seq, botID)
	if len(runs) != 1 {
		t.Fatalf("預期 1 個 run，得到 %d", len(runs))
	}
	run := runs[0]
	attempt, err := f.repo.BeginAttempt(f.ctx, ownerID, run.ID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerID, run.ID, attempt.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("Transition queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerID, run.ID, attempt.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("Transition starting->running: %v", err)
	}
	run, err = f.repo.Get(f.ctx, ownerID, run.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return run, attempt
}

func sampleSnapshot(ownerID, runID, messageID string) protocol.Snapshot {
	return protocol.Snapshot{
		OwnerUserID:        ownerID,
		RunID:              runID,
		TriggerMessageID:   messageID,
		WorkspaceVersion:   "ws_1",
		BotVersion:         "bot_1",
		InstructionVersion: "ins_1",
		FromSeq:            1,
		ToSeq:              1,
		Bundle: protocol.Bundle{
			InstructionFiles: map[string][]byte{"AGENTS.md": []byte("規則")},
			AppendPrompt:     "append",
			Input:            []protocol.InputPart{{Kind: "message", Text: "hi"}},
			SkillDirs:        []string{"skills/a"},
			FixedTokens:      protocol.FixedTokens{Rules: 1, Catalog: 2, Tools: 3, Skills: 4, Total: 10},
		},
	}
}

func TestTriggerCursorTransactionNoGap(t *testing.T) {
	f := newFixture(t)

	cursor, err := f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 0 {
		t.Fatalf("初始游標預期 0，得到 %d", cursor)
	}

	runs := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a", "bot_b")
	if len(runs) != 2 {
		t.Fatalf("預期 2 個 run，得到 %d", len(runs))
	}
	for i, run := range runs {
		if run.OwnerUserID != ownerA || run.RoomID != roomID || run.TriggerMessageID != "msg_1" {
			t.Fatalf("run[%d] 欄位不符: %+v", i, run)
		}
		if run.TriggerSeq != 1 || run.State != protocol.RunQueued || run.ResumeAvailable {
			t.Fatalf("run[%d] 狀態不符: %+v", i, run)
		}
		if run.ID == "" {
			t.Fatalf("run[%d] 缺少識別碼", i)
		}
	}
	if runs[0].BotID != "bot_a" || runs[1].BotID != "bot_b" {
		t.Fatalf("bot 順序不符: %s, %s", runs[0].BotID, runs[1].BotID)
	}

	cursor, err = f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 1 {
		t.Fatalf("游標預期 1，得到 %d", cursor)
	}

	empty := f.trigger(t, ownerA, roomID, "msg_2", 2)
	if len(empty) != 0 {
		t.Fatalf("沒有 responder 預期 0 個 run，得到 %d", len(empty))
	}
	cursor, err = f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 2 {
		t.Fatalf("沒有 responder 也應前進游標，得到 %d", cursor)
	}

	_, err = f.repo.RecordTrigger(f.ctx, orchestrator.Trigger{
		OwnerUserID: ownerA,
		RoomID:      roomID,
		MessageID:   "msg_4",
		Seq:         4,
		BotIDs:      []string{"bot_d"},
	})
	requireProtocolError(t, err, "conflict")
	cursor, err = f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 2 {
		t.Fatalf("跳 seq 失敗後游標應維持 2，得到 %d", cursor)
	}
	queued, err := f.repo.Queued(f.ctx)
	if err != nil {
		t.Fatalf("Queued: %v", err)
	}
	if len(queued) != 2 {
		t.Fatalf("跳 seq 失敗不可建立 run，queued 得到 %d", len(queued))
	}

	next := f.trigger(t, ownerA, roomID, "msg_3", 3, "bot_c")
	if len(next) != 1 || next[0].TriggerSeq != 3 {
		t.Fatalf("seq 3 觸發結果不符: %+v", next)
	}
	cursor, err = f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 3 {
		t.Fatalf("游標預期 3，得到 %d", cursor)
	}

	queued, err = f.repo.Queued(f.ctx)
	if err != nil {
		t.Fatalf("Queued: %v", err)
	}
	if len(queued) != 3 {
		t.Fatalf("Queued 預期 3，得到 %d", len(queued))
	}
	if queued[0].TriggerSeq != 1 || queued[1].TriggerSeq != 1 || queued[2].TriggerSeq != 3 {
		t.Fatalf("Queued 排序不符: %d, %d, %d", queued[0].TriggerSeq, queued[1].TriggerSeq, queued[2].TriggerSeq)
	}

	unfinished, err := f.repo.Unfinished(f.ctx)
	if err != nil {
		t.Fatalf("Unfinished: %v", err)
	}
	if len(unfinished) != 3 {
		t.Fatalf("Unfinished 預期 3，得到 %d", len(unfinished))
	}

	listed, err := f.repo.ListRuns(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(listed) != 3 || listed[0].TriggerSeq != 1 || listed[2].TriggerSeq != 3 {
		t.Fatalf("ListRuns 結果不符: %+v", listed)
	}

	otherList, err := f.repo.ListRuns(f.ctx, ownerB, roomID)
	if err != nil {
		t.Fatalf("ListRuns(其他擁有者): %v", err)
	}
	if len(otherList) != 0 {
		t.Fatalf("其他擁有者不應看到 run，得到 %d", len(otherList))
	}
	otherCursor, err := f.repo.Cursor(f.ctx, ownerB, roomID)
	if err != nil {
		t.Fatalf("Cursor(其他擁有者): %v", err)
	}
	if otherCursor != 0 {
		t.Fatalf("其他擁有者游標應為 0，得到 %d", otherCursor)
	}

	got, err := f.repo.Get(f.ctx, ownerA, runs[0].ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != runs[0].ID || got.BotID != "bot_a" {
		t.Fatalf("Get 結果不符: %+v", got)
	}
	_, err = f.repo.Get(f.ctx, ownerB, runs[0].ID)
	requireProtocolError(t, err, "not_found")
}

func TestTriggerReplaySingleRun(t *testing.T) {
	f := newFixture(t)

	first := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a", "bot_a")
	if len(first) != 1 {
		t.Fatalf("重複 bot 應去重為 1 個 run，得到 %d", len(first))
	}
	if first[0].BotID != "bot_a" {
		t.Fatalf("bot 不符: %s", first[0].BotID)
	}

	replay := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a")
	if len(replay) != 1 || replay[0].ID != first[0].ID {
		t.Fatalf("重送應回原 run %s，得到 %+v", first[0].ID, replay)
	}
	listed, err := f.repo.ListRuns(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("重送不可新增 run，得到 %d", len(listed))
	}

	expanded := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a", "bot_b")
	if len(expanded) != 2 {
		t.Fatalf("同訊息不同 bot 應回 2 個 run，得到 %d", len(expanded))
	}
	if expanded[0].ID != first[0].ID || expanded[1].BotID != "bot_b" || expanded[1].TriggerSeq != 1 {
		t.Fatalf("擴充 responder 結果不符: %+v", expanded)
	}

	_, err = f.repo.RecordTrigger(f.ctx, orchestrator.Trigger{
		OwnerUserID: ownerB,
		RoomID:      roomID,
		MessageID:   "msg_1",
		Seq:         1,
		BotIDs:      []string{"bot_a"},
	})
	requireProtocolError(t, err, "conflict")

	_, err = f.repo.RecordTrigger(f.ctx, orchestrator.Trigger{
		OwnerUserID: ownerA,
		RoomID:      "room_other",
		MessageID:   "msg_1",
		Seq:         1,
		BotIDs:      []string{"bot_a"},
	})
	requireProtocolError(t, err, "conflict")

	_, err = f.repo.RecordTrigger(f.ctx, orchestrator.Trigger{
		OwnerUserID: ownerA,
		RoomID:      roomID,
		MessageID:   "msg_1",
		Seq:         2,
		BotIDs:      []string{"bot_a"},
	})
	requireProtocolError(t, err, "conflict")

	cursor, err := f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 1 {
		t.Fatalf("衝突不應推進游標，得到 %d", cursor)
	}

	next := f.trigger(t, ownerA, roomID, "msg_2", 2, "bot_a")
	if len(next) != 1 || next[0].TriggerSeq != 2 {
		t.Fatalf("下一個訊息應建立新 run: %+v", next)
	}
	cursor, err = f.repo.Cursor(f.ctx, ownerA, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 2 {
		t.Fatalf("游標預期 2，得到 %d", cursor)
	}
}

func TestSnapshotImmutableCAS(t *testing.T) {
	f := newFixture(t)

	runs := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a")
	runID := runs[0].ID

	_, err := f.repo.Snapshot(f.ctx, ownerA, runID)
	requireProtocolError(t, err, "not_found")

	snap := sampleSnapshot(ownerA, runID, "msg_1")
	saved, err := f.repo.SaveSnapshot(f.ctx, snap)
	if err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	if saved.ID == "" {
		t.Fatal("儲存後應產生快照識別碼")
	}
	if saved.OwnerUserID != ownerA || saved.RunID != runID || saved.TriggerMessageID != "msg_1" {
		t.Fatalf("快照欄位不符: %+v", saved)
	}

	got, err := f.repo.Snapshot(f.ctx, ownerA, runID)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !reflect.DeepEqual(got, saved) {
		t.Fatalf("讀回快照不符:\n got=%+v\nwant=%+v", got, saved)
	}
	run, err := f.repo.Get(f.ctx, ownerA, runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if run.InputSnapshotID != saved.ID {
		t.Fatalf("run 應參照快照 %s，得到 %s", saved.ID, run.InputSnapshotID)
	}

	replay, err := f.repo.SaveSnapshot(f.ctx, snap)
	if err != nil {
		t.Fatalf("相同內容重送: %v", err)
	}
	if replay.ID != saved.ID {
		t.Fatalf("相同內容重送應回原快照 %s，得到 %s", saved.ID, replay.ID)
	}
	withID, err := f.repo.SaveSnapshot(f.ctx, saved)
	if err != nil {
		t.Fatalf("帶識別碼重送: %v", err)
	}
	if withID.ID != saved.ID {
		t.Fatalf("帶識別碼重送應回原快照 %s，得到 %s", saved.ID, withID.ID)
	}

	modified := snap
	modified.Bundle.AppendPrompt = "changed"
	_, err = f.repo.SaveSnapshot(f.ctx, modified)
	requireProtocolError(t, err, "conflict")

	_, err = f.repo.Snapshot(f.ctx, ownerB, runID)
	requireProtocolError(t, err, "not_found")
	_, err = f.repo.SaveSnapshot(f.ctx, sampleSnapshot(ownerB, runID, "msg_1"))
	requireProtocolError(t, err, "not_found")
	_, err = f.repo.SaveSnapshot(f.ctx, sampleSnapshot(ownerA, "run_missing", "msg_1"))
	requireProtocolError(t, err, "not_found")
	_, err = f.repo.SaveSnapshot(f.ctx, protocol.Snapshot{})
	requireProtocolError(t, err, "invalid_request")

	var count int
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx,
		`SELECT COUNT(*) FROM orchestrator_input_snapshots WHERE owner_user_id = ? AND run_id = ?`,
		ownerA, runID,
	).Scan(&count); err != nil {
		t.Fatalf("查詢快照數量: %v", err)
	}
	if count != 1 {
		t.Fatalf("同一 run 只應有一份快照，得到 %d", count)
	}
}

func TestResumeKeyReturnsSameAttempt(t *testing.T) {
	f := newFixture(t)

	runs := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a")
	runID := runs[0].ID
	if _, err := f.repo.SaveSnapshot(f.ctx, sampleSnapshot(ownerA, runID, "msg_1")); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	first, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt 初次: %v", err)
	}
	if first.ID == "" || first.N != 1 || first.State != "queued" || first.WorkerMemberID != ownerA ||
		first.OwnerUserID != ownerA || first.RunID != runID {
		t.Fatalf("初次 attempt 不符: %+v", first)
	}
	run, err := f.repo.Get(f.ctx, ownerA, runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if run.CurrentAttemptID != first.ID {
		t.Fatalf("run 應指向 attempt %s，得到 %s", first.ID, run.CurrentAttemptID)
	}

	reserved, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt 沿用保留 attempt: %v", err)
	}
	if reserved.ID != first.ID || reserved.N != 1 {
		t.Fatalf("空意圖應沿用保留 attempt %s，得到 %+v", first.ID, reserved)
	}
	if got := f.countAttempts(t, ownerA, runID); got != 1 {
		t.Fatalf("attempt 數量預期 1，得到 %d", got)
	}

	if err := f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("starting->running: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunRunning, protocol.RunInterrupted, "worker_unavailable"); err != nil {
		t.Fatalf("running->interrupted: %v", err)
	}
	run, err = f.repo.Get(f.ctx, ownerA, runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if run.State != protocol.RunInterrupted || !run.ResumeAvailable {
		t.Fatalf("中斷後應可續跑: %+v", run)
	}

	intent := protocol.ResumeIntent{ClientID: "cid_1", ExpectedAttemptID: first.ID}
	second, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, intent)
	if err != nil {
		t.Fatalf("BeginAttempt 續跑: %v", err)
	}
	if second.ID == first.ID || second.N != 2 || second.State != "queued" ||
		second.WorkerMemberID != ownerA || second.ResumeKey != "cid_1" {
		t.Fatalf("續跑 attempt 不符: %+v", second)
	}
	run, err = f.repo.Get(f.ctx, ownerA, runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if run.State != protocol.RunQueued || run.CurrentAttemptID != second.ID {
		t.Fatalf("續跑後 run 應回 queued 並指向新 attempt: %+v", run)
	}
	if got := f.countAttempts(t, ownerA, runID); got != 2 {
		t.Fatalf("attempt 數量預期 2，得到 %d", got)
	}

	replay, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, intent)
	if err != nil {
		t.Fatalf("相同續跑意圖重送: %v", err)
	}
	if replay.ID != second.ID || replay.N != 2 {
		t.Fatalf("相同續跑意圖應回原 attempt %s，得到 %+v", second.ID, replay)
	}
	if got := f.countAttempts(t, ownerA, runID); got != 2 {
		t.Fatalf("重送不可新增 attempt，得到 %d", got)
	}

	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_1", ExpectedAttemptID: second.ID})
	requireProtocolError(t, err, "conflict")
	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_1", ExpectedAttemptID: first.ID, AllowFreshAttempt: true})
	requireProtocolError(t, err, "conflict")
	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_2", ExpectedAttemptID: second.ID})
	requireProtocolError(t, err, "conflict")
	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_x"})
	requireProtocolError(t, err, "invalid_request")
	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ExpectedAttemptID: second.ID})
	requireProtocolError(t, err, "invalid_request")
	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{AllowFreshAttempt: true})
	requireProtocolError(t, err, "invalid_request")
	_, err = f.repo.BeginAttempt(f.ctx, ownerB, runID, protocol.ResumeIntent{})
	requireProtocolError(t, err, "not_found")

	reused, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt 取回保留續跑 attempt: %v", err)
	}
	if reused.ID != second.ID || reused.N != 2 {
		t.Fatalf("空意圖應取回保留的續跑 attempt %s，得到 %+v", second.ID, reused)
	}
	if got := f.countAttempts(t, ownerA, runID); got != 2 {
		t.Fatalf("取回保留 attempt 不應新增，得到 %d", got)
	}

	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("starting->running: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunInterrupted, "worker_unavailable"); err != nil {
		t.Fatalf("running->interrupted: %v", err)
	}

	_, err = f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_2", ExpectedAttemptID: first.ID})
	requireProtocolError(t, err, "conflict")
	third, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_2", ExpectedAttemptID: second.ID})
	if err != nil {
		t.Fatalf("BeginAttempt 第二次續跑: %v", err)
	}
	if third.N != 3 || third.ID == second.ID || third.WorkerMemberID != ownerA {
		t.Fatalf("第三次 attempt 不符: %+v", third)
	}
	if got := f.countAttempts(t, ownerA, runID); got != 3 {
		t.Fatalf("attempt 數量預期 3，得到 %d", got)
	}
}

func TestFinalCancelOnlyOneWinner(t *testing.T) {
	t.Run("final 先成立", func(t *testing.T) {
		f := newFixture(t)
		run, attempt := f.startRun(t, ownerA, roomID, "msg_1", 1, "bot_a")
		finalization := orchestrator.Finalization{
			OwnerUserID: ownerA,
			RunID:       run.ID,
			RoomID:      roomID,
			BotID:       "bot_a",
			Text:        "最終回覆",
		}

		claimed, err := f.repo.ClaimFinal(f.ctx, attempt.ID, finalization)
		if err != nil || !claimed {
			t.Fatalf("ClaimFinal 應成功: claimed=%v err=%v", claimed, err)
		}
		claimed, err = f.repo.ClaimFinal(f.ctx, attempt.ID, finalization)
		if err != nil || claimed {
			t.Fatalf("重複 ClaimFinal 應為 false: claimed=%v err=%v", claimed, err)
		}
		cancelClaimed, err := f.repo.ClaimCancel(f.ctx, ownerA, run.ID)
		if err != nil || cancelClaimed {
			t.Fatalf("final 已成立後 ClaimCancel 應為 false: claimed=%v err=%v", cancelClaimed, err)
		}

		pending, ok, err := f.repo.PendingFinal(f.ctx, ownerA, run.ID)
		if err != nil || !ok {
			t.Fatalf("PendingFinal 應有值: ok=%v err=%v", ok, err)
		}
		if pending != finalization {
			t.Fatalf("PendingFinal 不符: got=%+v want=%+v", pending, finalization)
		}

		requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunCancelled, ""), "conflict")
		requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunFailed, "engine_error"), "conflict")

		if err := f.repo.CompleteFinal(f.ctx, ownerA, run.ID, "msg_final"); err != nil {
			t.Fatalf("CompleteFinal: %v", err)
		}
		got, err := f.repo.Get(f.ctx, ownerA, run.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.State != protocol.RunCompleted || got.FinalMessageID != "msg_final" {
			t.Fatalf("完成後 run 不符: %+v", got)
		}
		if _, ok, err := f.repo.PendingFinal(f.ctx, ownerA, run.ID); err != nil || ok {
			t.Fatalf("完成後不應再有 PendingFinal: ok=%v err=%v", ok, err)
		}
		if err := f.repo.CompleteFinal(f.ctx, ownerA, run.ID, "msg_final"); err != nil {
			t.Fatalf("相同 messageID 重送應 no-op: %v", err)
		}
		requireProtocolError(t, f.repo.CompleteFinal(f.ctx, ownerA, run.ID, "msg_other"), "conflict")
		cancelClaimed, err = f.repo.ClaimCancel(f.ctx, ownerA, run.ID)
		if err != nil || cancelClaimed {
			t.Fatalf("completed 後 ClaimCancel 應為 false: claimed=%v err=%v", cancelClaimed, err)
		}
		if state := f.attemptState(t, ownerA, run.ID, attempt.ID); state != string(protocol.RunCompleted) {
			t.Fatalf("attempt 應為 completed，得到 %s", state)
		}
		var finalAttemptID string
		if err := f.db.Read(f.ctx).QueryRowContext(f.ctx,
			`SELECT attempt_id FROM orchestrator_finalizations WHERE owner_user_id = ? AND run_id = ?`,
			ownerA, run.ID,
		).Scan(&finalAttemptID); err != nil {
			t.Fatalf("查詢 finalization: %v", err)
		}
		if finalAttemptID != attempt.ID {
			t.Fatalf("finalization attempt 應為 %s，得到 %s", attempt.ID, finalAttemptID)
		}
		unfinished, err := f.repo.Unfinished(f.ctx)
		if err != nil {
			t.Fatalf("Unfinished: %v", err)
		}
		if len(unfinished) != 0 {
			t.Fatalf("完成的 run 不應在 Unfinished: %+v", unfinished)
		}
	})

	t.Run("cancel 先成立", func(t *testing.T) {
		f := newFixture(t)
		run, attempt := f.startRun(t, ownerA, roomID, "msg_1", 1, "bot_a")
		finalization := orchestrator.Finalization{
			OwnerUserID: ownerA,
			RunID:       run.ID,
			RoomID:      roomID,
			BotID:       "bot_a",
			Text:        "最終回覆",
		}

		claimed, err := f.repo.ClaimCancel(f.ctx, ownerA, run.ID)
		if err != nil || !claimed {
			t.Fatalf("ClaimCancel 應成功: claimed=%v err=%v", claimed, err)
		}
		got, err := f.repo.Get(f.ctx, ownerA, run.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.State != protocol.RunRunning {
			t.Fatalf("已啟動取消應等 worker 收尾，狀態仍為 running，得到 %s", got.State)
		}
		winner, cancelRequested := f.runWinnerAndCancel(t, ownerA, run.ID)
		if winner != "cancel" || cancelRequested != 1 {
			t.Fatalf("winner/cancel_requested 不符: %s/%d", winner, cancelRequested)
		}

		claimed, err = f.repo.ClaimCancel(f.ctx, ownerA, run.ID)
		if err != nil || claimed {
			t.Fatalf("重複 ClaimCancel 應為 false: claimed=%v err=%v", claimed, err)
		}
		finalClaimed, err := f.repo.ClaimFinal(f.ctx, attempt.ID, finalization)
		if err != nil || finalClaimed {
			t.Fatalf("cancel 已成立後 ClaimFinal 應為 false: claimed=%v err=%v", finalClaimed, err)
		}
		if _, ok, err := f.repo.PendingFinal(f.ctx, ownerA, run.ID); err != nil || ok {
			t.Fatalf("cancel 成立不應有 PendingFinal: ok=%v err=%v", ok, err)
		}
		requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunCompleted, ""), "conflict")
		requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunFailed, "engine_error"), "conflict")
		if err := f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunCancelled, ""); err != nil {
			t.Fatalf("Transition running->cancelled: %v", err)
		}
		got, err = f.repo.Get(f.ctx, ownerA, run.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.State != protocol.RunCancelled {
			t.Fatalf("應為 cancelled，得到 %s", got.State)
		}
		if state := f.attemptState(t, ownerA, run.ID, attempt.ID); state != string(protocol.RunCancelled) {
			t.Fatalf("attempt 應為 cancelled，得到 %s", state)
		}
	})

	t.Run("queued 取消直接終態", func(t *testing.T) {
		f := newFixture(t)
		runs := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a")
		runID := runs[0].ID
		attempt, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{})
		if err != nil {
			t.Fatalf("BeginAttempt: %v", err)
		}
		claimed, err := f.repo.ClaimCancel(f.ctx, ownerA, runID)
		if err != nil || !claimed {
			t.Fatalf("queued ClaimCancel 應成功: claimed=%v err=%v", claimed, err)
		}
		got, err := f.repo.Get(f.ctx, ownerA, runID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.State != protocol.RunCancelled {
			t.Fatalf("queued 取消應直接 cancelled，得到 %s", got.State)
		}
		if state := f.attemptState(t, ownerA, runID, attempt.ID); state != string(protocol.RunCancelled) {
			t.Fatalf("保留 attempt 應為 cancelled，得到 %s", state)
		}
		winner, cancelRequested := f.runWinnerAndCancel(t, ownerA, runID)
		if winner != "cancel" || cancelRequested != 1 {
			t.Fatalf("winner/cancel_requested 不符: %s/%d", winner, cancelRequested)
		}

		next := f.trigger(t, ownerA, roomID, "msg_2", 2, "bot_b")
		claimed, err = f.repo.ClaimCancel(f.ctx, ownerA, next[0].ID)
		if err != nil || !claimed {
			t.Fatalf("無 attempt 的 queued ClaimCancel 應成功: claimed=%v err=%v", claimed, err)
		}
		got, err = f.repo.Get(f.ctx, ownerA, next[0].ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.State != protocol.RunCancelled {
			t.Fatalf("queued 取消應直接 cancelled，得到 %s", got.State)
		}

		_, err = f.repo.ClaimCancel(f.ctx, ownerB, runID)
		requireProtocolError(t, err, "not_found")
		_, err = f.repo.ClaimCancel(f.ctx, ownerA, "run_missing")
		requireProtocolError(t, err, "not_found")
	})

	t.Run("併發競爭只有一個 winner", func(t *testing.T) {
		f := newFixture(t)
		for i := 0; i < 8; i++ {
			messageID := fmt.Sprintf("msg_%d", i+1)
			run, attempt := f.startRun(t, ownerA, roomID, messageID, int64(i+1), "bot_a")
			finalization := orchestrator.Finalization{
				OwnerUserID: ownerA,
				RunID:       run.ID,
				RoomID:      roomID,
				BotID:       "bot_a",
				Text:        "最終回覆",
			}

			var finalWins, cancelWins atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			for j := 0; j < 4; j++ {
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					ok, err := f.repo.ClaimFinal(f.ctx, attempt.ID, finalization)
					if err != nil {
						t.Errorf("ClaimFinal: %v", err)
						return
					}
					if ok {
						finalWins.Add(1)
					}
				}()
				go func() {
					defer wg.Done()
					<-start
					ok, err := f.repo.ClaimCancel(f.ctx, ownerA, run.ID)
					if err != nil {
						t.Errorf("ClaimCancel: %v", err)
						return
					}
					if ok {
						cancelWins.Add(1)
					}
				}()
			}
			close(start)
			wg.Wait()

			if total := finalWins.Load() + cancelWins.Load(); total != 1 {
				t.Fatalf("run %s 應只有一個 winner，得到 final=%d cancel=%d", run.ID, finalWins.Load(), cancelWins.Load())
			}
			pending, ok, err := f.repo.PendingFinal(f.ctx, ownerA, run.ID)
			if err != nil {
				t.Fatalf("PendingFinal: %v", err)
			}
			if finalWins.Load() == 1 {
				if !ok || pending.Text != "最終回覆" {
					t.Fatalf("final 勝出時應有 finalization: ok=%v pending=%+v", ok, pending)
				}
			} else if ok {
				t.Fatalf("cancel 勝出時不應有 finalization: %+v", pending)
			}
		}
	})
}

func TestStaleAttemptTransitionRejected(t *testing.T) {
	f := newFixture(t)

	runs := f.trigger(t, ownerA, roomID, "msg_1", 1, "bot_a")
	runID := runs[0].ID
	first, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("starting->running: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunRunning, protocol.RunInterrupted, "worker_unavailable"); err != nil {
		t.Fatalf("running->interrupted: %v", err)
	}
	second, err := f.repo.BeginAttempt(f.ctx, ownerA, runID, protocol.ResumeIntent{ClientID: "cid_1", ExpectedAttemptID: first.ID})
	if err != nil {
		t.Fatalf("BeginAttempt 續跑: %v", err)
	}

	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, first.ID, protocol.RunQueued, protocol.RunStarting, ""), "conflict")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunStarting, ""), "conflict")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerB, runID, second.ID, protocol.RunQueued, protocol.RunStarting, ""), "not_found")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, "", protocol.RunQueued, protocol.RunStarting, ""), "invalid_request")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunState("bogus"), protocol.RunStarting, ""), "invalid_request")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunQueued, protocol.RunState("bogus"), ""), "invalid_request")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunQueued, protocol.RunWaitingApproval, ""), "not_available")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunQueued, protocol.RunParked, ""), "not_available")

	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("starting->running: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunRunning, ""); err != nil {
		t.Fatalf("相同狀態應為 no-op: %v", err)
	}
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunWaitingApproval, ""), "not_available")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunParked, ""), "not_available")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunCompleted, ""), "conflict")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunCancelled, ""), "conflict")
	requireProtocolError(t, f.repo.Transition(f.ctx, ownerA, runID, "att_missing", protocol.RunRunning, protocol.RunFailed, ""), "conflict")

	if err := f.repo.Transition(f.ctx, ownerA, runID, second.ID, protocol.RunRunning, protocol.RunFailed, "engine_error"); err != nil {
		t.Fatalf("running->failed: %v", err)
	}
	got, err := f.repo.Get(f.ctx, ownerA, runID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.State != protocol.RunFailed || got.ErrorCode != "engine_error" || got.CurrentAttemptID != second.ID {
		t.Fatalf("失敗後 run 不符: %+v", got)
	}
	if state := f.attemptState(t, ownerA, runID, second.ID); state != string(protocol.RunFailed) {
		t.Fatalf("attempt 應為 failed，得到 %s", state)
	}
}

func TestAttemptResultPersistedAndDeduplicated(t *testing.T) {
	f := newFixture(t)

	run, first := f.startRun(t, ownerA, roomID, "msg_1", 1, "bot_a")
	result := protocol.UsageRecord{
		Source:     "engine",
		Model:      "model_a",
		Purpose:    "run",
		Runs:       1,
		RunSeconds: 12,
		TokensIn:   100,
		TokensOut:  50,
	}
	if err := f.repo.RecordAttemptResult(f.ctx, ownerA, run.ID, first.ID, result); err != nil {
		t.Fatalf("RecordAttemptResult: %v", err)
	}
	records, err := f.repo.UsageRecords(f.ctx, ownerA, run.ID)
	if err != nil {
		t.Fatalf("UsageRecords: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("預期 1 筆用量，得到 %d", len(records))
	}
	if records[0].ReceiptID != "rcp_usage_"+first.ID || records[0].UserID != ownerA ||
		records[0].BotID != "bot_a" || records[0].Source != "engine" ||
		records[0].Model != "model_a" || records[0].Purpose != "run" ||
		records[0].Runs != 1 || records[0].RunSeconds != 12 ||
		records[0].TokensIn != 100 || records[0].TokensOut != 50 {
		t.Fatalf("用量紀錄欄位不符: %+v", records[0])
	}

	if err := f.repo.RecordAttemptResult(f.ctx, ownerA, run.ID, first.ID, result); err != nil {
		t.Fatalf("相同用量重送應 no-op: %v", err)
	}
	tokensIn, tokensOut := f.runTokens(t, ownerA, run.ID)
	if tokensIn != 100 || tokensOut != 50 {
		t.Fatalf("重送不可重複累加，得到 %d/%d", tokensIn, tokensOut)
	}

	changed := result
	changed.TokensIn = 999
	requireProtocolError(t, f.repo.RecordAttemptResult(f.ctx, ownerA, run.ID, first.ID, changed), "conflict")
	tokensIn, tokensOut = f.runTokens(t, ownerA, run.ID)
	if tokensIn != 100 || tokensOut != 50 {
		t.Fatalf("衝突不可改動用量，得到 %d/%d", tokensIn, tokensOut)
	}

	requireProtocolError(t, f.repo.RecordAttemptResult(f.ctx, ownerB, run.ID, first.ID, result), "not_found")
	requireProtocolError(t, f.repo.RecordAttemptResult(f.ctx, ownerA, run.ID, "att_missing", result), "not_found")
	otherRecords, err := f.repo.UsageRecords(f.ctx, ownerB, run.ID)
	if err != nil {
		t.Fatalf("UsageRecords(其他擁有者): %v", err)
	}
	if len(otherRecords) != 0 {
		t.Fatalf("其他擁有者不應看到用量，得到 %d", len(otherRecords))
	}

	if err := f.repo.Transition(f.ctx, ownerA, run.ID, first.ID, protocol.RunRunning, protocol.RunInterrupted, "worker_unavailable"); err != nil {
		t.Fatalf("running->interrupted: %v", err)
	}
	second, err := f.repo.BeginAttempt(f.ctx, ownerA, run.ID, protocol.ResumeIntent{ClientID: "cid_1", ExpectedAttemptID: first.ID})
	if err != nil {
		t.Fatalf("BeginAttempt 續跑: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, run.ID, second.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, run.ID, second.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("starting->running: %v", err)
	}
	secondResult := protocol.UsageRecord{
		ReceiptID:  "rcp_custom_2",
		Source:     "engine",
		Model:      "model_b",
		Purpose:    "resume",
		Runs:       1,
		RunSeconds: 5,
		TokensIn:   30,
		TokensOut:  20,
	}
	if err := f.repo.RecordAttemptResult(f.ctx, ownerA, run.ID, second.ID, secondResult); err != nil {
		t.Fatalf("RecordAttemptResult 第二次: %v", err)
	}
	records, err = f.repo.UsageRecords(f.ctx, ownerA, run.ID)
	if err != nil {
		t.Fatalf("UsageRecords: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("預期 2 筆用量，得到 %d", len(records))
	}
	if records[0].ReceiptID != "rcp_usage_"+first.ID || records[1].ReceiptID != "rcp_custom_2" ||
		records[1].UserID != ownerA || records[1].BotID != "bot_a" {
		t.Fatalf("第二次用量紀錄不符: %+v", records[1])
	}
	tokensIn, tokensOut = f.runTokens(t, ownerA, run.ID)
	if tokensIn != 130 || tokensOut != 70 {
		t.Fatalf("run 用量應累加為 130/70，得到 %d/%d", tokensIn, tokensOut)
	}
}

func TestActiveRunsBatchAndOwnership(t *testing.T) {
	fixture := newFixture(t)
	active := fixture.trigger(t, ownerA, "room_active", "msg_active", 1, "bot_1")[0]
	completed := fixture.trigger(t, ownerA, "room_completed", "msg_completed", 1, "bot_1")[0]
	if err := fixture.db.Write(fixture.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fixture.ctx, `UPDATE orchestrator_runs SET state = ? WHERE id = ?`, protocol.RunCompleted, completed.ID)
		return err
	}); err != nil {
		t.Fatalf("更新完成狀態: %v", err)
	}
	fixture.trigger(t, ownerB, "room_other", "msg_other", 1, "bot_2")

	got, err := fixture.repo.ActiveRuns(fixture.ctx, ownerA, []string{"room_active", "room_completed", "room_other"})
	if err != nil {
		t.Fatalf("ActiveRuns: %v", err)
	}
	if len(got) != 1 || got["room_active"].ID != active.ID || got["room_active"].Status != protocol.RunQueued {
		t.Fatalf("ActiveRuns 結果=%+v", got)
	}
	if _, ok := got["room_completed"]; ok {
		t.Fatal("完成狀態不應出現在活動 run")
	}
	if _, ok := got["room_other"]; ok {
		t.Fatal("不得回傳別人的 run")
	}
}
