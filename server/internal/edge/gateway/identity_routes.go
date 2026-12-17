package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// IdentityDirectory 是 T23 路由使用的成員管理用例。
type IdentityDirectory interface {
	CreateUser(context.Context, protocol.Principal, protocol.UserSpec) (protocol.User, error)
	SetRole(context.Context, protocol.Principal, string, string) error
	DisableUser(context.Context, protocol.Principal, string) error
	ListUsers(context.Context, protocol.Principal) ([]protocol.User, error)
	ActiveUsers(context.Context) ([]protocol.User, error)
	GetUser(context.Context, string) (protocol.User, error)
}

// IdentitySessions 是 T23 路由使用的配對與裝置用例。
type IdentitySessions interface {
	Pair(context.Context, string, protocol.DeviceInfo, string) (protocol.PairResult, error)
	IssuePairCode(context.Context, protocol.Principal, string, string) (protocol.Invite, error)
	ListDevices(context.Context, protocol.Principal) ([]protocol.Device, error)
	RevokeDevice(context.Context, protocol.Principal, string) error
}

// IdentityCredentials 是 T23 路由使用的憑證與訂閱登入用例。
type IdentityCredentials interface {
	StartSubscriptionLogin(context.Context, protocol.Principal, string) (protocol.LoginSession, error)
	CompleteSubscriptionLogin(context.Context, protocol.Principal, string, string) error
	List(context.Context, protocol.Principal) ([]protocol.Credential, error)
}

// IdentityPolicies 是 T23 路由使用的有效政策與政策變更新例。
type IdentityPolicies interface {
	Effective(context.Context, string) (protocol.Policy, error)
	SetOrg(context.Context, protocol.Principal, protocol.PolicyPatch) error
	SetUser(context.Context, protocol.Principal, string, protocol.PolicyPatch) error
}

// RegisterIdentity 註冊 M1 的成員、裝置、政策與登入 HTTP 路由。
func RegisterIdentity(g *Gateway, d IdentityDirectory, s IdentitySessions, c IdentityCredentials, p IdentityPolicies) error {
	if g == nil || d == nil || s == nil || c == nil || p == nil {
		return errors.New("gateway: RegisterIdentity 需要完整的用例依賴")
	}
	if err := g.RegisterPublic(http.MethodPost, "/api/v1/pair", func(w http.ResponseWriter, r *http.Request) {
		handlePair(w, r, s)
	}); err != nil {
		return err
	}
	routes := []struct {
		method     string
		path       string
		capability string
		handler    func(http.ResponseWriter, *http.Request, protocol.Principal)
	}{
		{http.MethodGet, "/api/v1/me", "", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleMe(w, r, d, p, principal)
		}},
		{http.MethodGet, "/api/v1/team", "", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleListTeam(w, r, d, principal)
		}},
		{http.MethodGet, "/api/v1/devices", "", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleListDevices(w, r, s, principal)
		}},
		{http.MethodDelete, "/api/v1/devices/{id}", "", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleRevokeDevice(w, r, s, principal)
		}},
		{http.MethodPost, "/api/v1/devices/pair-code", "", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handlePairCode(w, r, s, principal)
		}},
		{http.MethodGet, "/api/v1/admin/users", "admin.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleListUsers(w, r, d, principal)
		}},
		{http.MethodPost, "/api/v1/admin/users", "admin.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleCreateUser(w, r, d, principal)
		}},
		{http.MethodPatch, "/api/v1/admin/users/{id}", "admin.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handlePatchUser(w, r, d, principal)
		}},
		{http.MethodPost, "/api/v1/admin/users/{id}/invite", "admin.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleInviteUser(w, r, s, principal)
		}},
		{http.MethodGet, "/api/v1/credentials", "credential.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleListCredentials(w, r, c, principal)
		}},
		{http.MethodPost, "/api/v1/credentials/login", "credential.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleLogin(w, r, c, principal)
		}},
		{http.MethodPost, "/api/v1/credentials/login/{session}/complete", "credential.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleCompleteLogin(w, r, c, principal)
		}},
		{http.MethodGet, "/api/v1/admin/policies", "admin.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handleGetPolicy(w, r, p, principal)
		}},
		{http.MethodPut, "/api/v1/admin/policies", "admin.manage", func(w http.ResponseWriter, r *http.Request, principal protocol.Principal) {
			handlePutPolicy(w, r, p, principal)
		}},
	}
	for _, route := range routes {
		if err := g.Register(route.method, route.path, route.capability, route.handler); err != nil {
			return err
		}
	}
	return nil
}

type pairRequest struct {
	Code string              `json:"code"`
	Info protocol.DeviceInfo `json:"device"`
	Name string              `json:"name"`
	Kind string              `json:"kind"`
}

func handlePair(w http.ResponseWriter, r *http.Request, sessions IdentitySessions) {
	var request pairRequest
	if err := decodeIdentityJSON(r, &request); err != nil {
		WriteError(w, err)
		return
	}
	info := request.Info
	if strings.TrimSpace(info.Name) == "" {
		info.Name = request.Name
	}
	if strings.TrimSpace(info.Kind) == "" {
		info.Kind = request.Kind
	}
	result, err := sessions.Pair(r.Context(), request.Code, info, PairAttemptKey(r))
	if err != nil {
		WriteError(w, err)
		return
	}
	SetSessionCookie(w, result.Session, result.ExpiresAt)
	WriteJSON(w, http.StatusOK, protocol.PairResult{Device: result.Device, ExpiresAt: result.ExpiresAt})
}

func handleMe(w http.ResponseWriter, r *http.Request, directory IdentityDirectory, policies IdentityPolicies, principal protocol.Principal) {
	user, err := directory.GetUser(r.Context(), principal.UserID)
	if err != nil {
		WriteError(w, err)
		return
	}
	if user.State == "disabled" {
		WriteError(w, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"})
		return
	}
	policy, err := policies.Effective(r.Context(), principal.UserID)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, protocol.MeResponse{User: user, Policy: policy, MinClientVersion: protocol.MinClientVersion})
}

func handleListDevices(w http.ResponseWriter, r *http.Request, sessions IdentitySessions, principal protocol.Principal) {
	devices, err := sessions.ListDevices(r.Context(), principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, devices)
}

func handleRevokeDevice(w http.ResponseWriter, r *http.Request, sessions IdentitySessions, principal protocol.Principal) {
	if err := sessions.RevokeDevice(r.Context(), principal, r.PathValue("id")); err != nil {
		WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handlePairCode(w http.ResponseWriter, r *http.Request, sessions IdentitySessions, principal protocol.Principal) {
	var request struct {
		UserID  string `json:"user_id"`
		Purpose string `json:"purpose"`
	}
	if err := decodeIdentityJSON(r, &request); err != nil {
		WriteError(w, err)
		return
	}
	userID := request.UserID
	if userID == "" {
		userID = principal.UserID
	}
	purpose := strings.TrimSpace(request.Purpose)
	if purpose == "" {
		purpose = "add_device"
	}
	invite, err := sessions.IssuePairCode(r.Context(), principal, userID, purpose)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, invite)
}

func handleListTeam(w http.ResponseWriter, r *http.Request, directory IdentityDirectory, principal protocol.Principal) {
	users, err := directory.ActiveUsers(r.Context())
	if err != nil {
		WriteError(w, err)
		return
	}
	members := make([]protocol.TeamMember, 0, len(users))
	active := false
	for _, user := range users {
		if user.State != "active" {
			continue
		}
		if user.ID == principal.UserID {
			active = true
		}
		members = append(members, protocol.TeamMember{ID: user.ID, DisplayName: user.DisplayName})
	}
	if !active {
		WriteError(w, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, protocol.Items[protocol.TeamMember]{Items: members})
}

func handleListUsers(w http.ResponseWriter, r *http.Request, directory IdentityDirectory, principal protocol.Principal) {
	if !requireIdentityAdmin(w, principal) {
		return
	}
	users, err := directory.ListUsers(r.Context(), principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, users)
}

func handleCreateUser(w http.ResponseWriter, r *http.Request, directory IdentityDirectory, principal protocol.Principal) {
	if !requireIdentityAdmin(w, principal) {
		return
	}
	var spec protocol.UserSpec
	if err := decodeIdentityJSON(r, &spec); err != nil {
		WriteError(w, err)
		return
	}
	user, err := directory.CreateUser(r.Context(), principal, spec)
	if err != nil {
		WriteError(w, err)
		return
	}
	status := http.StatusCreated
	if user.State == "provisioning" {
		status = http.StatusAccepted
	}
	WriteJSON(w, status, user)
}

func handlePatchUser(w http.ResponseWriter, r *http.Request, directory IdentityDirectory, principal protocol.Principal) {
	if !requireIdentityAdmin(w, principal) {
		return
	}
	var request struct {
		Role  string `json:"role"`
		State string `json:"state"`
	}
	if err := decodeIdentityJSON(r, &request); err != nil {
		WriteError(w, err)
		return
	}
	roleSet := request.Role != ""
	stateSet := request.State != ""
	if roleSet == stateSet || (stateSet && request.State != "disabled") {
		WriteError(w, invalidIdentityRequest("只能單獨變更 role 或將 state 設為 disabled"))
		return
	}
	if roleSet && request.Role != "admin" && request.Role != "member" {
		WriteError(w, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"})
		return
	}
	if roleSet && request.Role == "admin" && principal.Role != "owner" {
		WriteError(w, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"})
		return
	}
	var err error
	if roleSet {
		err = directory.SetRole(r.Context(), principal, r.PathValue("id"), request.Role)
	} else {
		err = directory.DisableUser(r.Context(), principal, r.PathValue("id"))
	}
	if err != nil {
		WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleInviteUser(w http.ResponseWriter, r *http.Request, sessions IdentitySessions, principal protocol.Principal) {
	if !requireIdentityAdmin(w, principal) {
		return
	}
	invite, err := sessions.IssuePairCode(r.Context(), principal, r.PathValue("id"), "invite")
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, invite)
}

func handleListCredentials(w http.ResponseWriter, r *http.Request, credentials IdentityCredentials, principal protocol.Principal) {
	items, err := credentials.List(r.Context(), principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeItems(w, items)
}

func handleLogin(w http.ResponseWriter, r *http.Request, credentials IdentityCredentials, principal protocol.Principal) {
	var request struct {
		Kind string `json:"kind"`
	}
	if err := decodeIdentityJSON(r, &request); err != nil {
		WriteError(w, err)
		return
	}
	session, err := credentials.StartSubscriptionLogin(r.Context(), principal, request.Kind)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, session)
}

func handleCompleteLogin(w http.ResponseWriter, r *http.Request, credentials IdentityCredentials, principal protocol.Principal) {
	var request struct {
		Code string `json:"code"`
	}
	if err := decodeIdentityJSON(r, &request); err != nil {
		WriteError(w, err)
		return
	}
	if err := credentials.CompleteSubscriptionLogin(r.Context(), principal, r.PathValue("session"), request.Code); err != nil {
		WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleGetPolicy(w http.ResponseWriter, r *http.Request, policies IdentityPolicies, principal protocol.Principal) {
	if !requireIdentityAdmin(w, principal) {
		return
	}
	scope, userID, err := policyScope(r, principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	if scope == "user" && !isIdentityAdmin(principal) {
		WriteError(w, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"})
		return
	}
	effectiveID := principal.UserID
	if scope == "user" {
		effectiveID = userID
	}
	policy, err := policies.Effective(r.Context(), effectiveID)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, policy)
}

func handlePutPolicy(w http.ResponseWriter, r *http.Request, policies IdentityPolicies, principal protocol.Principal) {
	if !requireIdentityAdmin(w, principal) {
		return
	}
	scope, userID, err := policyScope(r, principal)
	if err != nil {
		WriteError(w, err)
		return
	}
	if scope == "user" && !isIdentityAdmin(principal) {
		WriteError(w, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"})
		return
	}
	var patch protocol.PolicyPatch
	if err := decodeIdentityJSON(r, &patch); err != nil {
		WriteError(w, err)
		return
	}
	if scope == "user" {
		err = policies.SetUser(r.Context(), principal, userID, patch)
	} else {
		err = policies.SetOrg(r.Context(), principal, patch)
	}
	if err != nil {
		WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func policyScope(r *http.Request, principal protocol.Principal) (scope, userID string, err error) {
	scope = strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope == "" {
		scope = "org"
	}
	if scope != "org" && scope != "user" {
		return "", "", invalidIdentityRequest("scope 必須是 org 或 user")
	}
	if scope == "user" {
		userID = strings.TrimSpace(r.URL.Query().Get("user_id"))
		if userID == "" {
			userID = principal.UserID
		}
	}
	return scope, userID, nil
}

func requireIdentityAdmin(w http.ResponseWriter, principal protocol.Principal) bool {
	if !isIdentityAdmin(principal) {
		WriteError(w, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"})
		return false
	}
	return true
}

func isIdentityAdmin(principal protocol.Principal) bool {
	return principal.Role == "owner" || principal.Role == "admin"
}

func decodeIdentityJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return invalidIdentityRequest("缺少 JSON 請求內容")
	}
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10))
	if err := decoder.Decode(dst); err != nil {
		return invalidIdentityRequest("JSON 請求內容不合法")
	}
	return nil
}

func invalidIdentityRequest(message string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"message": message},
	}
}

func writeItems[T any](w http.ResponseWriter, items []T) {
	if items == nil {
		items = []T{}
	}
	WriteJSON(w, http.StatusOK, protocol.Items[T]{Items: items})
}
