package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func identityCapabilities(role string) []string {
	base := []string{"room.read", "room.post", "credential.manage"}
	if role == "owner" {
		return append(base, "admin.manage", "admin.roles")
	}
	if role == "admin" {
		return append(base, "admin.manage")
	}
	return base
}

func identityPrincipal(userID, deviceID, role string) protocol.Principal {
	return protocol.Principal{UserID: userID, DeviceID: deviceID, Role: role, Capabilities: identityCapabilities(role)}
}

type identityDirectoryStub struct {
	user      protocol.User
	users     []protocol.User
	created   protocol.User
	createErr error
	calls     []string
}

func (s *identityDirectoryStub) CreateUser(_ context.Context, _ protocol.Principal, _ protocol.UserSpec) (protocol.User, error) {
	s.calls = append(s.calls, "CreateUser")
	return s.created, s.createErr
}

func (s *identityDirectoryStub) SetRole(_ context.Context, _ protocol.Principal, _, _ string) error {
	s.calls = append(s.calls, "SetRole")
	return nil
}

func (s *identityDirectoryStub) DisableUser(_ context.Context, _ protocol.Principal, _ string) error {
	s.calls = append(s.calls, "DisableUser")
	return nil
}

func (s *identityDirectoryStub) ListUsers(_ context.Context, _ protocol.Principal) ([]protocol.User, error) {
	s.calls = append(s.calls, "ListUsers")
	return s.users, nil
}

func (s *identityDirectoryStub) ActiveUsers(_ context.Context) ([]protocol.User, error) {
	s.calls = append(s.calls, "ActiveUsers")
	return s.users, nil
}

func (s *identityDirectoryStub) GetUser(_ context.Context, _ string) (protocol.User, error) {
	s.calls = append(s.calls, "GetUser")
	return s.user, nil
}

type identitySessionsStub struct {
	attemptKey string
	pair       protocol.PairResult
	invite     protocol.Invite
	devices    []protocol.Device
	calls      []string
}

func (s *identitySessionsStub) Pair(_ context.Context, _ string, _ protocol.DeviceInfo, attemptKey string) (protocol.PairResult, error) {
	s.calls = append(s.calls, "Pair")
	s.attemptKey = attemptKey
	return s.pair, nil
}

func (s *identitySessionsStub) IssuePairCode(_ context.Context, _ protocol.Principal, _, _ string) (protocol.Invite, error) {
	s.calls = append(s.calls, "IssuePairCode")
	return s.invite, nil
}

func (s *identitySessionsStub) ListDevices(_ context.Context, _ protocol.Principal) ([]protocol.Device, error) {
	s.calls = append(s.calls, "ListDevices")
	return s.devices, nil
}

func (s *identitySessionsStub) RevokeDevice(_ context.Context, _ protocol.Principal, _ string) error {
	s.calls = append(s.calls, "RevokeDevice")
	return nil
}

type identityCredentialsStub struct {
	session      protocol.LoginSession
	creds        []protocol.Credential
	calls        []string
	completeCode string
}

func (s *identityCredentialsStub) StartSubscriptionLogin(_ context.Context, _ protocol.Principal, _ string) (protocol.LoginSession, error) {
	s.calls = append(s.calls, "StartSubscriptionLogin")
	return s.session, nil
}

func (s *identityCredentialsStub) CompleteSubscriptionLogin(_ context.Context, _ protocol.Principal, _, code string) error {
	s.calls = append(s.calls, "CompleteSubscriptionLogin")
	s.completeCode = code
	return nil
}

func (s *identityCredentialsStub) List(_ context.Context, _ protocol.Principal) ([]protocol.Credential, error) {
	s.calls = append(s.calls, "List")
	return s.creds, nil
}

type identityPoliciesStub struct {
	policy        protocol.Policy
	effectiveUser string
	calls         []string
}

func (s *identityPoliciesStub) Effective(_ context.Context, userID string) (protocol.Policy, error) {
	s.calls = append(s.calls, "Effective")
	s.effectiveUser = userID
	return s.policy, nil
}

func (s *identityPoliciesStub) SetOrg(_ context.Context, _ protocol.Principal, _ protocol.PolicyPatch) error {
	s.calls = append(s.calls, "SetOrg")
	return nil
}

func (s *identityPoliciesStub) SetUser(_ context.Context, _ protocol.Principal, _ string, _ protocol.PolicyPatch) error {
	s.calls = append(s.calls, "SetUser")
	return nil
}

type identityEnv struct {
	*testEnv
	directory   *identityDirectoryStub
	sessions    *identitySessionsStub
	credentials *identityCredentialsStub
	policies    *identityPoliciesStub
}

func newIdentityEnv(t *testing.T, auth *fakeAuth) *identityEnv {
	t.Helper()
	env := &identityEnv{
		directory:   &identityDirectoryStub{},
		sessions:    &identitySessionsStub{},
		credentials: &identityCredentialsStub{},
		policies:    &identityPoliciesStub{},
	}
	base := newTestEnv(t, testOrigin, auth, func(t *testing.T, gw *gateway.Gateway) {
		t.Helper()
		if err := gateway.RegisterIdentity(gw, env.directory, env.sessions, env.credentials, env.policies); err != nil {
			t.Fatalf("註冊 identity 路由: %v", err)
		}
	})
	env.testEnv = base
	return env
}

func identityRequest(t *testing.T, env *identityEnv, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", testOrigin)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func TestPairSetsCookieWithoutBodyToken(t *testing.T) {
	auth := newFakeAuth()
	env := newIdentityEnv(t, auth)
	// pair 是公開路由；測試環境需要以 RegisterPublic 註冊。
	// 由 identityRequest 直接呼叫已註冊的對外 handler。
	session := "session-secret-value"
	env.sessions.pair = protocol.PairResult{
		Session:   session,
		Device:    protocol.Device{ID: "dev_new", UserID: "usr_1", Name: "iPhone", Kind: "pwa"},
		ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
	}

	rec := identityRequest(t, env, http.MethodPost, "/api/v1/pair", "", `{"code":"123456","name":"iPhone","kind":"pwa"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("配對狀態碼=%d，期望 200；body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), session) || strings.Contains(strings.ToLower(rec.Body.String()), "session") {
		t.Fatalf("配對回應不得包含 session：%s", rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != gateway.SessionCookieName || cookies[0].Value != session {
		t.Fatalf("Session cookie 不正確：%#v", cookies)
	}
	if !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Errorf("Session cookie 安全屬性不正確：%#v", cookies[0])
	}
	if env.sessions.attemptKey == "" || env.sessions.attemptKey == "123456" {
		t.Errorf("attemptKey 應來自直接 peer，而非請求內容：%q", env.sessions.attemptKey)
	}
	if strings.Contains(rec.Body.String(), env.sessions.attemptKey) {
		t.Error("配對回應不應包含 attemptKey")
	}
}

func TestMemberAdminRouteForbidden(t *testing.T) {
	auth := newFakeAuth()
	env := newIdentityEnv(t, auth)
	// 角色必須來自會話解析；單純偽造能力不得取得管理路由。
	auth.set("member", identityPrincipal("usr_member", "dev_member", "member"))

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/admin/users", ""},
		{http.MethodGet, "/api/v1/admin/policies?scope=org", ""},
		{http.MethodPut, "/api/v1/admin/policies", `{"scope":"org","max_concurrent_runs":3}`},
	} {
		rec := identityRequest(t, env, tc.method, tc.path, "member", tc.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s 狀態碼=%d，期望 403；body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if len(env.directory.calls) != 0 || len(env.policies.calls) != 0 {
		t.Fatalf("member 不得呼叫管理用例：directory=%v policies=%v", env.directory.calls, env.policies.calls)
	}
}

func TestTeamDirectoryOnlyExposesActiveMembers(t *testing.T) {
	auth := newFakeAuth()
	auth.set("member", identityPrincipal("usr_member", "dev_member", "member"))
	auth.set("disabled", identityPrincipal("usr_disabled", "dev_disabled", "member"))
	env := newIdentityEnv(t, auth)
	env.directory.users = []protocol.User{
		{ID: "usr_member", DisplayName: "成員", State: "active"},
		{ID: "usr_peer", DisplayName: "同事", State: "active", Role: "admin", UnixUID: 501},
		{ID: "usr_disabled", DisplayName: "停用者", State: "disabled"},
		{ID: "usr_pending", DisplayName: "未開通", State: "provisioning"},
	}
	for _, credential := range []string{"", "disabled"} {
		rec := identityRequest(t, env, http.MethodGet, "/api/v1/team", credential, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("未有效開通的用戶應收到 401，得到 %d", rec.Code)
		}
	}
	rec := identityRequest(t, env, http.MethodGet, "/api/v1/team", "member", "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("成員清單: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || len(result.Items) != 2 {
		t.Fatalf("成員清單: %s (%v)", rec.Body.String(), err)
	}
	for i, want := range []string{"usr_member", "usr_peer"} {
		if item := result.Items[i]; len(item) != 2 || item["id"] != want || item["display_name"] == nil {
			t.Fatalf("回傳不符預期的成員資料：%v", item)
		}
	}
}

func TestAdminCannotAssignAdmin(t *testing.T) {
	auth := newFakeAuth()
	env := newIdentityEnv(t, auth)
	auth.set("admin", identityPrincipal("usr_admin", "dev_admin", "admin"))

	rec := identityRequest(t, env, http.MethodPatch, "/api/v1/admin/users/usr_target", "admin", `{"role":"admin"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("狀態碼=%d，期望 403；body=%s", rec.Code, rec.Body.String())
	}
	if len(env.directory.calls) != 0 {
		t.Fatalf("管理員不得任命管理員：%v", env.directory.calls)
	}

	rec = identityRequest(t, env, http.MethodPatch, "/api/v1/admin/users/usr_target", "admin", `{"role":"member","state":"disabled"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("同時送role與state狀態碼=%d，期望 400；body=%s", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, env, http.MethodPatch, "/api/v1/admin/users/usr_target", "admin", `{"state":"active"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非disabled狀態碼=%d，期望 400；body=%s", rec.Code, rec.Body.String())
	}
}

func TestDisabledUserSession401(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "disabled", "usr_disabled", "dev_disabled")
	auth.set("revoked", protocol.Principal{UserID: "usr_disabled", DeviceID: "dev_disabled", Role: "member"})
	auth.revoke("revoked")
	env := newIdentityEnv(t, auth)
	env.directory.user = protocol.User{ID: "usr_disabled", State: "disabled"}

	rec := identityRequest(t, env, http.MethodGet, "/api/v1/me", "disabled", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("停用會話狀態碼=%d，期望 401；body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "usr_disabled") {
		t.Errorf("401 回應不應回傳使用者資料：%s", rec.Body.String())
	}
	rec = identityRequest(t, env, http.MethodGet, "/api/v1/devices", "revoked", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("撤銷會話狀態碼=%d，期望 401；body=%s", rec.Code, rec.Body.String())
	}
}

func TestLoginDoesNotLeakSecret(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "member", "usr_1", "dev_1", "credential.manage")
	env := newIdentityEnv(t, auth)
	secret := "login-code-secret"
	url := "https://claude.test/authorize?state=public"
	env.credentials.session = protocol.LoginSession{
		ID: "login_1", UserID: "usr_1", URL: url, State: "pending",
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
	}
	env.credentials.creds = []protocol.Credential{{ID: "cred_1", UserID: "usr_1", Kind: "claude_sub", Label: "Claude", Status: "active"}}

	rec := identityRequest(t, env, http.MethodPost, "/api/v1/credentials/login", "member", `{"kind":"claude_sub"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("開始登入狀態碼=%d，期望 200；body=%s", rec.Code, rec.Body.String())
	}
	var login protocol.LoginSession
	if err := json.Unmarshal(rec.Body.Bytes(), &login); err != nil {
		t.Fatalf("解析登入回應: %v", err)
	}
	if login.URL != url || login.State != "pending" {
		t.Errorf("登入回應內容不正確：%#v", login)
	}
	if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), "login-code") {
		t.Errorf("開始登入不得回傳 code/secret：%s", rec.Body.String())
	}

	rec = identityRequest(t, env, http.MethodPost, "/api/v1/credentials/login/login_1/complete", "member", `{"code":"`+secret+`"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("完成登入狀態碼=%d，期望 204；body=%s", rec.Code, rec.Body.String())
	}
	if env.credentials.completeCode != secret {
		t.Errorf("CompleteSubscriptionLogin 收到的 code=%q", env.credentials.completeCode)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Errorf("完成登入回應不得包含 code：%s", rec.Body.String())
	}
}

func TestPoliciesChangeEffectiveImmediately(t *testing.T) {
	auth := newFakeAuth()
	env := newIdentityEnv(t, auth)
	auth.set("member", identityPrincipal("usr_1", "dev_1", "member"))
	auth.set("admin", identityPrincipal("usr_2", "dev_2", "owner"))
	env.directory.user = protocol.User{ID: "usr_1", State: "active"}

	rec := identityRequest(t, env, http.MethodGet, "/api/v1/me", "member", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /me 狀態碼=%d，期望 200；body=%s", rec.Code, rec.Body.String())
	}
	var me protocol.MeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatalf("解析 /me: %v", err)
	}
	if me.MinClientVersion != protocol.MinClientVersion || me.User.ID != "usr_1" {
		t.Errorf("/me 內容不正確：%#v", me)
	}
	if env.policies.effectiveUser != "usr_1" {
		t.Errorf("Effective 收到的 userID=%q", env.policies.effectiveUser)
	}

	env.policies.policy.MaxConcurrentRuns = 7
	rec = identityRequest(t, env, http.MethodPut, "/api/v1/admin/policies", "admin", `{"max_concurrent_runs":7}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT 政策狀態碼=%d，期望 204；body=%s", rec.Code, rec.Body.String())
	}
	if len(env.policies.calls) != 2 || env.policies.calls[1] != "SetOrg" {
		t.Fatalf("PUT org 只應呼叫 SetOrg：%v", env.policies.calls)
	}

	rec = identityRequest(t, env, http.MethodGet, "/api/v1/me", "member", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("政策更新後 GET /me 狀態碼=%d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatalf("解析更新後的 /me: %v", err)
	}
	if me.Policy.MaxConcurrentRuns != 7 {
		t.Errorf("政策未立即生效：MaxConcurrentRuns=%d，期望 7", me.Policy.MaxConcurrentRuns)
	}

	rec = identityRequest(t, env, http.MethodPut, "/api/v1/admin/policies?scope=user&user_id=usr_1", "admin", `{"max_concurrent_runs":4}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT 個人政策狀態碼=%d，期望 204；body=%s", rec.Code, rec.Body.String())
	}
	if env.policies.calls[len(env.policies.calls)-1] != "SetUser" {
		t.Fatalf("PUT user scope 只應呼叫 SetUser：%v", env.policies.calls)
	}
}

func TestIdentityProvisioningStatus(t *testing.T) {
	auth := newFakeAuth()
	env := newIdentityEnv(t, auth)
	auth.set("admin", identityPrincipal("usr_admin", "dev_admin", "admin"))

	env.directory.created = protocol.User{ID: "usr_new", State: "provisioning"}
	rec := identityRequest(t, env, http.MethodPost, "/api/v1/admin/users", "admin", `{"client_id":"c1","name":"new","display_name":"New","role":"member"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("provisioning 狀態碼=%d，期望 202；body=%s", rec.Code, rec.Body.String())
	}
	var user protocol.User
	if err := json.Unmarshal(rec.Body.Bytes(), &user); err != nil {
		t.Fatalf("解析使用者: %v", err)
	}
	if user.ID != "usr_new" {
		t.Errorf("202 應回傳 User：%#v", user)
	}

	env.directory.created = protocol.User{ID: "usr_new", State: "active"}
	rec = identityRequest(t, env, http.MethodPost, "/api/v1/admin/users", "admin", `{"client_id":"c1","name":"new","display_name":"New","role":"member"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("active 狀態碼=%d，期望 201；body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminRoutesAndLists(t *testing.T) {
	auth := newFakeAuth()
	env := newIdentityEnv(t, auth)
	auth.set("owner", identityPrincipal("usr_owner", "dev_owner", "owner"))

	env.directory.users = []protocol.User{{ID: "usr_1", State: "active"}}
	env.sessions.invite = protocol.Invite{Code: "invite-code"}
	rec := identityRequest(t, env, http.MethodGet, "/api/v1/admin/users", "owner", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items"`) {
		t.Fatalf("ListUsers 回應不正確：%d %s", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, env, http.MethodPatch, "/api/v1/admin/users/usr_1", "owner", `{"role":"member"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("SetRole 狀態碼=%d，期望 204；body=%s", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, env, http.MethodPatch, "/api/v1/admin/users/usr_1", "owner", `{"state":"disabled"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DisableUser 狀態碼=%d，期望 204；body=%s", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, env, http.MethodPost, "/api/v1/admin/users/usr_1/invite", "owner", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("invite 狀態碼=%d，期望 200；body=%s", rec.Code, rec.Body.String())
	}
	var invite protocol.Invite
	if err := json.Unmarshal(rec.Body.Bytes(), &invite); err != nil || invite.Code == "" {
		t.Fatalf("invite 回應格式不正確: %v body=%s", err, rec.Body.String())
	}
}

func TestIdentityErrorMapping(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "member", "usr_1", "dev_1")
	env := newIdentityEnv(t, auth)
	env.directory.createErr = errors.New("內部原因")

	rec := identityRequest(t, env, http.MethodPost, "/api/v1/admin/users", "member", `{}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member 建立使用者狀態碼=%d，期望 403；body=%s", rec.Code, rec.Body.String())
	}
}
