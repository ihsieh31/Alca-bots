package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type sharingLibraryStub struct {
	listCalls    []sharingListCall
	uploadCalls  []sharingUploadCall
	entries      []protocol.FileEntry
	entry        protocol.FileEntry
	err          error
	uploadedBody []byte
}

type sharingListCall struct {
	principal protocol.Principal
	ownerID   string
	path      string
}

type sharingUploadCall struct {
	principal protocol.Principal
	dest      string
	size      int64
}

func (s *sharingLibraryStub) List(_ context.Context, principal protocol.Principal, ownerID, logical string) ([]protocol.FileEntry, error) {
	s.listCalls = append(s.listCalls, sharingListCall{principal: principal, ownerID: ownerID, path: logical})
	return s.entries, s.err
}

func (s *sharingLibraryStub) Upload(_ context.Context, principal protocol.Principal, dest string, reader io.Reader, size int64) (protocol.FileEntry, error) {
	s.uploadCalls = append(s.uploadCalls, sharingUploadCall{principal: principal, dest: dest, size: size})
	body, err := io.ReadAll(reader)
	if err != nil {
		return protocol.FileEntry{}, err
	}
	s.uploadedBody = body
	return s.entry, s.err
}

type sharingRequestsStub struct {
	requestCalls []protocol.RequestSpec
	listCalls    []protocol.Principal
	items        []protocol.AccessRequest
	created      protocol.AccessRequest
	err          error
}

func (s *sharingRequestsStub) RequestFiles(_ context.Context, _ protocol.Principal, spec protocol.RequestSpec) (protocol.AccessRequest, error) {
	s.requestCalls = append(s.requestCalls, spec)
	return s.created, s.err
}

func (s *sharingRequestsStub) ListRequests(_ context.Context, principal protocol.Principal) ([]protocol.AccessRequest, error) {
	s.listCalls = append(s.listCalls, principal)
	return s.items, s.err
}

func (s *sharingRequestsStub) CancelRequest(_ context.Context, _ protocol.Principal, _ string) (protocol.AccessRequest, error) {
	return protocol.AccessRequest{State: "cancelled"}, s.err
}

type sharingDecisionsStub struct {
	decideCalls   []protocol.Decision
	downloadCalls []string
	decided       protocol.AccessRequest
	downloadBody  string
	hash          protocol.FileHash
	err           error
}

func (s *sharingDecisionsStub) DecideRequest(_ context.Context, _ protocol.Principal, _ string, decision protocol.Decision) (protocol.AccessRequest, error) {
	s.decideCalls = append(s.decideCalls, decision)
	return s.decided, s.err
}

func (s *sharingDecisionsStub) Download(_ context.Context, _ protocol.Principal, _ string, name string) (io.ReadCloser, protocol.FileHash, error) {
	s.downloadCalls = append(s.downloadCalls, name)
	if s.err != nil {
		return nil, protocol.FileHash{}, s.err
	}
	return io.NopCloser(strings.NewReader(s.downloadBody)), s.hash, nil
}

type sharingEnv struct {
	*testEnv
	library   *sharingLibraryStub
	requests  *sharingRequestsStub
	decisions *sharingDecisionsStub
}

func newSharingEnv(t *testing.T, auth *fakeAuth) *sharingEnv {
	t.Helper()
	env := &sharingEnv{
		library:   &sharingLibraryStub{},
		requests:  &sharingRequestsStub{},
		decisions: &sharingDecisionsStub{},
	}
	base := newTestEnv(t, testOrigin, auth, func(t *testing.T, gw *gateway.Gateway) {
		t.Helper()
		if err := gateway.RegisterSharing(gw, env.library, env.requests, env.decisions); err != nil {
			t.Fatalf("註冊 sharing 路由: %v", err)
		}
	})
	env.testEnv = base
	return env
}

func sharingRequest(env *sharingEnv, method, path, token string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Origin", testOrigin)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func TestUploadOwnFileAndVersion(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner")
	env := newSharingEnv(t, auth)
	env.library.entry = protocol.FileEntry{
		Path:             "workspace/note.txt",
		Name:             "note.txt",
		Area:             "workspace",
		SHA256:           "abc123",
		WorkspaceVersion: "wsv_1",
		Size:             5,
		MTime:            time.Now().UTC(),
	}

	rec := sharingRequest(env, http.MethodPut, "/api/v1/files?path=workspace%2Fnote.txt", "tok_owner",
		strings.NewReader("hello"), "application/octet-stream")
	if rec.Code != http.StatusOK {
		t.Fatalf("上傳狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	var entry protocol.FileEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &entry); err != nil {
		t.Fatalf("解析上傳回應: %v", err)
	}
	if entry.WorkspaceVersion != "wsv_1" || entry.SHA256 != "abc123" {
		t.Fatalf("上傳回應缺少版本或雜湊: %+v", entry)
	}
	if len(env.library.uploadCalls) != 1 {
		t.Fatalf("Upload 呼叫次數 = %d, want 1", len(env.library.uploadCalls))
	}
	call := env.library.uploadCalls[0]
	if call.principal.UserID != "usr_owner" || call.dest != "workspace/note.txt" || call.size != 5 {
		t.Fatalf("Upload 參數 = %+v", call)
	}
	if string(env.library.uploadedBody) != "hello" {
		t.Fatalf("Upload 內容 = %q, want hello", env.library.uploadedBody)
	}

	env.library.entries = []protocol.FileEntry{entry}
	rec = sharingRequest(env, http.MethodGet, "/api/v1/files?path=workspace", "tok_owner", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("列出狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	var listed protocol.Items[protocol.FileEntry]
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("解析檔案清單: %v", err)
	}
	if len(listed.Items) != 1 || listed.Items[0].WorkspaceVersion != "wsv_1" {
		t.Fatalf("檔案清單 = %+v", listed.Items)
	}
	if len(env.library.listCalls) != 1 || env.library.listCalls[0].ownerID != "usr_owner" {
		t.Fatalf("List 呼叫 = %+v", env.library.listCalls)
	}
}

func TestInboxOwnerProjection(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_owner", "usr_owner", "dev_owner")
	env := newSharingEnv(t, auth)
	published := time.Now().UTC()
	env.requests.items = []protocol.AccessRequest{{
		ID:              "req_1",
		RequesterUserID: "usr_owner",
		OwnerUserID:     "usr_requester",
		Description:     "報告",
		Reason:          "準備投遞",
		State:           "approved",
		DeliveryID:      "dlv_1",
		Paths:           []string{"library/report.md"},
		Delivery: &protocol.Delivery{
			ID:          "dlv_1",
			FromUserID:  "usr_requester",
			ToUserID:    "usr_owner",
			Files:       []protocol.FileHash{{Name: "report.md", SHA256: "hash", Size: 11}},
			PublishedAt: &published,
		},
	}}

	rec := sharingRequest(env, http.MethodGet, "/api/v1/access-requests", "tok_owner", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("列出請求狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	var response struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("解析請求清單: %v", err)
	}
	if len(response.Items) != 1 {
		t.Fatalf("請求數量 = %d, want 1", len(response.Items))
	}
	delivery, ok := response.Items[0]["delivery"].(map[string]any)
	if !ok {
		t.Fatalf("owner 投影缺少 delivery: %+v", response.Items[0])
	}
	files, ok := delivery["files"].([]any)
	if !ok || len(files) != 1 {
		t.Fatalf("delivery manifest 不正確: %+v", delivery)
	}
	if toUser, ok := delivery["to_user_id"].(string); !ok || toUser != "usr_owner" {
		t.Fatalf("收件匣只應包含本人可下載的交付: %+v", delivery)
	}
	if len(env.requests.listCalls) != 1 || env.requests.listCalls[0].UserID != "usr_owner" {
		t.Fatalf("ListRequests 呼叫 = %+v", env.requests.listCalls)
	}

	env.requests.created = protocol.AccessRequest{ID: "req_2", State: "pending"}
	body := `{"client_id":"cli_1","owner_user_id":"usr_requester","description":"報告","reason":"查閱","paths":["library/report.md"]}`
	rec = sharingRequest(env, http.MethodPost, "/api/v1/access-requests", "tok_owner", strings.NewReader(body), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("建立請求狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	if len(env.requests.requestCalls) != 1 || env.requests.requestCalls[0].OwnerUserID != "usr_requester" {
		t.Fatalf("RequestFiles 呼叫 = %+v", env.requests.requestCalls)
	}

	body = `{"client_id":"cli_1","owner_user_id":"usr_requester","description":"報告","reason":"查閱","paths":[],"extra":true}`
	rec = sharingRequest(env, http.MethodPost, "/api/v1/access-requests", "tok_owner", strings.NewReader(body), "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知欄位狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	if len(env.requests.requestCalls) != 1 {
		t.Fatalf("未知欄位不得呼叫用例，呼叫次數 = %d", len(env.requests.requestCalls))
	}
}

func TestOtherUserDeliveryNotFound(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_other", "usr_other", "dev_other")
	env := newSharingEnv(t, auth)
	env.decisions.err = &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}

	rec := sharingRequest(env, http.MethodGet, "/api/v1/deliveries/dlv_1?name=report.md", "tok_other", nil, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("他人交付狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Disposition") != "" {
		t.Fatalf("失敗回應不得附上下載 headers: %v", rec.Header())
	}
	errBody := decodeError(t, rec.Body.Bytes())
	if errBody.Code != "not_found" {
		t.Fatalf("錯誤代碼 = %q, want not_found", errBody.Code)
	}
	if len(env.decisions.downloadCalls) != 1 {
		t.Fatalf("Download 呼叫次數 = %d, want 1", len(env.decisions.downloadCalls))
	}
}

func TestDownloadAttachmentNoCache(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_receiver", "usr_receiver", "dev_receiver")
	env := newSharingEnv(t, auth)
	env.decisions.downloadBody = "檔案內容"
	env.decisions.hash = protocol.FileHash{
		Name:   "季度 報告.md",
		SHA256: "hash",
		Size:   int64(len("檔案內容")),
	}

	rec := sharingRequest(env, http.MethodGet, "/api/v1/deliveries/dlv_1?name="+url.QueryEscape("季度 報告.md"), "tok_receiver", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("下載狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "檔案內容" {
		t.Fatalf("下載內容 = %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); got != "attachment; filename*=UTF-8''%E5%AD%A3%E5%BA%A6%20%E5%A0%B1%E5%91%8A.md" {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	if strings.Contains(rec.Body.String(), "/Users/") || strings.Contains(rec.Header().Get("Content-Disposition"), "/Users/") {
		t.Fatal("下載回應不得揭露本機路徑")
	}
	if len(env.decisions.downloadCalls) != 1 || env.decisions.downloadCalls[0] != "季度 報告.md" {
		t.Fatalf("Download 呼叫 = %+v", env.decisions.downloadCalls)
	}
}

func TestInvalidFilenameAndOversize(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_member", "usr_member", "dev_member")
	env := newSharingEnv(t, auth)

	for _, name := range []string{"", "../secret", "a/b", "/etc/passwd", "..\\secret", "report\r\nX: y"} {
		rec := sharingRequest(env, http.MethodGet, "/api/v1/deliveries/dlv_1?name="+url.QueryEscape(name), "tok_member", nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("name=%q 狀態 = %d, want 400; body=%q", name, rec.Code, rec.Body.String())
		}
	}
	if len(env.decisions.downloadCalls) != 0 {
		t.Fatalf("不合法檔名不得呼叫 Download，呼叫次數 = %d", len(env.decisions.downloadCalls))
	}

	for _, logical := range []string{"/Users/zongen/file", "workspace/../secret", "workspace\\note.txt"} {
		rec := sharingRequest(env, http.MethodPut, "/api/v1/files?path="+url.QueryEscape(logical), "tok_member",
			strings.NewReader("x"), "application/octet-stream")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("path=%q 狀態 = %d, want 400; body=%q", logical, rec.Code, rec.Body.String())
		}
	}
	if len(env.library.uploadCalls) != 0 {
		t.Fatalf("不合法路徑不得呼叫 Upload，呼叫次數 = %d", len(env.library.uploadCalls))
	}

	largeDecision := `{"client_id":"cli_1","mode":"once","approve":true,"selection":["library/report.md"],"extra":true}`
	rec := sharingRequest(env, http.MethodPost, "/api/v1/access-requests/req_1/decide", "tok_member",
		strings.NewReader(largeDecision), "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("決定未知欄位狀態 = %d, body=%q", rec.Code, rec.Body.String())
	}
	if len(env.decisions.decideCalls) != 0 {
		t.Fatalf("未知欄位不得呼叫 DecideRequest，呼叫次數 = %d", len(env.decisions.decideCalls))
	}
}
