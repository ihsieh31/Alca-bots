package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const maxFileUploadBytes int64 = 100 << 20

const maxSharingJSONBytes int64 = 64 << 10

// SharingLibrary 是 T28 路由使用的本人檔案用例。
type SharingLibrary interface {
	List(context.Context, protocol.Principal, string, string) ([]protocol.FileEntry, error)
	Upload(context.Context, protocol.Principal, string, io.Reader, int64) (protocol.FileEntry, error)
}

// SharingRequests 是 T21 的請求、投影與撤回用例。
type SharingRequests interface {
	RequestFiles(context.Context, protocol.Principal, protocol.RequestSpec) (protocol.AccessRequest, error)
	ListRequests(context.Context, protocol.Principal) ([]protocol.AccessRequest, error)
	CancelRequest(context.Context, protocol.Principal, string) (protocol.AccessRequest, error)
}

// SharingDecisions 是 T27 的核准、拒絕、交付查詢與授權下載用例。
type SharingDecisions interface {
	DecideRequest(context.Context, protocol.Principal, string, protocol.Decision) (protocol.AccessRequest, error)
	Download(context.Context, protocol.Principal, string, string) (io.ReadCloser, protocol.FileHash, error)
}

// RegisterSharing 註冊 M1 的檔案與收件匣 HTTP 路由。
func RegisterSharing(g *Gateway, files SharingLibrary, requests SharingRequests, decisions SharingDecisions) error {
	if g == nil || files == nil || requests == nil || decisions == nil {
		return errors.New("gateway: RegisterSharing 需要完整的用例依賴")
	}
	routes := []struct {
		method  string
		path    string
		handler func(http.ResponseWriter, *http.Request, protocol.Principal)
	}{
		{http.MethodGet, "/api/v1/files", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleListFiles(w, r, files, p)
		}},
		{http.MethodPut, "/api/v1/files", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleUploadFile(w, r, files, p)
		}},
		{http.MethodGet, "/api/v1/access-requests", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleListAccessRequests(w, r, requests, p)
		}},
		{http.MethodPost, "/api/v1/access-requests", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleCreateAccessRequest(w, r, requests, p)
		}},
		{http.MethodPost, "/api/v1/access-requests/{id}/decide", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleDecideAccessRequest(w, r, decisions, p)
		}},
		{http.MethodPost, "/api/v1/access-requests/{id}/cancel", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleCancelAccessRequest(w, r, requests, p)
		}},
		{http.MethodGet, "/api/v1/deliveries/{id}", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			handleDownloadDelivery(w, r, decisions, p)
		}},
	}
	for _, route := range routes {
		if err := g.Register(route.method, route.path, "", route.handler); err != nil {
			return err
		}
	}
	return nil
}

func handleListFiles(w http.ResponseWriter, r *http.Request, files SharingLibrary, principal protocol.Principal) {
	logical, err := logicalPathQuery(r, "path")
	if err != nil {
		WriteError(w, err)
		return
	}
	entries, err := files.List(r.Context(), principal, principal.UserID, logical)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, entries)
}

func handleUploadFile(w http.ResponseWriter, r *http.Request, files SharingLibrary, principal protocol.Principal) {
	logical, err := logicalPathQuery(r, "path")
	if err != nil {
		WriteError(w, err)
		return
	}
	if r.Body == nil {
		WriteError(w, invalidSharingRequest("缺少上傳內容"))
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxFileUploadBytes)
	entry, err := files.Upload(r.Context(), principal, logical, body, bodySize(r))
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, entry)
}

func handleListAccessRequests(w http.ResponseWriter, r *http.Request, requests SharingRequests, principal protocol.Principal) {
	items, err := requests.ListRequests(r.Context(), principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, items)
}

func handleCreateAccessRequest(w http.ResponseWriter, r *http.Request, requests SharingRequests, principal protocol.Principal) {
	var spec protocol.RequestSpec
	if err := decodeSharingJSON(r, &spec); err != nil {
		WriteError(w, err)
		return
	}
	if spec.OwnerUserID == "" || spec.OwnerUserID == principal.UserID {
		WriteError(w, invalidSharingRequest("owner_user_id 必須是另一位成員"))
		return
	}
	request, err := requests.RequestFiles(r.Context(), principal, spec)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, request)
}

func handleDecideAccessRequest(w http.ResponseWriter, r *http.Request, decisions SharingDecisions, principal protocol.Principal) {
	var decision protocol.Decision
	if err := decodeSharingJSON(r, &decision); err != nil {
		WriteError(w, err)
		return
	}
	request, err := decisions.DecideRequest(r.Context(), principal, r.PathValue("id"), decision)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, request)
}

func handleCancelAccessRequest(w http.ResponseWriter, r *http.Request, requests SharingRequests, principal protocol.Principal) {
	request, err := requests.CancelRequest(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, request)
}

func handleDownloadDelivery(w http.ResponseWriter, r *http.Request, decisions SharingDecisions, principal protocol.Principal) {
	name, err := deliveryName(r)
	if err != nil {
		WriteError(w, err)
		return
	}
	reader, file, err := decisions.Download(r.Context(), principal, r.PathValue("id"), name)
	if err != nil {
		WriteError(w, err)
		return
	}
	defer reader.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", attachmentHeader(file.Name))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

func logicalPathQuery(r *http.Request, key string) (string, error) {
	logical := strings.TrimSpace(r.URL.Query().Get(key))
	if !utf8.ValidString(logical) || strings.ContainsAny(logical, "\\\r\n\x00") || strings.Contains(logical, "..") {
		return "", invalidSharingRequest("path 必須是安全的邏輯路徑")
	}
	if logical == "" {
		return "", nil
	}
	if strings.HasPrefix(logical, "/") || path.IsAbs(logical) {
		return "", invalidSharingRequest("不接受主機絕對路徑")
	}
	clean := path.Clean(logical)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", invalidSharingRequest("path 必須是安全的邏輯路徑")
	}
	return clean, nil
}

func deliveryName(r *http.Request) (string, error) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if !validDeliveryName(name) {
		return "", invalidSharingRequest("name 必須是 manifest 中的安全檔名")
	}
	return name, nil
}

func validDeliveryName(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, "\\\r\n\x00/") ||
		strings.Contains(name, "..") || name == "." || strings.HasPrefix(name, ".") {
		return false
	}
	for _, char := range name {
		if unicode.IsControl(char) {
			return false
		}
	}
	return true
}

func attachmentHeader(name string) string {
	if !validDeliveryName(name) {
		name = "download"
	}
	return fmt.Sprintf("attachment; filename*=UTF-8''%s", urlPathEscape(name))
}

func urlPathEscape(value string) string {
	var builder strings.Builder
	for _, char := range []byte(value) {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') ||
			strings.ContainsRune("-._~", rune(char)) {
			builder.WriteByte(char)
			continue
		}
		builder.WriteString(fmt.Sprintf("%%%02X", char))
	}
	return builder.String()
}

func decodeSharingJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return invalidSharingRequest("缺少 JSON 請求內容")
	}
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxSharingJSONBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return invalidSharingRequest("JSON 請求內容不合法")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return invalidSharingRequest("JSON 請求只能包含一個物件")
	}
	return nil
}

func bodySize(r *http.Request) int64 {
	if r.ContentLength >= 0 && r.ContentLength <= maxFileUploadBytes {
		return r.ContentLength
	}
	return maxFileUploadBytes
}

func invalidSharingRequest(message string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"message": message},
	}
}
