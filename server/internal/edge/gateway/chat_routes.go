package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const maxChatJSONBytes int64 = 64 << 10

// ChatMessages 是 T20 messaging 中房間與訊息的讀寫用例。
type ChatMessages interface {
	CreateRoom(context.Context, protocol.Principal, string, string, string) (protocol.Room, error)
	ListRooms(context.Context, protocol.Principal) ([]protocol.Room, error)
	GetRoom(context.Context, protocol.Principal, string) (protocol.Room, error)
	Post(context.Context, protocol.Principal, string, protocol.NewMessage) (protocol.Message, error)
	History(context.Context, protocol.Principal, string, int64, int) ([]protocol.Message, error)
	LastMessages(context.Context, string, []string) (map[string]protocol.RoomLastMessage, error)
}

// Runs 是 run 的查詢、取消與續跑用例；由 Timeline 注入，讓路由不依賴具體生命週期實作。
type Runs interface {
	ListRuns(context.Context, protocol.Principal, string) ([]protocol.Run, error)
	GetRun(context.Context, protocol.Principal, string) (protocol.Run, error)
	ActiveRuns(context.Context, protocol.Principal, []string) (map[string]protocol.RoomActiveRun, error)
	Cancel(context.Context, protocol.Principal, string) (protocol.Run, error)
	Resume(context.Context, protocol.Principal, string, protocol.ResumeIntent) (protocol.Run, error)
}

// Bots 只提供房間投影需要的 bot 顯示名稱；由 bots 模組實作。
type Bots interface {
	Names(context.Context, string, []string) (map[string]string, error)
}

type createRoomRequest struct {
	ClientID         string `json:"client_id"`
	Title            string `json:"title"`
	WorkspaceVersion string `json:"workspace_version,omitempty"`
}

// RegisterChat 註冊 M1 的房間、訊息與 run HTTP 路由。
func RegisterChat(g *Gateway, m ChatMessages, runs Runs, bots Bots) error {
	if g == nil || m == nil || runs == nil || bots == nil {
		return errors.New("gateway: RegisterChat 需要完整的用例依賴")
	}
	routes := []struct {
		method     string
		path       string
		capability string
		handler    func(http.ResponseWriter, *http.Request, protocol.Principal)
	}{
		{http.MethodGet, "/api/v1/rooms", "room.read", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleListRooms(w, r, m, runs, bots, p)
		}},
		{http.MethodPost, "/api/v1/rooms", "room.post", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleCreateRoom(w, r, m, p)
		}},
		{http.MethodGet, "/api/v1/rooms/{id}/messages", "room.read", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleMessageHistory(w, r, m, p)
		}},
		{http.MethodPost, "/api/v1/rooms/{id}/messages", "room.post", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handlePostMessage(w, r, m, p)
		}},
		{http.MethodGet, "/api/v1/runs", "room.read", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleListRuns(w, r, m, runs, p)
		}},
		{http.MethodGet, "/api/v1/runs/{id}", "room.read", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleGetRun(w, r, runs, p)
		}},
		{http.MethodPost, "/api/v1/runs/{id}/cancel", "room.post", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleCancelRun(w, r, runs, p)
		}},
		{http.MethodPost, "/api/v1/runs/{id}/resume", "room.post", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleResumeRun(w, r, runs, p)
		}},
	}
	for _, route := range routes {
		if err := g.Register(route.method, route.path, route.capability, route.handler); err != nil {
			return err
		}
	}
	return nil
}

func handleListRooms(w http.ResponseWriter, r *http.Request, m ChatMessages, runs Runs, bots Bots, principal protocol.Principal) {
	rooms, err := m.ListRooms(r.Context(), principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	if err := decorateRooms(r.Context(), principal, rooms, m, runs, bots); err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, rooms)
}

// decorateRooms 用批次查詢補房間投影，不逐房間查資料庫；失敗時不回半成品。
func decorateRooms(ctx context.Context, principal protocol.Principal, rooms []protocol.Room, m ChatMessages, runs Runs, bots Bots) error {
	if len(rooms) == 0 {
		return nil
	}
	roomIDs := make([]string, 0, len(rooms))
	for _, room := range rooms {
		roomIDs = append(roomIDs, room.ID)
	}
	lastMessages, err := m.LastMessages(ctx, principal.UserID, roomIDs)
	if err != nil {
		return err
	}
	activeRuns, err := runs.ActiveRuns(ctx, principal, roomIDs)
	if err != nil {
		return err
	}
	botIDs := make([]string, 0, len(rooms))
	seen := make(map[string]struct{}, len(rooms))
	for _, room := range rooms {
		if room.LeadBotID == "" {
			continue
		}
		if _, exists := seen[room.LeadBotID]; exists {
			continue
		}
		seen[room.LeadBotID] = struct{}{}
		botIDs = append(botIDs, room.LeadBotID)
	}
	botNames, err := bots.Names(ctx, principal.UserID, botIDs)
	if err != nil {
		return err
	}
	for index := range rooms {
		if lastMessage, ok := lastMessages[rooms[index].ID]; ok {
			rooms[index].LastMessage = &lastMessage
		}
		rooms[index].BotName = botNames[rooms[index].LeadBotID]
		if activeRun, ok := activeRuns[rooms[index].ID]; ok {
			rooms[index].ActiveRun = &activeRun
		}
	}
	return nil
}

func handleGetRun(w http.ResponseWriter, r *http.Request, runs Runs, principal protocol.Principal) {
	run, err := runs.GetRun(r.Context(), principal, strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, run)
}

func handleCreateRoom(w http.ResponseWriter, r *http.Request, m ChatMessages, principal protocol.Principal) {
	var request createRoomRequest
	if err := decodeChatJSON(r, &request); err != nil {
		WriteError(w, err)
		return
	}
	request.ClientID = strings.TrimSpace(request.ClientID)
	request.Title = strings.TrimSpace(request.Title)
	request.WorkspaceVersion = strings.TrimSpace(request.WorkspaceVersion)
	if request.ClientID == "" || request.Title == "" {
		WriteError(w, invalidChatRequest("client_id 與 title 不可為空"))
		return
	}
	room, err := m.CreateRoom(r.Context(), principal, strings.TrimSpace(request.ClientID),
		strings.TrimSpace(request.Title), strings.TrimSpace(request.WorkspaceVersion))
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, room)
}

func handleMessageHistory(w http.ResponseWriter, r *http.Request, m ChatMessages, principal protocol.Principal) {
	roomID := strings.TrimSpace(r.PathValue("id"))
	if _, err := m.GetRoom(r.Context(), principal, roomID); err != nil {
		WriteError(w, err)
		return
	}
	before, err := chatIDQuery(r, "before", 0)
	if err != nil {
		WriteError(w, err)
		return
	}
	limit, err := chatIDQuery(r, "limit", 50)
	if err != nil || limit < 0 {
		WriteError(w, invalidChatRequest("limit 必須是非負整數"))
		return
	}
	if limit > 200 {
		limit = 200
	}
	messages, err := m.History(r.Context(), principal, roomID, before, int(limit))
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, messages)
}

func handlePostMessage(w http.ResponseWriter, r *http.Request, m ChatMessages, principal protocol.Principal) {
	var message protocol.NewMessage
	if err := decodeChatJSON(r, &message); err != nil {
		WriteError(w, err)
		return
	}
	message.ClientID = strings.TrimSpace(message.ClientID)
	message.Text = strings.TrimSpace(message.Text)
	message.WorkspaceVersion = strings.TrimSpace(message.WorkspaceVersion)
	committed, err := m.Post(r.Context(), principal, strings.TrimSpace(r.PathValue("id")), message)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, protocol.MessageAck{ID: committed.ID, Seq: committed.Seq})
}

func handleListRuns(w http.ResponseWriter, r *http.Request, m ChatMessages, runs Runs, principal protocol.Principal) {
	roomID := strings.TrimSpace(r.URL.Query().Get("room_id"))
	if _, err := m.GetRoom(r.Context(), principal, roomID); err != nil {
		WriteError(w, err)
		return
	}
	items, err := runs.ListRuns(r.Context(), principal, roomID)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, items)
}

func handleCancelRun(w http.ResponseWriter, r *http.Request, runs Runs, principal protocol.Principal) {
	if err := discardChatBody(r); err != nil {
		WriteError(w, err)
		return
	}
	updated, err := runs.Cancel(r.Context(), principal, strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

func handleResumeRun(w http.ResponseWriter, r *http.Request, runs Runs, principal protocol.Principal) {
	var intent protocol.ResumeIntent
	if err := decodeChatJSON(r, &intent); err != nil {
		WriteError(w, err)
		return
	}
	intent.ClientID = strings.TrimSpace(intent.ClientID)
	intent.ExpectedAttemptID = strings.TrimSpace(intent.ExpectedAttemptID)
	if intent.ClientID == "" || intent.ExpectedAttemptID == "" {
		WriteError(w, invalidChatRequest("client_id 與 expected_attempt_id 不可為空"))
		return
	}
	updated, err := runs.Resume(r.Context(), principal, strings.TrimSpace(r.PathValue("id")), intent)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

func chatIDQuery(r *http.Request, key string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, invalidChatRequest(key + " 必須是非負整數")
	}
	return value, nil
}

func decodeChatJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return invalidChatRequest("缺少 JSON 請求內容")
	}
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxChatJSONBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return invalidChatRequest("JSON 請求內容不合法")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return invalidChatRequest("JSON 請求只能包含一個物件")
	}
	return nil
}

func discardChatBody(r *http.Request) error {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxChatJSONBytes))
	if err != nil {
		return invalidChatRequest("JSON 請求內容過大")
	}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" && trimmed != "{}" {
		return invalidChatRequest("cancel 請求不接受其他欄位")
	}
	return nil
}

func invalidChatRequest(message string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"message": message},
	}
}
