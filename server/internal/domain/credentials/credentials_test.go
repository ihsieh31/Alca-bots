package credentials_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/credentials"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const testToken = "claude-oauth-token-請勿外洩"
const testDataRoot = "/opt/alca-data"

type fakeUsers struct {
	users map[string]protocol.User
}

func (f *fakeUsers) GetUser(_ context.Context, userID string) (protocol.User, error) {
	user, ok := f.users[userID]
	if !ok {
		return protocol.User{}, errors.New("找不到使用者")
	}
	return user, nil
}

type fakeFlow struct {
	url       string
	token     []byte
	err       error
	closed    bool
	completed string
}

type fakeIdentities struct {
	callCount int
	err       error
	identity  host.WorkerIdentity
}

func (f *fakeIdentities) WorkerIdentity(context.Context, string) (host.WorkerIdentity, error) {
	f.callCount++
	if f.err != nil {
		return host.WorkerIdentity{}, f.err
	}
	return f.identity, nil
}

func (f *fakeFlow) URL(context.Context) (string, error) { return f.url, nil }

func (f *fakeFlow) Complete(_ context.Context, code string) ([]byte, error) {
	f.completed = code
	if f.err != nil {
		return nil, f.err
	}
	return append([]byte(nil), f.token...), nil
}

func (f *fakeFlow) Close() error {
	f.closed = true
	return nil
}

type fakeLogins struct {
	flows    map[string]*fakeFlow
	identity map[string]host.WorkerIdentity
}

func (f *fakeLogins) StartLogin(_ context.Context, identity host.WorkerIdentity, _ string) (host.LoginFlow, error) {
	flow := &fakeFlow{url: "https://claude.example.com/authorize", token: []byte(testToken)}
	f.flows[identity.UserID] = flow
	f.identity[identity.UserID] = identity
	return flow, nil
}

type testKeySource struct{ key []byte }

func (source testKeySource) Key(context.Context) ([]byte, error) {
	return append([]byte(nil), source.key...), nil
}

type harness struct {
	service    *credentials.Service
	db         *store.DB
	events     *bus.Bus
	logins     *fakeLogins
	identities *fakeIdentities
	vault      *vault.Vault
	secrets    *fakeSecrets
	users      *fakeUsers
}

type fakeSecrets struct {
	putKind  string
	putValue []byte
	vault    *vault.Vault
}

func (f *fakeSecrets) Put(ctx context.Context, kind string, plaintext []byte) (vault.Ref, error) {
	f.putKind = kind
	f.putValue = append([]byte(nil), plaintext...)
	return f.vault.Put(ctx, kind, plaintext)
}

func (f *fakeSecrets) Get(ctx context.Context, ref vault.Ref) (vault.Secret, error) {
	return f.vault.Get(ctx, ref)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx, []store.MigrationSet{credentials.Migrations()}); err != nil {
		t.Fatalf("執行 migration: %v", err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("產生測試金鑰: %v", err)
	}
	createdVault, err := vault.New(filepath.Join(t.TempDir(), "vault"), testKeySource{key: key})
	if err != nil {
		t.Fatalf("建立 vault: %v", err)
	}
	secrets := &fakeSecrets{vault: createdVault}
	users := &fakeUsers{users: map[string]protocol.User{
		"usr_self":  {ID: "usr_self", State: "active", UnixUser: "alice", UnixUID: 501},
		"usr_other": {ID: "usr_other", State: "active", UnixUser: "bob", UnixUID: 502},
	}}
	logins := &fakeLogins{flows: map[string]*fakeFlow{}, identity: map[string]host.WorkerIdentity{}}
	identity, err := host.WorkerIdentityFor(testDataRoot, "usr_self", "alice", 501)
	if err != nil {
		t.Fatalf("建立測試 worker 身分: %v", err)
	}
	identities := &fakeIdentities{identity: identity}
	events := bus.New()
	t.Cleanup(func() { _ = events.Close(ctx) })

	service := credentials.New(db, users, secrets, logins, identities, events.For("credentials"))
	return &harness{
		service: service, db: db, events: events, logins: logins, identities: identities,
		vault: createdVault, secrets: secrets, users: users,
	}
}

func principal(userID string, capability ...string) protocol.Principal {
	caps := append([]string{}, capability...)
	if len(caps) == 0 {
		caps = []string{"credential.manage"}
	}
	return protocol.Principal{UserID: userID, Role: "member", Capabilities: caps}
}

func marshalAny(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("序列化: %v", err)
	}
	return raw
}

func startLogin(t *testing.T, h *harness, by protocol.Principal) protocol.LoginSession {
	t.Helper()
	session, err := h.service.StartSubscriptionLogin(context.Background(), by, "claude_sub")
	if err != nil {
		t.Fatalf("StartSubscriptionLogin: %v", err)
	}
	return session
}

func TestLoginCompletesIntoVault(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := startLogin(t, h, principal("usr_self"))
	if !strings.HasPrefix(session.URL, "https://") || session.State != "pending" {
		t.Fatalf("登入工作階段 = %+v", session)
	}
	if !session.ExpiresAt.After(time.Now().UTC().Add(9 * time.Minute)) {
		t.Fatalf("登入期限過短: %v", session.ExpiresAt)
	}
	identity := h.logins.identity["usr_self"]
	wantIdentity, err := host.WorkerIdentityFor(testDataRoot, "usr_self", "alice", 501)
	if err != nil {
		t.Fatalf("建立預期 worker 身分: %v", err)
	}
	if identity != wantIdentity || h.identities.callCount != 1 {
		t.Fatalf("worker 身分 = %+v，注入呼叫 %d 次，預期 %+v", identity, h.identities.callCount, wantIdentity)
	}
	seen := make(chan bus.Event, 8)
	if _, err := h.events.For("gateway").Subscribe(
		[]bus.EventType{bus.CredentialAdded}, func(_ context.Context, ev bus.Event) { seen <- ev },
		bus.SubOptions{Capacity: 8},
	); err != nil {
		t.Fatalf("訂閱事件: %v", err)
	}

	if err := h.service.CompleteSubscriptionLogin(ctx, principal("usr_self"), session.ID, "login-code"); err != nil {
		t.Fatalf("CompleteSubscriptionLogin: %v", err)
	}
	if h.secrets.putKind != "claude_sub" || string(h.secrets.putValue) != testToken {
		t.Fatalf("存入 vault 的內容不正確: kind=%q", h.secrets.putKind)
	}
	if h.logins.flows["usr_self"].completed != "login-code" {
		t.Fatalf("授權碼未送到 worker")
	}
	if h.logins.flows["usr_self"].closed != true {
		t.Fatalf("登入流程未關閉")
	}

	items, err := h.service.List(ctx, principal("usr_self"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 1 || items[0].UserID != "usr_self" || items[0].Status != "active" {
		t.Fatalf("憑證列表 = %+v", items)
	}
	if bytes.Contains(marshalAny(t, items), []byte(testToken)) {
		t.Fatal("憑證列表含機密")
	}

	available, err := h.service.Available(ctx, "usr_self")
	if err != nil || len(available) != 1 {
		t.Fatalf("Available = %+v, err=%v", available, err)
	}
	secret, err := h.service.ResolveForRun(ctx, "usr_self", "run_1", items[0].ID)
	if err != nil {
		t.Fatalf("ResolveForRun: %v", err)
	}
	var resolved []byte
	if err := secret.Use(func(value []byte) error {
		resolved = append([]byte(nil), value...)
		return nil
	}); err != nil {
		t.Fatalf("Use: %v", err)
	}
	secret.Zero()
	if string(resolved) != testToken {
		t.Fatalf("解析出的 token 不正確")
	}

	select {
	case event := <-seen:
		if event.Type != bus.CredentialAdded || len(event.UserIDs) != 1 || event.UserIDs[0] != "usr_self" {
			t.Fatalf("事件 = %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("未收到 credential.added")
	}
}

func TestStartSubscriptionLoginRejectsIncompleteWorkerIdentity(t *testing.T) {
	valid, err := host.WorkerIdentityFor(testDataRoot, "usr_self", "alice", 501)
	if err != nil {
		t.Fatalf("建立測試 worker 身分: %v", err)
	}
	cases := []struct {
		name     string
		identity host.WorkerIdentity
		err      error
	}{
		{name: "缺少家目錄", identity: host.WorkerIdentity{UserID: "usr_self", Name: "alice", UID: 501}},
		{name: "相對家目錄", identity: host.WorkerIdentity{UserID: "usr_self", Name: "alice", Home: "homes/alice", UID: 501}},
		{name: "不同 uid", identity: host.WorkerIdentity{UserID: "usr_self", Name: "alice", Home: valid.Home, UID: 502}},
		{name: "不同 unix 名稱", identity: host.WorkerIdentity{UserID: "usr_self", Name: "bob", Home: valid.Home, UID: 501}},
		{name: "查詢失敗", err: errors.New("identity 暫時不可用")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.identities.identity = tc.identity
			h.identities.err = tc.err
			if _, err := h.service.StartSubscriptionLogin(context.Background(), principal("usr_self"), "claude_sub"); err == nil {
				t.Fatal("應拒絕不完整或失敗的 worker 身分")
			}
			if len(h.logins.flows) != 0 {
				t.Fatal("身分無效時不應呼叫 worker 登入")
			}
		})
	}
}

func TestAdminCannotCompleteOthersLogin(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := startLogin(t, h, principal("usr_self"))
	admin := protocol.Principal{UserID: "usr_other", Role: "admin", Capabilities: []string{"admin.manage", "credential.manage"}}
	if err := h.service.CompleteSubscriptionLogin(ctx, admin, session.ID, "code"); err == nil {
		t.Fatal("管理員不應代他人完成登入")
	}
	items, err := h.service.List(ctx, admin)
	if err != nil || len(items) != 0 {
		t.Fatalf("管理員讀到別人的憑證: %+v, err=%v", items, err)
	}
	if _, err := h.service.Available(ctx, "usr_self"); err != nil {
		t.Fatalf("內部 Available 不應被管理員 principal 限制: %v", err)
	}
}

func TestLoginExpiryAndRestart(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := startLogin(t, h, principal("usr_self"))
	if _, err := h.db.Read(ctx).ExecContext(ctx, `
		UPDATE credentials_logins SET expires_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Minute).Format(time.RFC3339), session.ID,
	); err != nil {
		t.Fatalf("調整期限: %v", err)
	}
	if err := h.service.CompleteSubscriptionLogin(ctx, principal("usr_self"), session.ID, "code"); err == nil {
		t.Fatal("逾期登入應拒絕")
	}
	var state string
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT state FROM credentials_logins WHERE id = ?`, session.ID,
	).Scan(&state); err != nil || state != "error" {
		t.Fatalf("逾期狀態 = %q, err=%v", state, err)
	}

	restarted := startLogin(t, h, principal("usr_self"))
	if err := h.service.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if err := h.service.CompleteSubscriptionLogin(ctx, principal("usr_self"), restarted.ID, "code"); err == nil {
		t.Fatal("重啟後未完成的登入應拒絕")
	}
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT state FROM credentials_logins WHERE id = ?`, restarted.ID,
	).Scan(&state); err != nil || state != "error" {
		t.Fatalf("重啟狀態 = %q, err=%v", state, err)
	}
}

func TestResolveOwnCredentialOnly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := startLogin(t, h, principal("usr_self"))
	if err := h.service.CompleteSubscriptionLogin(ctx, principal("usr_self"), session.ID, "code"); err != nil {
		t.Fatalf("CompleteSubscriptionLogin: %v", err)
	}
	items, err := h.service.List(ctx, principal("usr_self"))
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %+v, err=%v", items, err)
	}
	credentialID := items[0].ID

	for _, args := range [][3]string{
		{"usr_other", "run_1", credentialID},
		{"usr_self", "run_1", "cred_missing"},
	} {
		if _, err := h.service.ResolveForRun(ctx, args[0], args[1], args[2]); err == nil {
			t.Fatalf("不應解析他人或不存在的憑證: %v", args)
		}
	}
	if err := h.service.MarkExpired(ctx, "usr_other", credentialID); err == nil {
		t.Fatal("不應更新他人的憑證狀態")
	}
	if err := h.service.MarkExpired(ctx, "usr_self", credentialID); err != nil {
		t.Fatalf("MarkExpired: %v", err)
	}
	items, err = h.service.List(ctx, principal("usr_self"))
	if err != nil || len(items) != 1 || items[0].Status != "expired" {
		t.Fatalf("過期狀態 = %+v, err=%v", items, err)
	}
	available, err := h.service.Available(ctx, "usr_self")
	if err != nil || len(available) != 1 || available[0].Status != "expired" {
		t.Fatalf("Available 未反映過期: %+v, err=%v", available, err)
	}
	if _, err := h.service.ResolveForRun(ctx, "usr_self", "run_2", credentialID); err == nil {
		t.Fatal("過期憑證不應再解析")
	}
}

func TestCredentialResponseContainsNoSecret(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	session := startLogin(t, h, principal("usr_self"))
	if err := h.service.CompleteSubscriptionLogin(ctx, principal("usr_self"), session.ID, "code"); err != nil {
		t.Fatalf("CompleteSubscriptionLogin: %v", err)
	}
	items, err := h.service.List(ctx, principal("usr_self"))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if strings.Contains(string(marshalAny(t, items)), testToken) {
		t.Fatal("List 回傳機密")
	}
	available, err := h.service.Available(ctx, "usr_self")
	if err != nil || strings.Contains(string(marshalAny(t, available)), testToken) {
		t.Fatalf("Available 回傳機密: err=%v", err)
	}
	receipts, err := h.service.Receipts(ctx, "", 10)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("Receipts = %+v, err=%v", receipts, err)
	}
	encoded := marshalAny(t, receipts)
	if strings.Contains(string(encoded), testToken) || strings.Contains(string(encoded), "login-code") {
		t.Fatal("收據含敏感資料")
	}
}
