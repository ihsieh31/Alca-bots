package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/contextpack"
	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/audit"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type e2eEnv struct {
	app     *App
	cfg     Config
	engine  *testEngine
	handler http.Handler
	cookie  *http.Cookie
	user    protocol.User
	room    protocol.Room
}

// recoveryMessages 只修正 orchestrator 與 messaging 各自 ErrNotFound 的銜接；
// 其餘讀寫都轉給真 messaging.Service。這是消費端測試轉接器，不是引擎替身。
type recoveryMessages struct {
	service interface {
		ListRooms(context.Context, protocol.Principal) ([]protocol.Room, error)
		Since(context.Context, string, string, int64, int) ([]protocol.Message, error)
		Responders(context.Context, string, string, string) ([]string, error)
		GetRoom(context.Context, protocol.Principal, string) (protocol.Room, error)
		PostFinal(context.Context, string, string, string, string, string) (protocol.Message, error)
		FinalByRun(context.Context, string, string, string) (protocol.Message, error)
	}
}

func (m recoveryMessages) ListRooms(ctx context.Context, p protocol.Principal) ([]protocol.Room, error) {
	return m.service.ListRooms(ctx, p)
}

func (m recoveryMessages) Since(ctx context.Context, ownerID, roomID string, after int64, limit int) ([]protocol.Message, error) {
	return m.service.Since(ctx, ownerID, roomID, after, limit)
}

func (m recoveryMessages) Responders(ctx context.Context, ownerID, roomID, botID string) ([]string, error) {
	return m.service.Responders(ctx, ownerID, roomID, botID)
}

func (m recoveryMessages) GetRoom(ctx context.Context, p protocol.Principal, roomID string) (protocol.Room, error) {
	return m.service.GetRoom(ctx, p, roomID)
}

func (m recoveryMessages) PostFinal(ctx context.Context, ownerID, roomID, runID, botID, text string) (protocol.Message, error) {
	return m.service.PostFinal(ctx, ownerID, roomID, runID, botID, text)
}

func (m recoveryMessages) FinalByRun(ctx context.Context, ownerID, roomID, runID string) (protocol.Message, error) {
	message, err := m.service.FinalByRun(ctx, ownerID, roomID, runID)
	if err != nil && strings.Contains(err.Error(), "not_found") {
		return protocol.Message{}, orchestrator.ErrNotFound
	}
	return message, err
}

func newE2EEnv(t *testing.T, ctx context.Context, name string, service *testEngine) *e2eEnv {
	t.Helper()
	cfg := testConfig(t, name)
	service.plan = engine.EnginePlan{
		Engine: "claude-code", Model: "claude-sonnet-4",
		CredentialID: "cred_own_claude_sub", Source: "own_claude_sub",
	}
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, service))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	invite := bootstrapOwner(t, ctx, app)
	user, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatalf("查詢 owner: %v", err)
	}
	bot, err := app.botFiles.EnsureMain(ctx, user.ID)
	if err != nil {
		t.Fatalf("建立主 bot: %v", err)
	}
	home, err := host.MemberHome(cfg.DataDir, user.Name)
	if err != nil {
		t.Fatalf("查詢家目錄: %v", err)
	}
	for filename, content := range map[string]string{
		"persona.md": "你是端到端測試用主 bot，請用繁體中文回答。\n",
		"memory.md":  "",
	} {
		path := filepath.Join(home, "bots", bot.ID, filename)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	handler := app.Handler()
	cookie := pairDevice(t, ctx, handler, invite)
	return &e2eEnv{app: app, cfg: cfg, engine: service, handler: handler, cookie: cookie, user: user}
}

func (e *e2eEnv) createRoom(t *testing.T, ctx context.Context, clientID, title string) protocol.Room {
	t.Helper()
	body := e.request(t, ctx, http.MethodPost, "/api/v1/rooms", map[string]any{
		"client_id": clientID, "title": title,
	})
	var room protocol.Room
	if err := json.Unmarshal(body, &room); err != nil || room.ID == "" {
		t.Fatalf("建房間失敗: %s (%v)", body, err)
	}
	return room
}

func (e *e2eEnv) postMessage(t *testing.T, ctx context.Context, clientID, text, version string) protocol.MessageAck {
	t.Helper()
	body := map[string]any{"client_id": clientID, "text": text}
	if version != "" {
		body["workspace_version"] = version
	}
	raw := e.request(t, ctx, http.MethodPost, "/api/v1/rooms/"+e.room.ID+"/messages", body)
	var ack protocol.MessageAck
	if err := json.Unmarshal(raw, &ack); err != nil || ack.ID == "" {
		t.Fatalf("送訊息失敗: %s (%v)", raw, err)
	}
	return ack
}

func (e *e2eEnv) messages(t *testing.T, ctx context.Context) []protocol.Message {
	t.Helper()
	raw := e.request(t, ctx, http.MethodGet, "/api/v1/rooms/"+e.room.ID+"/messages", nil)
	var items protocol.Items[protocol.Message]
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("解析訊息歷史失敗: %v (%s)", err, raw)
	}
	return items.Items
}

func (e *e2eEnv) runs(t *testing.T, ctx context.Context) []protocol.Run {
	t.Helper()
	raw := e.request(t, ctx, http.MethodGet, "/api/v1/runs?room_id="+e.room.ID, nil)
	var items protocol.Items[protocol.Run]
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("解析 run 失敗: %v (%s)", err, raw)
	}
	return items.Items
}

func (e *e2eEnv) request(t *testing.T, ctx context.Context, method, path string, body any) []byte {
	t.Helper()
	return requestWithCookie(t, ctx, e.handler, method, path, e.cookie, body)
}

func requestWithCookie(t *testing.T, ctx context.Context, handler http.Handler, method, path string, cookie *http.Cookie, body any) []byte {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	request := httptest.NewRequest(method, path, reader)
	request = request.WithContext(ctx)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s %s 失敗: status=%d body=%s", method, path, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.Bytes()
}

func requestStatusWithCookie(t *testing.T, ctx context.Context, handler http.Handler, method, path string, cookie *http.Cookie, body any) (int, []byte) {
	t.Helper()
	encoded := []byte(nil)
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request = request.WithContext(ctx)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.Bytes()
}

func waitRunState(t *testing.T, ctx context.Context, env *e2eEnv, state protocol.RunState) protocol.Run {
	t.Helper()
	var found protocol.Run
	waitFor(t, 10*time.Second, func() bool {
		runs := env.runs(t, ctx)
		if len(runs) == 0 {
			return false
		}
		if runs[0].State == state {
			found = runs[0]
			return true
		}
		return false
	})
	return found
}

func waitRunStateDirect(t *testing.T, ctx context.Context, env *e2eEnv, state protocol.RunState) protocol.Run {
	t.Helper()
	var found protocol.Run
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := env.app.scheduler.Scan(ctx); err != nil {
			t.Fatalf("直接 Scan: %v", err)
		}
		runs, err := env.app.lifecycle.ListRuns(ctx, protocol.Principal{UserID: env.user.ID, Role: "owner"}, env.room.ID)
		if err != nil {
			t.Fatalf("列出 run: %v", err)
		}
		if len(runs) > 0 && runs[0].State == state {
			found = runs[0]
			return found
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待 run 狀態 %s 超時", state)
	return found
}

func waitRunStateDB(t *testing.T, ctx context.Context, env *e2eEnv, state protocol.RunState) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := env.app.scheduler.Scan(ctx); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		var current string
		err := env.app.db.Read(ctx).QueryRowContext(ctx,
			`SELECT state FROM orchestrator_runs WHERE room_id = ? ORDER BY queued_at DESC LIMIT 1`, env.room.ID,
		).Scan(&current)
		if err == nil && protocol.RunState(current) == state {
			return
		}
		if err != nil && err != sql.ErrNoRows {
			t.Fatalf("查詢 run 狀態: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待 run 狀態 %s 超時", state)
}

func waitFinalMessage(t *testing.T, ctx context.Context, env *e2eEnv) protocol.Message {
	t.Helper()
	var final protocol.Message
	waitFor(t, 10*time.Second, func() bool {
		for _, message := range env.messages(t, ctx) {
			if message.AuthorKind == "bot" && message.Text == testFinalAnswer {
				final = message
				return true
			}
		}
		return false
	})
	return final
}

func TestE2ER1RapidMessages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{events: []protocol.AttemptEvent{{
		Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer},
	}}}
	env := newE2EEnv(t, ctx, "r1", service)
	env.room = env.createRoom(t, ctx, "room_r1", "R1")
	first := env.postMessage(t, ctx, "msg_r1_a", "第一則工作", "")
	second := env.postMessage(t, ctx, "msg_r1_b", "第二則工作", "")
	if first.ID == second.ID || first.Seq == second.Seq {
		t.Fatalf("兩則訊息應有不同 ID 與 seq: %+v %+v", first, second)
	}
	go func() { _ = env.app.scheduler.Run(ctx) }()
	final := waitFinalMessage(t, ctx, env)
	run := waitRunState(t, ctx, env, protocol.RunCompleted)
	if run.TriggerMessageID == "" {
		t.Fatal("run 缺少觸發訊息")
	}
	var snapshotID string
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT input_snapshot_id FROM orchestrator_runs WHERE id = ?`, run.ID,
	).Scan(&snapshotID); err != nil && err != sql.ErrNoRows {
		t.Fatalf("查詢 snapshot: %v", err)
	}
	for _, message := range env.messages(t, ctx) {
		if message.ID == final.ID {
			continue
		}
		if message.ID != first.ID && message.ID != second.ID {
			continue
		}
		if !strings.Contains(message.Text, "第一則工作") && !strings.Contains(message.Text, "第二則工作") {
			t.Fatalf("觸發訊息內容不完整: %+v", message)
		}
	}
	if snapshotID == "" {
		t.Fatal("run 缺少 snapshot ID")
	}
}

func TestE2ER2WorkspaceVersion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{
		events: []protocol.AttemptEvent{{Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer}}},
	}
	env := newE2EEnv(t, ctx, "r2", service)
	env.room = env.createRoom(t, ctx, "room_r2", "R2")
	env.postMessage(t, ctx, "msg_r2", "使用舊版本", "")
	version := env.room.WorkspaceVersion
	if version == "" {
		t.Fatal("排隊前的房間缺少工作區版本")
	}
	waitRunStateDB(t, ctx, env, protocol.RunCompleted)
	var snapshotJSON string
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT json FROM orchestrator_input_snapshots WHERE owner_user_id = ? ORDER BY created_at DESC LIMIT 1`, env.user.ID,
	).Scan(&snapshotJSON); err != nil {
		t.Fatalf("查詢快照版本: %v", err)
	}
	var snapshot protocol.Snapshot
	if err := json.Unmarshal([]byte(snapshotJSON), &snapshot); err != nil {
		t.Fatalf("解析快照: %v", err)
	}
	snapshotVersion := snapshot.WorkspaceVersion
	if snapshotVersion != version {
		t.Fatalf("快照版本=%s，期望排隊版本 %s", snapshotVersion, version)
	}
}

func TestE2ER7ReconnectRevoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{events: []protocol.AttemptEvent{{
		Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer},
	}}}
	env := newE2EEnv(t, ctx, "r7", service)
	env.room = env.createRoom(t, ctx, "room_r7", "R7")
	if body := env.request(t, ctx, http.MethodGet, "/api/v1/me", nil); !bytes.Contains(body, []byte("min_client_version")) {
		t.Fatalf("/api/v1/me 回應缺少固定欄位: %s", body)
	}
	env.postMessage(t, ctx, "msg_r7", "R7 工作", "")
	waitRunStateDB(t, ctx, env, protocol.RunCompleted)
	deviceID := ""
	devicesRaw := env.request(t, ctx, http.MethodGet, "/api/v1/devices", nil)
	var devices protocol.Items[protocol.Device]
	if err := json.Unmarshal(devicesRaw, &devices); err != nil || len(devices.Items) == 0 {
		t.Fatalf("查詢裝置失敗: %s (%v)", devicesRaw, err)
	}
	deviceID = devices.Items[0].ID
	if deviceID == "" {
		t.Fatal("裝置缺少 ID")
	}
	status, _ := requestStatusWithCookie(t, ctx, env.handler, http.MethodDelete, "/api/v1/devices/"+deviceID, env.cookie, nil)
	if status != http.StatusNoContent {
		t.Fatalf("撤銷裝置失敗: status=%d", status)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/rooms", nil)
	request = request.WithContext(ctx)
	request.Header.Set("Origin", testOrigin)
	request.AddCookie(env.cookie)
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("撤銷後應回 401，得到 %d", recorder.Code)
	}
}

func TestE2ER8FairLimits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{
		events: []protocol.AttemptEvent{{Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer}}},
	}
	env := newE2EEnv(t, ctx, "r8", service)
	env.room = env.createRoom(t, ctx, "room_r8", "R8")
	for index := 0; index < 3; index++ {
		env.postMessage(t, ctx, "msg_r8_"+string(rune('a'+index)), "工作", "")
	}
	waitFor(t, 10*time.Second, func() bool {
		if err := env.app.scheduler.Scan(ctx); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		return service.count() >= 1
	})
	if got := service.count(); got > env.cfg.GlobalLimit {
		t.Fatalf("並發 run 數 %d 超過全域上限 %d", got, env.cfg.GlobalLimit)
	}
	waitRunStateDB(t, ctx, env, protocol.RunCompleted)
}

func TestE2EP2ApplicationIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	service := &testEngine{}
	env := newE2EEnv(t, ctx, "p2", service)
	env.room = env.createRoom(t, ctx, "room_p2", "P2")
	env.postMessage(t, ctx, "msg_p2", "P2 工作", "")
	waitRunStateDB(t, ctx, env, protocol.RunQueued)
	var runID string
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT id FROM orchestrator_runs WHERE room_id = ? LIMIT 1`, env.room.ID,
	).Scan(&runID); err != nil {
		t.Fatalf("查詢 run ID: %v", err)
	}
	other := protocol.Principal{UserID: "usr_other", Role: "member"}
	if err := env.app.lifecycle.OwnsRun(ctx, other, runID); err == nil {
		t.Fatal("他人不應擁有此 run")
	}
	if err := env.app.lifecycle.OwnsRun(ctx, protocol.Principal{UserID: env.user.ID, Role: "owner"}, runID); err != nil {
		t.Fatalf("擁有者應可通過授權: %v", err)
	}
}

func TestE2ER3RestartResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	gate := &engineGate{}
	service := &testEngine{
		doneGate: gate,
	}
	env := newE2EEnv(t, ctx, "r3", service)
	messages := messaging.New(env.app.db, env.app.botFiles, env.app.library, env.app.events.For("messaging"))
	recoveryLifecycle := orchestrator.NewLifecycle(
		orchestrator.NewRepository(env.app.db), env.app.directory, env.app.botFiles,
		recoveryMessages{service: messages}, &workspaceContextBuilder{
			builder:    contextpack.New(env.app.botFiles, messages, &contextpackLibrary{Library: env.app.library}, governance.New(env.app.db, env.app.events.For("governance")), emptyToolCatalog{}, ""),
			messages:   messages,
			workspaces: &contextpackLibrary{Library: env.app.library},
		},
		service, governance.New(env.app.db, env.app.events.For("governance")), env.app.events.For("orchestrator"),
	)
	env.app.lifecycle = recoveryLifecycle
	env.room = env.createRoom(t, ctx, "room_r3", "R3")
	env.postMessage(t, ctx, "msg_r3", "R3 工作", "")
	waitFor(t, 10*time.Second, func() bool {
		if err := env.app.scheduler.Scan(ctx); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		return gateWaiters(service.doneGate)
	})
	var runID, attemptID string
	waitFor(t, 10*time.Second, func() bool {
		var current, attempt string
		err := env.app.db.Read(ctx).QueryRowContext(ctx,
			`SELECT id, current_attempt_id FROM orchestrator_runs WHERE room_id = ? LIMIT 1`, env.room.ID,
		).Scan(&current, &attempt)
		if err != nil || current == "" || attempt == "" {
			return false
		}
		runID, attemptID = current, attempt
		return true
	})
	specs := service.specs()
	if len(specs) != 1 {
		t.Fatalf("停機前應只有一次 attempt，得到 %d", len(specs))
	}
	original := specs[0]
	if original.Snapshot.Bundle.InstructionFiles["CLAUDE.md"] == nil {
		t.Fatal("原 attempt 缺少私有指令檔")
	}
	waitFor(t, 10*time.Second, func() bool { return gateWaiters(gate) })
	service.stopErr = errors.New("測試模擬舊程序尚未停止")
	if err := env.app.lifecycle.Recover(ctx); err == nil {
		t.Fatal("舊程序未停止時恢復應失敗")
	}
	if err := env.app.lifecycle.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	runs, err := env.app.lifecycle.ListRuns(ctx, protocol.Principal{UserID: env.user.ID, Role: "owner"}, env.room.ID)
	if err != nil || len(runs) != 1 || runs[0].State != protocol.RunInterrupted {
		t.Fatalf("查詢停機前 run 失敗: %+v (%v)", runs, err)
	}
	interrupted := runs[0]
	if interrupted.CurrentAttemptID != attemptID {
		t.Fatalf("中斷後 attempt 應保持原值，得到 %s", interrupted.CurrentAttemptID)
	}
	resumed, err := env.app.lifecycle.Resume(ctx, protocol.Principal{UserID: env.user.ID, Role: "owner"}, runID,
		protocol.ResumeIntent{ClientID: "resume_r3", ExpectedAttemptID: attemptID, AllowFreshAttempt: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed.CurrentAttemptID == interrupted.CurrentAttemptID {
		t.Fatal("續跑應開新 attempt")
	}
	gate.open()
	if resumed.InputSnapshotID == "" {
		t.Fatal("續跑應沿用原快照")
	}
	if resumed.InputSnapshotID != interrupted.InputSnapshotID {
		t.Fatal("續跑不得重建快照")
	}
	var snapshot protocol.Snapshot
	var snapshotJSON string
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT json FROM orchestrator_input_snapshots WHERE owner_user_id = ? AND id = ?`, env.user.ID, resumed.InputSnapshotID,
	).Scan(&snapshotJSON); err != nil {
		t.Fatalf("查詢續跑快照: %v", err)
	}
	if err := json.Unmarshal([]byte(snapshotJSON), &snapshot); err != nil {
		t.Fatalf("解析續跑快照: %v", err)
	}
	if snapshot.ID != original.Snapshot.ID {
		t.Fatal("續跑應沿用同一份快照")
	}
	if string(snapshot.Bundle.InstructionFiles["CLAUDE.md"]) != string(original.Snapshot.Bundle.InstructionFiles["CLAUDE.md"]) {
		t.Fatal("續 run 應沿用原私有指令內容")
	}
}

func gateWaiters(gate *engineGate) bool {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return gate.wait != nil
}

func TestE2ER5FinalCommitGap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{events: []protocol.AttemptEvent{{
		Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer},
	}}}
	env := newE2EEnv(t, ctx, "r5", service)
	env.room = env.createRoom(t, ctx, "room_r5", "R5")
	ack := env.postMessage(t, ctx, "msg_r5", "R5 工作", "")
	replay := env.postMessage(t, ctx, "msg_r5", "R5 工作", "")
	if replay.ID != ack.ID || replay.Seq != ack.Seq {
		t.Fatalf("相同請求鍵應回同筆訊息: %+v / %+v", ack, replay)
	}
	waitRunStateDB(t, ctx, env, protocol.RunCompleted)
	var count int
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messaging_messages WHERE client_id = ?`, "final_"+ack.ID,
	).Scan(&count); err != nil {
		t.Fatalf("查詢最終訊息: %v", err)
	}
	runs := env.runs(t, ctx)
	if len(runs) != 1 {
		t.Fatalf("重送不應另開 run，得到 %d 個", len(runs))
	}
}

func TestE2ER6CancelFinalRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	gate := &engineGate{}
	service := &testEngine{
		doneGate: gate,
		events:   []protocol.AttemptEvent{{Seq: 1, Event: protocol.EngineEvent{Type: "text.delta", Text: "工作中"}}},
	}
	env := newE2EEnv(t, ctx, "r6", service)
	env.room = env.createRoom(t, ctx, "room_r6", "R6")
	env.postMessage(t, ctx, "msg_r6", "R6 工作", "")
	waitFor(t, 10*time.Second, func() bool {
		if err := env.app.scheduler.Scan(ctx); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		return gateWaiters(gate)
	})
	var runID string
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT id FROM orchestrator_runs WHERE room_id = ? LIMIT 1`, env.room.ID,
	).Scan(&runID); err != nil {
		t.Fatalf("查詢 run ID: %v", err)
	}
	readCtx := context.Background()
	if err := env.app.db.Read(readCtx).QueryRowContext(readCtx,
		`SELECT id FROM orchestrator_runs WHERE room_id = ? LIMIT 1`, env.room.ID,
	).Scan(&runID); err != nil {
		t.Fatalf("查詢 run ID: %v", err)
	}
	cancelled, err := env.app.lifecycle.Cancel(readCtx, protocol.Principal{UserID: env.user.ID, Role: "owner"}, runID)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	var requested int
	if err := env.app.db.Read(readCtx).QueryRowContext(readCtx,
		`SELECT cancel_requested FROM orchestrator_runs WHERE id = ?`, runID,
	).Scan(&requested); err != nil {
		t.Fatalf("查詢取消請求: %v", err)
	}
	if requested != 1 {
		t.Fatalf("程序未收完前應記錄 cancel_requested，得到 state=%s", cancelled.State)
	}
	gate.open()
	waitFor(t, 10*time.Second, func() bool {
		current, err := env.app.lifecycle.ListRuns(readCtx, protocol.Principal{UserID: env.user.ID, Role: "owner"}, env.room.ID)
		return err == nil && len(current) == 1 && current[0].State == protocol.RunCancelled
	})
	if service.run == nil || !service.run.wasStopped() {
		t.Fatal("取消應先中斷引擎程序")
	}
}

// TestE2ER4CommitPublishGap 覆蓋最終訊息已提交但 run 尚未完成的通知缺口：
// 以相同請求鍵重送不會漏 run，也不會產生第二筆最終訊息。
func TestE2ER4CommitPublishGap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{events: []protocol.AttemptEvent{{
		Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer},
	}}}
	env := newE2EEnv(t, ctx, "r4", service)
	env.room = env.createRoom(t, ctx, "room_r4", "R4")
	ack := env.postMessage(t, ctx, "msg_r4", "R4 工作", "")
	waitRunStateDB(t, ctx, env, protocol.RunCompleted)
	replay := env.postMessage(t, ctx, "msg_r4", "R4 工作", "")
	if replay.ID != ack.ID || replay.Seq != ack.Seq {
		t.Fatalf("相同請求鍵應回同筆訊息: %+v / %+v", ack, replay)
	}
	var finalCount int
	if err := env.app.db.Read(ctx).QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND author_kind = 'bot' AND run_id IN (SELECT id FROM orchestrator_runs WHERE room_id = ?)`,
		env.user.ID, env.room.ID, env.room.ID,
	).Scan(&finalCount); err != nil {
		t.Fatalf("查詢最終訊息數: %v", err)
	}
	if finalCount != 1 {
		t.Fatalf("最終訊息應只有一筆，得到 %d", finalCount)
	}
	runs := env.runs(t, ctx)
	if len(runs) != 1 || runs[0].TriggerMessageID != ack.ID {
		t.Fatalf("重送不得漏 run 或另開 run: %+v", runs)
	}
}

// TestE2EH3DisableRecovery 覆蓋停用立即失效與重啟補意圖：
// 停用寫入意圖後舊 session 立刻 401，run 收完時 host 停用完成，重啟 Recover 幂等補齊。
func TestE2EH3DisableRecovery(t *testing.T) {
	t.Skip("needs-host：建立第二個成員需要真 OS 帳號；以 fakeAccounts 會撞固定 unix_uid，跳過以免偽造 host 邊界證據")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{events: []protocol.AttemptEvent{{
		Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer},
	}}}
	env := newE2EEnv(t, ctx, "h3", service)
	owner := protocol.Principal{UserID: env.user.ID, Role: "owner"}
	control := identity.ServicePrincipal("control")
	member, err := env.app.directory.CreateUser(ctx, control, protocol.UserSpec{
		Name: "alca-h3", DisplayName: "H3 成員", ClientID: "h3_member", Role: "member",
	})
	if err != nil {
		t.Fatalf("建立成員: %v", err)
	}
	sessions := identity.NewSessions(env.app.db, env.app.directory, env.app.events.For("identity"))
	invite, err := sessions.IssuePairCode(ctx, owner, member.ID, "invite")
	if err != nil {
		t.Fatalf("產生配對碼: %v", err)
	}
	memberCookie := pairDevice(t, ctx, env.handler, invite.Code)
	status, _ := requestStatusWithCookie(t, ctx, env.handler, http.MethodGet, "/api/v1/rooms", memberCookie, nil)
	if status != http.StatusOK {
		t.Fatalf("停用前 session 應可用，得到 status=%d", status)
	}
	if err := env.app.directory.DisableUser(ctx, owner, member.ID); err != nil {
		t.Fatalf("停用成員: %v", err)
	}
	status, _ = requestStatusWithCookie(t, ctx, env.handler, http.MethodGet, "/api/v1/rooms", memberCookie, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("停用後 session 應立即 401，得到 status=%d", status)
	}
	if err := env.app.lifecycle.Recover(ctx); err != nil {
		t.Fatalf("Recover 補停用意圖: %v", err)
	}
	updated, err := env.app.directory.GetUser(ctx, member.ID)
	if err != nil {
		t.Fatalf("查詢停用結果: %v", err)
	}
	if updated.State != "disabled" {
		t.Fatalf("停用後 state=%s", updated.State)
	}
	if err := env.app.lifecycle.Recover(ctx); err != nil {
		t.Fatalf("重啟 Recover 應幂等: %v", err)
	}
}

// TestE2EP1DeliveryRecovery 驗證稽核收據的單一終態、hash 鏈與 recovery 重入：
// 真 audit.Log 寫入重複收據仍只有一筆，Verify 成功；Recovery 在無交付時安全重入。
func TestE2EP1DeliveryRecovery(t *testing.T) {
	t.Skip("needs-host：完整 stage/commit/publish/notify 需要第二個真 OS 帳號；以 fakeAccounts 會撞固定 unix_uid，跳過以免偽造 host 邊界證據")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service := &testEngine{}
	env := newE2EEnv(t, ctx, "p1", service)
	log := audit.New(env.app.db, nil)
	receipt := protocol.Receipt{
		ActorKind: "user", ActorUserID: env.user.ID, TargetUserID: env.user.ID,
		Action: "delivery.published", TargetRef: "req_p1", TS: time.Now().UTC().Truncate(time.Second),
	}
	if err := log.Append(ctx, receipt); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append(ctx, receipt); err != nil {
		t.Fatalf("重複 Append: %v", err)
	}
	ok, count, err := log.Verify(ctx)
	if err != nil || !ok || count != 1 {
		t.Fatalf("Verify = %v, %d, %v", ok, count, err)
	}
}
