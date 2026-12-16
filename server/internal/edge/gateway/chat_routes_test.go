package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type chatRoomCall struct {
	method    string
	principal protocol.Principal
	roomID    string
	clientID  string
	title     string
	version   string
	message   protocol.NewMessage
	before    int64
	limit     int
}

type chatMessagesStub struct {
	mu           sync.Mutex
	calls        []chatRoomCall
	rooms        []protocol.Room
	room         protocol.Room
	messages     []protocol.Message
	message      protocol.Message
	lastMessages map[string]protocol.RoomLastMessage
	roomErr      error
	postErr      error
	committed    chan struct{}
	release      chan struct{}
}

func (s *chatMessagesStub) record(call chatRoomCall) {
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
}

func (s *chatMessagesStub) callsFor(method string) []chatRoomCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]chatRoomCall, 0, len(s.calls))
	for _, call := range s.calls {
		if call.method == method {
			result = append(result, call)
		}
	}
	return result
}

func (s *chatMessagesStub) CreateRoom(_ context.Context, p protocol.Principal, clientID, title, version string) (protocol.Room, error) {
	s.record(chatRoomCall{method: "CreateRoom", principal: p, clientID: clientID, title: title, version: version})
	return s.room, nil
}

func (s *chatMessagesStub) ListRooms(_ context.Context, p protocol.Principal) ([]protocol.Room, error) {
	s.record(chatRoomCall{method: "ListRooms", principal: p})
	return s.rooms, nil
}

func (s *chatMessagesStub) GetRoom(_ context.Context, p protocol.Principal, roomID string) (protocol.Room, error) {
	s.record(chatRoomCall{method: "GetRoom", principal: p, roomID: roomID})
	return s.room, s.roomErr
}

func (s *chatMessagesStub) Post(_ context.Context, p protocol.Principal, roomID string, message protocol.NewMessage) (protocol.Message, error) {
	s.record(chatRoomCall{method: "Post", principal: p, roomID: roomID, message: message})
	if s.committed != nil {
		close(s.committed)
	}
	if s.release != nil {
		<-s.release
	}
	return s.message, s.postErr
}

func (s *chatMessagesStub) History(_ context.Context, p protocol.Principal, roomID string, before int64, limit int) ([]protocol.Message, error) {
	s.record(chatRoomCall{method: "History", principal: p, roomID: roomID, before: before, limit: limit})
	return s.messages, nil
}

func (s *chatMessagesStub) LastMessages(_ context.Context, _ string, _ []string) (map[string]protocol.RoomLastMessage, error) {
	return s.lastMessages, nil
}

type chatRunCall struct {
	method    string
	principal protocol.Principal
	runID     string
	roomID    string
	intent    protocol.ResumeIntent
}

type runsStub struct {
	mu      sync.Mutex
	calls   []chatRunCall
	run     protocol.Run
	items   []protocol.Run
	listErr error
	runErr  error
	active  map[string]protocol.RoomActiveRun
}

func (s *runsStub) record(call chatRunCall) {
	s.mu.Lock()
	s.calls = append(s.calls, call)
	s.mu.Unlock()
}

func (s *runsStub) callsFor(method string) []chatRunCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]chatRunCall, 0, len(s.calls))
	for _, call := range s.calls {
		if call.method == method {
			result = append(result, call)
		}
	}
	return result
}

func (s *runsStub) ListRuns(_ context.Context, p protocol.Principal, roomID string) ([]protocol.Run, error) {
	s.record(chatRunCall{method: "ListRuns", principal: p, roomID: roomID})
	return s.items, s.listErr
}

func (s *runsStub) GetRun(_ context.Context, p protocol.Principal, runID string) (protocol.Run, error) {
	s.record(chatRunCall{method: "GetRun", principal: p, runID: runID})
	return s.run, s.runErr
}

func (s *runsStub) ActiveRuns(_ context.Context, _ protocol.Principal, _ []string) (map[string]protocol.RoomActiveRun, error) {
	return s.active, nil
}

type botsStub struct {
	mu    sync.Mutex
	calls [][]string
}

func (s *botsStub) Names(_ context.Context, _ string, botIDs []string) (map[string]string, error) {
	s.mu.Lock()
	s.calls = append(s.calls, append([]string(nil), botIDs...))
	s.mu.Unlock()
	result := make(map[string]string, len(botIDs))
	for _, botID := range botIDs {
		result[botID] = "測試主 bot"
	}
	return result, nil
}

func (s *runsStub) Cancel(_ context.Context, p protocol.Principal, runID string) (protocol.Run, error) {
	s.record(chatRunCall{method: "Cancel", principal: p, runID: runID})
	return s.run, s.runErr
}

func (s *runsStub) Resume(_ context.Context, p protocol.Principal, runID string, intent protocol.ResumeIntent) (protocol.Run, error) {
	s.record(chatRunCall{method: "Resume", principal: p, runID: runID, intent: intent})
	return s.run, s.runErr
}

type chatEnv struct {
	*testEnv
	messages *chatMessagesStub
	runs     *runsStub
	bots     *botsStub
}

func newChatEnv(t *testing.T, auth *fakeAuth) *chatEnv {
	t.Helper()
	env := &chatEnv{
		messages: &chatMessagesStub{room: protocol.Room{ID: "room_own", OwnerID: "usr_owner"}},
		runs:     &runsStub{},
		bots:     &botsStub{},
	}
	base := newTestEnv(t, testOrigin, auth, func(t *testing.T, gw *gateway.Gateway) {
		t.Helper()
		if err := gateway.RegisterChat(gw, env.messages, env.runs, env.bots); err != nil {
			t.Fatalf("註冊 chat 路由: %v", err)
		}
	})
	env.testEnv = base
	return env
}

func chatRequest(env *chatEnv, method, path, token string, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Origin", testOrigin)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})
	}
	return req
}

func serveChat(env *chatEnv, method, path, token, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, chatRequest(env, method, path, token, body))
	return rec
}

func TestMessageAckOnlyAfterCommit(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)
	env.messages.committed = make(chan struct{})
	env.messages.release = make(chan struct{})
	env.messages.message = protocol.Message{ID: "msg_1", Seq: 7}

	var rec *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		rec = serveChat(env, http.MethodPost, "/api/v1/rooms/room_own/messages", "tok_owner",
			`{"client_id":"req_1","text":"開始工作"}`)
		close(done)
	}()

	select {
	case <-env.messages.committed:
	case <-time.After(2 * time.Second):
		t.Fatal("Post 未被呼叫")
	}
	select {
	case <-done:
		t.Fatal("用例尚未提交就回覆 ACK")
	default:
	}
	close(env.messages.release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("提交完成後仍未回覆")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("送出訊息狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	var ack protocol.MessageAck
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatalf("解析訊息回執: %v", err)
	}
	if ack.ID != "msg_1" || ack.Seq != 7 {
		t.Fatalf("訊息回執 = %+v, want id=msg_1 seq=7", ack)
	}
	if strings.Contains(rec.Body.String(), "開始工作") {
		t.Fatal("送出回應不應包含訊息內容")
	}
}

func TestMessageRetrySameIDAndSeq(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)
	env.messages.message = protocol.Message{ID: "msg_1", Seq: 3}

	body := `{"client_id":"req_1","text":"同一則"}`
	for i := 0; i < 2; i++ {
		rec := serveChat(env, http.MethodPost, "/api/v1/rooms/room_own/messages", "tok_owner", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次送出狀態 = %d, body=%q", i+1, rec.Code, rec.Body.String())
		}
		var ack protocol.MessageAck
		if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
			t.Fatalf("解析回執: %v", err)
		}
		if ack.ID != "msg_1" || ack.Seq != 3 {
			t.Fatalf("第 %d 次回執 = %+v", i+1, ack)
		}
	}
	calls := env.messages.callsFor("Post")
	if len(calls) != 2 {
		t.Fatalf("Post 呼叫次數 = %d, want 2", len(calls))
	}
	want := protocol.NewMessage{ClientID: "req_1", Text: "同一則"}
	for index, call := range calls {
		if call.message != want {
			t.Errorf("第 %d 次 Post 參數 = %+v, want %+v", index+1, call.message, want)
		}
	}
}

func TestOtherRoomAndRunReturn404(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)
	notFound := &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	env.messages.roomErr = notFound

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"訊息歷史", http.MethodGet, "/api/v1/rooms/room_other/messages", ""},
		{"run 清單", http.MethodGet, "/api/v1/runs?room_id=room_other", ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			rec := serveChat(env, testCase.method, testCase.path, "tok_owner", testCase.body)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("狀態 = %d, want 404; body=%q", rec.Code, rec.Body.String())
			}
			if got := decodeError(t, rec.Body.Bytes()); got.Code != "not_found" {
				t.Fatalf("錯誤碼 = %q, want not_found", got.Code)
			}
		})
	}
	if calls := env.runs.callsFor("ListRuns"); len(calls) != 0 {
		t.Fatalf("未授權房間仍呼叫 ListRuns %d 次", len(calls))
	}

	env.messages.roomErr = nil
	env.runs.runErr = notFound
	cases = []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"取消", http.MethodPost, "/api/v1/runs/run_other/cancel", `{}`},
		{"續跑", http.MethodPost, "/api/v1/runs/run_other/resume", `{"client_id":"req_1","expected_attempt_id":"att_1"}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			rec := serveChat(env, testCase.method, testCase.path, "tok_owner", testCase.body)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("狀態 = %d, want 404; body=%q", rec.Code, rec.Body.String())
			}
			if got := decodeError(t, rec.Body.Bytes()); got.Code != "not_found" {
				t.Fatalf("錯誤碼 = %q, want not_found", got.Code)
			}
		})
	}
}

func TestResumeExpectedAttemptAndConfirmation(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)

	rec := serveChat(env, http.MethodPost, "/api/v1/runs/run_1/resume", "tok_owner",
		`{"client_id":"req_1","expected_attempt_id":"att_1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("續跑狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	first := env.runs.callsFor("Resume")
	if len(first) != 1 {
		t.Fatalf("Resume 呼叫次數 = %d, want 1", len(first))
	}
	wantIntent := protocol.ResumeIntent{ClientID: "req_1", ExpectedAttemptID: "att_1"}
	if first[0].runID != "run_1" || first[0].intent != wantIntent {
		t.Fatalf("Resume 參數 = %+v, want run_1 與 %+v", first[0], wantIntent)
	}

	env.runs.runErr = &protocol.Error{
		Code:       "resume_confirmation_required",
		MessageKey: "errors.resume_confirmation_required",
		Detail:     map[string]string{"reason": "checkpoint_missing"},
	}
	rec = serveChat(env, http.MethodPost, "/api/v1/runs/run_1/resume", "tok_owner",
		`{"client_id":"req_1","expected_attempt_id":"att_1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("缺少 checkpoint 狀態 = %d, want 409; body=%q", rec.Code, rec.Body.String())
	}
	got := decodeError(t, rec.Body.Bytes())
	if got.Code != "resume_confirmation_required" || len(got.Detail) != 1 || got.Detail["reason"] != "checkpoint_missing" {
		t.Fatalf("確認錯誤 = %+v", got)
	}

	env.runs.runErr = nil
	env.runs.run = protocol.Run{ID: "run_1", State: protocol.RunQueued}
	rec = serveChat(env, http.MethodPost, "/api/v1/runs/run_1/resume", "tok_owner",
		`{"client_id":"req_1","expected_attempt_id":"att_1","allow_fresh_attempt":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("同意後續跑狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	all := env.runs.callsFor("Resume")
	if len(all) != 3 {
		t.Fatalf("Resume 呼叫次數 = %d, want 3", len(all))
	}
	wantIntent.AllowFreshAttempt = true
	if all[2].intent != wantIntent {
		t.Fatalf("第三次 Resume intent = %+v, want %+v", all[2].intent, wantIntent)
	}
}

func TestPaginationBoundaries(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)
	env.messages.messages = []protocol.Message{{ID: "msg_1", Seq: 1}}

	cases := []struct {
		name   string
		path   string
		before int64
		limit  int
		status int
	}{
		{"預設", "/api/v1/rooms/room_own/messages", 0, 50, http.StatusOK},
		{"上限", "/api/v1/rooms/room_own/messages?limit=200", 0, 200, http.StatusOK},
		{"超上限", "/api/v1/rooms/room_own/messages?limit=201", 0, 200, http.StatusOK},
		{"before 排他", "/api/v1/rooms/room_own/messages?before=42&limit=10", 42, 10, http.StatusOK},
		{"負數", "/api/v1/rooms/room_own/messages?before=-1", 0, 0, http.StatusBadRequest},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			rec := serveChat(env, http.MethodGet, testCase.path, "tok_owner", "")
			if rec.Code != testCase.status {
				t.Fatalf("狀態 = %d, want %d; body=%q", rec.Code, testCase.status, rec.Body.String())
			}
			if testCase.status != http.StatusOK {
				if got := decodeError(t, rec.Body.Bytes()); got.Code != "invalid_request" {
					t.Fatalf("錯誤碼 = %q, want invalid_request", got.Code)
				}
				return
			}
			var items protocol.Items[protocol.Message]
			if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
				t.Fatalf("解析歷史回應: %v", err)
			}
			if len(items.Items) != 1 || items.Items[0].ID != "msg_1" {
				t.Fatalf("歷史回應 = %+v", items.Items)
			}
			calls := env.messages.callsFor("History")
			last := calls[len(calls)-1]
			if last.before != testCase.before || last.limit != testCase.limit {
				t.Fatalf("History 參數 = before:%d limit:%d, want before:%d limit:%d",
					last.before, last.limit, testCase.before, testCase.limit)
			}
		})
	}
}

func TestRegisterChatRequiresDependencies(t *testing.T) {
	if err := gateway.RegisterChat(nil, &chatMessagesStub{}, &runsStub{}, &botsStub{}); err == nil {
		t.Fatal("缺少 Gateway 時應回報錯誤")
	}
	auth := newFakeAuth()
	env := newTestEnv(t, testOrigin, auth, nil)
	if err := gateway.RegisterChat(env.g, nil, &runsStub{}, &botsStub{}); err == nil {
		t.Fatal("缺少 messaging 時應回報錯誤")
	}
	if err := gateway.RegisterChat(env.g, &chatMessagesStub{}, nil, &botsStub{}); err == nil {
		t.Fatal("缺少 runs 時應回報錯誤")
	}
}

func TestChatRoutesRejectBadInput(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"建立房間缺欄位", http.MethodPost, "/api/v1/rooms", `{"title":""}`},
		{"訊息未知欄位", http.MethodPost, "/api/v1/rooms/room_own/messages", `{"client_id":"req_1","text":"hi","extra":1}`},
		{"取消帶欄位", http.MethodPost, "/api/v1/runs/run_1/cancel", `{"extra":1}`},
		{"續跑缺欄位", http.MethodPost, "/api/v1/runs/run_1/resume", `{}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			rec := serveChat(env, testCase.method, testCase.path, "tok_owner", testCase.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("狀態 = %d, want 400; body=%q", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRoomsProjectionUsesBatchData(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read", "room.post")
	env := newChatEnv(t, auth)
	messageTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	env.messages.rooms = []protocol.Room{
		{ID: "room_1", OwnerID: "usr_owner", LeadBotID: "bot_1"},
		{ID: "room_2", OwnerID: "usr_owner", LeadBotID: "bot_2"},
	}
	env.messages.lastMessages = map[string]protocol.RoomLastMessage{
		"room_1": {ID: "msg_1", AuthorKind: "bot", Preview: "最近回覆", CreatedAt: messageTime},
	}
	env.runs.active = map[string]protocol.RoomActiveRun{
		"room_2": {ID: "run_2", Status: protocol.RunRunning},
	}

	rec := serveChat(env, http.MethodGet, "/api/v1/rooms", "tok_owner", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	var response protocol.Items[protocol.Room]
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析房間列表: %v", err)
	}
	if len(response.Items) != 2 {
		t.Fatalf("房間數 = %d, want 2", len(response.Items))
	}
	if response.Items[0].LastMessage == nil || response.Items[0].LastMessage.Preview != "最近回覆" ||
		response.Items[0].LastMessage.CreatedAt != messageTime {
		t.Fatalf("room_1 last_message = %+v", response.Items[0].LastMessage)
	}
	if response.Items[0].BotName != "測試主 bot" || response.Items[0].ActiveRun != nil {
		t.Fatalf("room_1 投影 = %+v", response.Items[0])
	}
	if response.Items[1].LastMessage != nil || response.Items[1].ActiveRun == nil ||
		response.Items[1].ActiveRun.Status != protocol.RunRunning {
		t.Fatalf("room_2 投影 = %+v", response.Items[1])
	}
	if calls := env.messages.callsFor("ListRooms"); len(calls) != 1 {
		t.Fatalf("ListRooms 呼叫次數=%d", len(calls))
	}
	env.bots.mu.Lock()
	botCalls := append([][]string(nil), env.bots.calls...)
	env.bots.mu.Unlock()
	if len(botCalls) != 1 || len(botCalls[0]) != 2 || botCalls[0][0] != "bot_1" || botCalls[0][1] != "bot_2" {
		t.Fatalf("bot 名稱批次查詢=%+v，預期一次查兩個 ID", botCalls)
	}
}

func TestGetRunReturnsNotFoundAndOwnerProjection(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner", "room.read")
	env := newChatEnv(t, auth)
	env.runs.run = protocol.Run{ID: "run_1", State: protocol.RunQueued}

	rec := serveChat(env, http.MethodGet, "/api/v1/runs/run_1", "tok_owner", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	var got protocol.Run
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析 run: %v", err)
	}
	if got.ID != "run_1" || got.State != protocol.RunQueued {
		t.Fatalf("run 回應 = %+v", got)
	}
	calls := env.runs.callsFor("GetRun")
	if len(calls) != 1 || calls[0].runID != "run_1" || calls[0].principal.UserID != "usr_owner" {
		t.Fatalf("GetRun 呼叫 = %+v", calls)
	}

	env.runs.runErr = &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	rec = serveChat(env, http.MethodGet, "/api/v1/runs/run_other", "tok_owner", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("別人的 run 狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	if got := decodeError(t, rec.Body.Bytes()); got.Code != "not_found" {
		t.Fatalf("錯誤碼 = %q, want not_found", got.Code)
	}
}
