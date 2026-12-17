package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	testDataDir     = "/opt/alca-data"
	testHelper      = "/var/run/alca-helper.sock"
	testOrigin      = "https://alca.example.ts.net"
	testFinalAnswer = "已完成：這是測試引擎的最終回覆。"
)

type fakeAccounts struct {
	mu      sync.Mutex
	dataDir string
	users   map[string]host.UnixUser
}

func (f *fakeAccounts) CreateUser(_ context.Context, name string) (host.UnixUser, error) {
	short := name
	if len(short) > 4 && short[:5] == "alca-" {
		short = short[5:]
	}
	home := filepath.Join(f.dataDir, "homes", short)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return host.UnixUser{}, err
	}
	for _, dir := range []string{
		"workspace", "library", "library/private", "library/team",
		"inbox", "bots", ".alca", ".alca/workspaces",
	} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(dir)), 0o700); err != nil {
			return host.UnixUser{}, err
		}
	}
	for path, content := range map[string]string{
		"library/private/USER.md": "# 使用者偏好\n- 使用繁體中文。\n",
		"library/team/TEAM.md":    "# 團隊共通資訊\n- 測試團隊。\n",
	} {
		if err := os.WriteFile(filepath.Join(home, filepath.FromSlash(path)), []byte(content), 0o600); err != nil {
			return host.UnixUser{}, err
		}
	}
	unix := host.UnixUser{Name: "alca-" + short, Home: home, UID: 1001}
	f.mu.Lock()
	if f.users == nil {
		f.users = make(map[string]host.UnixUser)
	}
	if _, ok := f.users[unix.Name]; !ok {
		unix.UID = 1001 + uint32(len(f.users))
	}
	f.users[unix.Name] = unix
	f.mu.Unlock()
	return unix, nil
}

func (f *fakeAccounts) DisableUser(context.Context, string) error      { return nil }
func (f *fakeAccounts) DeleteUser(context.Context, string) error       { return nil }
func (f *fakeAccounts) SetACL(context.Context, string, host.ACL) error { return nil }
func (f *fakeAccounts) EnsureWorker(context.Context, string) error     { return nil }
func (f *fakeAccounts) StopWorker(context.Context, string) error       { return nil }

type fakeKeys struct{}

func (fakeKeys) Key(context.Context) ([]byte, error) {
	return bytes.Repeat([]byte{0x42}, 32), nil
}

type fakeFS struct{}

func (fakeFS) Clone(_ context.Context, _, dst string) error {
	return os.MkdirAll(dst, 0o700)
}

type recordingLogins struct {
	mu         sync.Mutex
	identities []host.WorkerIdentity
}

func (r *recordingLogins) StartLogin(_ context.Context, identity host.WorkerIdentity, _ string) (host.LoginFlow, error) {
	r.mu.Lock()
	r.identities = append(r.identities, identity)
	r.mu.Unlock()
	return &fakeLoginFlow{}, nil
}

type fakeLoginFlow struct{}

func (fakeLoginFlow) URL(context.Context) (string, error) {
	return "https://example.invalid/login", nil
}
func (fakeLoginFlow) Complete(context.Context, string) ([]byte, error) {
	return []byte("token"), nil
}
func (fakeLoginFlow) Close() error { return nil }

type fakeWorkers struct{}

func (fakeWorkers) Spawn(context.Context, host.SpawnSpec) (host.Process, error) {
	return nil, errors.New("測試_DISABLED_ENGINE 未使用 worker spawner")
}
func (fakeWorkers) Status(context.Context, host.WorkerIdentity) (host.WorkerStatus, error) {
	return host.WorkerStatus{}, nil
}
func (fakeWorkers) StopAttempt(context.Context, host.WorkerIdentity, string, string) error {
	return nil
}

type fakeEngine struct {
	mu       sync.Mutex
	run      *fakeEngineRun
	planCall int
}

func (f *fakeEngine) Plan(_ context.Context, _ protocol.Bot, _ protocol.User) (engine.EnginePlan, error) {
	f.mu.Lock()
	f.planCall++
	f.mu.Unlock()
	return engine.EnginePlan{
		Engine: "claude-code", Model: "claude-sonnet-4",
		CredentialID: "cred_own_claude_sub", Source: "own_claude_sub",
	}, nil
}

func (f *fakeEngine) Start(_ context.Context, spec engine.RunSpec) (engine.Run, error) {
	run := &fakeEngineRun{
		events: make(chan protocol.AttemptEvent, 1),
		done:   make(chan struct{}),
	}
	run.events <- protocol.AttemptEvent{
		RunID: spec.RunID, AttemptID: spec.AttemptID, Seq: 1,
		Event: protocol.EngineEvent{Type: "text.done", Text: testFinalAnswer},
	}
	f.mu.Lock()
	f.run = run
	f.mu.Unlock()
	return run, nil
}

func (f *fakeEngine) EnsureStopped(context.Context, protocol.User, string, string) error { return nil }
func (f *fakeEngine) Checkpoint(context.Context, string, string, string, string) (string, bool, error) {
	return "", false, nil
}

type fakeEngineRun struct {
	events chan protocol.AttemptEvent
	done   chan struct{}
	once   sync.Once
}

func (r *fakeEngineRun) Events() <-chan protocol.AttemptEvent { return r.events }
func (r *fakeEngineRun) Interrupt() error {
	r.once.Do(func() { close(r.done) })
	return nil
}
func (r *fakeEngineRun) Wait() (engine.Result, error) {
	r.once.Do(func() { close(r.done) })
	return engine.Result{Status: "completed", FinalText: testFinalAnswer}, nil
}

func staticFS() fstest.MapFS {
	return fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>ok</html>")}}
}

func testConfig(t *testing.T, suffix string) Config {
	t.Helper()
	return Config{
		Listen:          "127.0.0.1:0",
		PublicOrigin:    testOrigin,
		DataDir:         filepath.Join(t.TempDir(), "data"),
		HelperSocket:    testHelper,
		ClaudeBin:       "/usr/local/bin/claude",
		ServiceUID:      501,
		AdminGID:        20,
		GlobalLimit:     2,
		ShutdownSeconds: 5,
	}
}

func bootstrapOwner(t *testing.T, ctx context.Context, app *App) string {
	t.Helper()
	params, err := json.Marshal(map[string]string{"name": "tester", "display_name": "測試擁有者"})
	if err != nil {
		t.Fatal(err)
	}
	request := rpc.Request{ID: "req_owner", Method: "bootstrap.create_owner", Params: params}
	response := app.control.HandleRequest(ctx, request)
	if response.Error != nil {
		t.Fatalf("bootstrap.create_owner: %+v", response.Error)
	}
	var created struct {
		UserID     string `json:"user_id"`
		InviteCode string `json:"invite_code"`
	}
	if err := json.Unmarshal(response.Result, &created); err != nil {
		t.Fatalf("解析 bootstrap 結果: %v", err)
	}
	return created.InviteCode
}

func testDeps(cfg Config, logins host.Logins, engineService orchestrator.Engine) Dependencies {
	return Dependencies{
		Accounts: &fakeAccounts{dataDir: cfg.DataDir},
		Workers:  fakeWorkers{},
		Logins:   logins,
		Keys:     fakeKeys{},
		FS:       fakeFS{},
		Engine:   engineService,
		Static:   staticFS(),
	}
}

func TestAssembleDependenciesAndMigrations(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "deps")
	engineService := &fakeEngine{}
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, engineService))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	sets := migrationSets()
	seen := make(map[string]bool)
	for _, set := range sets {
		if set.Module == "" || set.FS == nil {
			t.Fatalf("遷移集不完整: %+v", set)
		}
		seen[set.Module] = true
	}
	for _, module := range []string{
		"audit", "identity", "governance", "files", "credentials", "bots",
		"messaging", "sharing", "engine", "orchestrator",
	} {
		if !seen[module] {
			t.Errorf("缺少遷移模組 %s", module)
		}
	}
	if seen["contextpack"] {
		t.Error("contextpack 沒有資料表，不應放入遷移清單")
	}
	rows, err := app.db.Read(ctx).Query(`SELECT module, name FROM store_migrations ORDER BY module, name`)
	if err != nil {
		t.Fatalf("查詢遷移紀錄: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("讀取遷移紀錄: %v", err)
	}
	if count == 0 {
		t.Error("Migration 沒有落地任何 SQL")
	}
}

func TestEngineWorkerIdentityUsesConfiguredDataDir(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "engine")
	engineService := &fakeEngine{}
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, engineService))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	tests := []struct {
		name     string
		unixUser string
		userID   string
		wantHome string
		wantErr  bool
	}{
		{name: "完整欄位", unixUser: "alca-alcatest", userID: "usr_1", wantHome: filepath.Join(cfg.DataDir, "homes", "alcatest")},
		{name: "缺少 uid", unixUser: "alca-alcatest", userID: "usr_1", wantHome: "needs-uid", wantErr: true},
		{name: "沒有使用者", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			uid := uint32(1002)
			if tt.wantErr && tt.wantHome == "needs-uid" {
				uid = 0
			}
			identities := &workerIdentities{
				users: userStub{user: protocol.User{
					ID: tt.userID, UnixUser: tt.unixUser, UnixUID: uid,
				}},
				dataDir: cfg.DataDir,
			}
			got, err := identities.WorkerIdentity(ctx, tt.userID)
			if tt.wantErr {
				if err == nil {
					t.Fatal("應回傳錯誤")
				}
				return
			}
			if err != nil {
				t.Fatalf("WorkerIdentity: %v", err)
			}
			if got.Home != tt.wantHome || got.UID != 1002 || got.UserID != tt.userID {
				t.Fatalf("身分不正確: %+v", got)
			}
		})
	}
}

type userStub struct{ user protocol.User }

func (u userStub) GetUser(context.Context, string) (protocol.User, error) { return u.user, nil }

func TestCredentialsWorkerIdentityUsesConfiguredDataDir(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "creds")
	logins := &recordingLogins{}
	engineService := &fakeEngine{}
	app, err := Assemble(ctx, cfg, testDeps(cfg, logins, engineService))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	bootstrapOwner(t, ctx, app)
	user, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatalf("查詢 owner: %v", err)
	}
	principal := protocol.Principal{UserID: user.ID, Role: "owner"}
	if _, err := app.credentialService.StartSubscriptionLogin(ctx, principal, "claude_sub"); err != nil {
		t.Fatalf("StartSubscriptionLogin: %v", err)
	}
	logins.mu.Lock()
	defer logins.mu.Unlock()
	if len(logins.identities) != 1 {
		t.Fatalf("StartLogin 呼叫次數 = %d，期望 1", len(logins.identities))
	}
	identity := logins.identities[0]
	want := filepath.Join(cfg.DataDir, "homes", "tester")
	if identity.Home != want || identity.UID == 0 || identity.Name != "alca-tester" {
		t.Fatalf("StartLogin 收到的 worker 身分不正確: %+v", identity)
	}
}

func TestM1ActualSubscriptionsMatch(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "subs")
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, &fakeEngine{}))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	startCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _ = app.scheduler.Run(startCtx) }()
	waitFor(t, 2*time.Second, func() bool {
		return subscriptionEqual(app.events.Subscriptions(), bus.ActiveSubscriptions("M1"))
	})
	if got, want := app.events.Subscriptions(), bus.ActiveSubscriptions("M1"); !subscriptionEqual(got, want) {
		t.Fatalf("實際訂閱與 M1 不符\n got=%+v\nwant=%+v", got, want)
	}
}

func subscriptionEqual(got, want []bus.Subscription) bool {
	key := func(items []bus.Subscription) []string {
		result := make([]string, len(items))
		for index, item := range items {
			result[index] = item.Module + "/" + string(item.Type)
		}
		sort.Strings(result)
		return result
	}
	return reflect.DeepEqual(key(got), key(want))
}

func TestNoIdentityFallback(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "identity")
	identities := &workerIdentities{
		users:   userStub{user: protocol.User{}},
		dataDir: cfg.DataDir,
	}
	_, err := identities.WorkerIdentity(ctx, "usr_missing")
	if err == nil {
		t.Fatal("缺少欄位時不得退回 coordinator 身分")
	}
	identities.users = userStub{user: protocol.User{ID: "usr_missing", UnixUser: "alca-missing", UnixUID: 0}}
	if _, err := identities.WorkerIdentity(ctx, "usr_missing"); err == nil {
		t.Fatal("uid 為 0 時不得退回 coordinator 身分")
	}
	identities = &workerIdentities{
		users:   failingUsers{},
		dataDir: cfg.DataDir,
	}
	if _, err := identities.WorkerIdentity(ctx, "usr_missing"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("查無成員時應回傳原本錯誤: %v", err)
	}
}

type failingUsers struct{}

func (failingUsers) GetUser(context.Context, string) (protocol.User, error) {
	return protocol.User{}, identity.ErrNotFound
}

func TestLoopbackOnlyAndHTTPSOrigin(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:7800", "[::1]:7800"} {
		if err := validateLoopback(listen); err != nil {
			t.Errorf("%s 應允許: %v", listen, err)
		}
	}
	for _, listen := range []string{"0.0.0.0:7800", ":7800", "192.168.1.1:7800"} {
		if err := validateLoopback(listen); err == nil {
			t.Errorf("%s 應拒絕", listen)
		}
	}
	for _, origin := range []string{"http://alca.example", "https://alca.example/path", "https://"} {
		if err := validatePublicOrigin(origin); err == nil {
			t.Errorf("public_origin %q 應拒絕", origin)
		}
	}
	if err := validatePublicOrigin("https://alca.example.ts.net"); err != nil {
		t.Errorf("HTTPS origin 應通過: %v", err)
	}
}

func TestGracefulShutdownOrder(t *testing.T) {
	cfg := testConfig(t, "close")
	app, err := Assemble(context.Background(), cfg, testDeps(cfg, &recordingLogins{}, &fakeEngine{}))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if err := app.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := app.Close(context.Background()); err != nil {
		t.Fatalf("重複 Close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "db", "alca.sqlite")); err != nil {
		t.Errorf("Close 後資料庫路徑應仍可查: %v", err)
	}
}

func TestSQLiteEndToEndReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cfg := testConfig(t, "e2e")
	engineService := &fakeEngine{}
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, engineService))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	inviteCode := bootstrapOwner(t, ctx, app)
	user, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatalf("查詢 owner: %v", err)
	}
	bot, err := app.botFiles.Main(ctx, user.ID)
	if err != nil {
		t.Fatalf("查詢 bootstrap 建立的主 bot: %v", err)
	}
	persona, err := app.botFiles.ReadPersona(ctx, user.ID, bot.ID)
	if err != nil || !strings.Contains(persona, "主 bot") {
		t.Fatalf("bootstrap 回傳時應已有 persona，實際 %q (%v)", persona, err)
	}

	handler := app.Handler()
	cookie := pairDevice(t, ctx, handler, inviteCode)
	room := requestJSON(t, ctx, handler, http.MethodPost, "/api/v1/rooms", cookie,
		map[string]any{"client_id": "room_e2e_1", "title": "端到端測試"})
	var roomRecord protocol.Room
	if err := json.Unmarshal(room, &roomRecord); err != nil || roomRecord.ID == "" {
		t.Fatalf("建房間失敗: %s (%v)", room, err)
	}
	if roomRecord.WorkspaceVersion == "" {
		t.Error("省略版本時應凍結預設工作區")
	}
	ack := requestJSON(t, ctx, handler, http.MethodPost,
		"/api/v1/rooms/"+roomRecord.ID+"/messages", cookie,
		map[string]any{"client_id": "msg_e2e_1", "text": "請回覆測試訊息"})
	var messageAck protocol.MessageAck
	if err := json.Unmarshal(ack, &messageAck); err != nil || messageAck.ID == "" {
		t.Fatalf("送訊息失敗: %s (%v)", ack, err)
	}

	go func() { _ = app.scheduler.Run(ctx) }()
	waitFor(t, 10*time.Second, func() bool {
		engineService.mu.Lock()
		defer engineService.mu.Unlock()
		return engineService.run != nil
	})
	// History and run finalization commit separately. Require both views to
	// converge on the exact same reply, rather than comparing different instants.
	waitFor(t, 10*time.Second, func() bool {
		history := requestJSON(t, ctx, handler, http.MethodGet,
			"/api/v1/rooms/"+roomRecord.ID+"/messages", cookie, nil)
		var messages protocol.Items[protocol.Message]
		if err := json.Unmarshal(history, &messages); err != nil {
			t.Fatalf("讀取訊息歷史: %s (%v)", history, err)
		}
		var finalID string
		for _, message := range messages.Items {
			if message.AuthorKind == "bot" && message.Text == testFinalAnswer {
				if finalID != "" || message.ID == "" {
					t.Fatalf("最終回覆應只有一則且具有識別碼: %+v", messages.Items)
				}
				finalID = message.ID
			}
		}
		runsRaw := requestJSON(t, ctx, handler, http.MethodGet,
			"/api/v1/runs?room_id="+roomRecord.ID, cookie, nil)
		var runs protocol.Items[protocol.Run]
		if err := json.Unmarshal(runsRaw, &runs); err != nil || len(runs.Items) != 1 {
			t.Fatalf("run 數量不正確: %s (%v)", runsRaw, err)
		}
		return finalID != "" && runs.Items[0].State == protocol.RunCompleted &&
			runs.Items[0].FinalMessageID == finalID
	})
}

func TestPersonaReadyImmediatelyAfterCreateUser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := testConfig(t, "persona-ready")
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, &fakeEngine{}))
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	bootstrapOwner(t, ctx, app)
	owner, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatalf("查詢 owner: %v", err)
	}
	created, err := app.directory.CreateUser(ctx, protocol.Principal{
		UserID: owner.ID, Role: "owner", Capabilities: []string{"admin.roles"},
	}, protocol.UserSpec{
		ClientID: "persona-ready-member", Name: "member", DisplayName: "成員",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	bot, err := app.botFiles.Main(ctx, created.ID)
	if err != nil {
		t.Fatalf("查詢新建使用者的主 bot: %v", err)
	}
	persona, err := app.botFiles.ReadPersona(ctx, created.ID, bot.ID)
	if err != nil || !strings.Contains(persona, "主 bot") {
		t.Fatalf("CreateUser 回傳時應已有 persona，實際 %q (%v)", persona, err)
	}
	botDir, err := host.MemberHome(cfg.DataDir, created.Name)
	if err != nil {
		t.Fatalf("查詢成員家目錄: %v", err)
	}
	for _, name := range []string{"persona.md", "memory.md"} {
		if _, err := os.Stat(filepath.Join(botDir, "bots", bot.ID, name)); err != nil {
			t.Errorf("CreateUser 回傳時應已有 %s: %v", name, err)
		}
	}
}

func pairDevice(t *testing.T, ctx context.Context, handler http.Handler, code string) *http.Cookie {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"code":   code,
		"device": map[string]string{"name": "測試手機", "kind": "pwa"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/pair", bytes.NewReader(body))
	request = request.WithContext(ctx)
	request.Header.Set("Origin", testOrigin)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("配對失敗: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	cookies := recorder.Result().Cookies()
	for _, cookie := range cookies {
		if cookie.Name == gateway.SessionCookieName {
			return cookie
		}
	}
	t.Fatal("配對回應缺少 session cookie")
	return nil
}

func requestJSON(t *testing.T, ctx context.Context, handler http.Handler, method, path string, cookie *http.Cookie, body any) []byte {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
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

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待條件超時")
}

var _ fs.FS = staticFS()
var _ = store.Options{}

// 應用層測試替換 OS ACL；真 uid 與讀寫隔離由 hosttests 驗證。
func (fakeFS) MemberAccess(context.Context, string, uint32, bool) error { return nil }
