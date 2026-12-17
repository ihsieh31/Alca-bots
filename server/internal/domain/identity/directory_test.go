package identity_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type fakeAccounts struct {
	mu          sync.Mutex
	created     map[string]host.UnixUser
	nextUID     uint32
	createErr   error
	disableErr  error
	createCalls int
	disableIds  []string
	hooks       []func(string)
}

func newFakeAccounts() *fakeAccounts {
	return &fakeAccounts{created: map[string]host.UnixUser{}, nextUID: 5000}
}

func (fake *fakeAccounts) CreateUser(_ context.Context, name string) (host.UnixUser, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.createCalls++
	if fake.createErr != nil {
		return host.UnixUser{}, fake.createErr
	}
	if existing, ok := fake.created[name]; ok {
		return existing, nil
	}
	unix := host.UnixUser{Name: name, Home: "/Users/" + name, UID: fake.nextUID}
	fake.nextUID++
	fake.created[name] = unix
	for _, hook := range fake.hooks {
		hook(name)
	}
	return unix, nil
}

func (fake *fakeAccounts) DisableUser(_ context.Context, name string) error {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.disableIds = append(fake.disableIds, name)
	return fake.disableErr
}

func (fake *fakeAccounts) DeleteUser(context.Context, string) error       { return nil }
func (fake *fakeAccounts) SetACL(context.Context, string, host.ACL) error { return nil }
func (fake *fakeAccounts) EnsureWorker(context.Context, string) error     { return nil }
func (fake *fakeAccounts) StopWorker(context.Context, string) error       { return nil }

type subscriber struct {
	mu     sync.Mutex
	events []bus.Event
	drain  func(context.Context) error
}

func (s *subscriber) collect(_ context.Context, event bus.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *subscriber) types() []bus.EventType {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]bus.EventType, 0, len(s.events))
	for _, event := range s.events {
		out = append(out, event.Type)
	}
	return out
}

func newHarness(t *testing.T) (*identity.Directory, *store.DB, *fakeAccounts, *subscriber) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "identity.db"), store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	if err := db.Migrate(context.Background(), []store.MigrationSet{identity.Migrations()}); err != nil {
		t.Fatalf("執行 migration: %v", err)
	}
	identityBus := bus.New()
	client := identityBus.For("identity")
	observed := &subscriber{drain: identityBus.Close}
	if _, err := identityBus.For("orchestrator").Subscribe(
		[]bus.EventType{bus.UserDisabled}, observed.collect, bus.SubOptions{Capacity: 16},
	); err != nil {
		t.Fatalf("訂閱事件: %v", err)
	}
	if _, err := identityBus.For("bots").Subscribe(
		[]bus.EventType{bus.UserCreated}, observed.collect, bus.SubOptions{Capacity: 16},
	); err != nil {
		t.Fatalf("訂閱建立事件: %v", err)
	}
	accounts := newFakeAccounts()
	directory := identity.NewDirectory(db, accounts, client, nil)
	t.Cleanup(func() {
		_ = identityBus.Close(context.Background())
		_ = db.Close()
	})
	return directory, db, accounts, observed
}

func bootstrap(t *testing.T, directory *identity.Directory) protocol.User {
	t.Helper()
	owner, err := directory.CreateOwner(context.Background(), protocol.UserSpec{
		ClientID: "owner-client", Name: "owner", DisplayName: "擁有者", Role: "owner",
	})
	if err != nil {
		t.Fatalf("建立擁有者: %v", err)
	}
	return owner
}

func principal(user protocol.User) protocol.Principal {
	return protocol.Principal{UserID: user.ID, Role: user.Role, Capabilities: []string{"admin.manage", "admin.roles"}}
}

func TestDirectoryPrincipalCapabilityMatrix(t *testing.T) {
	directory, _, _, _ := newHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, directory)
	member, err := directory.CreateUser(ctx, principal(owner), protocol.UserSpec{
		ClientID: "principal-member", Name: "member", DisplayName: "成員", Role: "member",
	})
	if err != nil {
		t.Fatalf("建立成員: %v", err)
	}
	admin, err := directory.CreateUser(ctx, principal(owner), protocol.UserSpec{
		ClientID: "principal-admin", Name: "admin", DisplayName: "管理員", Role: "member",
	})
	if err != nil {
		t.Fatalf("建立管理員: %v", err)
	}
	if err := directory.SetRole(ctx, principal(owner), admin.ID, "admin"); err != nil {
		t.Fatalf("任命管理員: %v", err)
	}

	common := []string{
		"room.read", "room.post", "bot.manage", "task.delegate", "team.ask",
		"files.request", "approval.decide", "grant.decide", "visibility.set",
		"credential.manage", "sandbox.use", "browser.use",
	}
	cases := []struct {
		name string
		user protocol.User
		want []string
	}{
		{name: "owner", user: owner, want: append(append([]string{}, common...), "admin.read", "admin.manage", "admin.roles")},
		{name: "admin", user: admin, want: append(append([]string{}, common...), "admin.read", "admin.manage")},
		{name: "member", user: member, want: append([]string{}, common...)},
	}
	for _, tc := range cases {
		got, err := directory.Principal(ctx, tc.user.ID)
		if err != nil {
			t.Fatalf("%s 查詢 principal: %v", tc.name, err)
		}
		assertDirectoryCapabilitySet(t, tc.name, got, tc.want)
	}
}

func assertDirectoryCapabilitySet(t *testing.T, name string, p protocol.Principal, want []string) {
	t.Helper()
	got := append([]string{}, p.Capabilities...)
	sort.Strings(got)
	sortedWant := append([]string{}, want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Fatalf("%s 能力不符:\n got=%v\nwant=%v", name, got, sortedWant)
	}
}

func TestOwnerCreatedOnce(t *testing.T) {
	directory, _, _, events := newHarness(t)
	ctx := context.Background()
	spec := protocol.UserSpec{ClientID: "owner-client", Name: "owner", DisplayName: "擁有者"}

	first, err := directory.CreateOwner(ctx, spec)
	if err != nil {
		t.Fatalf("第一次建立擁有者: %v", err)
	}
	if first.Role != "owner" || first.State != "active" || first.UnixUID == 0 {
		t.Fatalf("擁有者狀態不正確: %+v", first)
	}
	again, err := directory.CreateOwner(ctx, spec)
	if err != nil {
		t.Fatalf("相同請求重送: %v", err)
	}
	if again.ID != first.ID || again.UnixUID != first.UnixUID {
		t.Fatalf("重送應回原擁有者: first=%+v again=%+v", first, again)
	}
	other, err := directory.CreateOwner(ctx, protocol.UserSpec{
		ClientID: "other-client", Name: "other", DisplayName: "其他",
	})
	if !errors.Is(err, identity.ErrOwnerExists) {
		t.Fatalf("第二個擁有者應失敗: err=%v", err)
	}
	if other.ID != "" {
		t.Fatalf("失敗時不應回傳使用者: %+v", other)
	}
	// Drain the asynchronous subscriber before counting, so neither a late event
	// nor a duplicate can hide behind scheduling.
	if err := events.drain(ctx); err != nil {
		t.Fatalf("等待事件處理完畢: %v", err)
	}
	if got := events.types(); len(got) != 1 || got[0] != bus.UserCreated {
		t.Fatalf("user.created 應只發一次: %v", got)
	}
}

func TestProvisionRetrySameUID(t *testing.T) {
	directory, db, accounts, events := newHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, directory)
	accounts.mu.Lock()
	accounts.createErr = errors.New("helper 暫時故障")
	accounts.mu.Unlock()
	spec := protocol.UserSpec{ClientID: "member-client", Name: "member", DisplayName: "成員", Role: "member"}
	if _, err := directory.CreateUser(ctx, principal(owner), spec); err == nil {
		t.Fatal("helper 失敗時應回錯")
	}
	var state string
	if err := db.Read(ctx).QueryRowContext(ctx,
		`SELECT state FROM identity_users WHERE client_id = ?`, spec.ClientID,
	).Scan(&state); err != nil {
		t.Fatalf("查詢 provisioning 狀態: %v", err)
	}
	if state != "provisioning" {
		t.Fatalf("提交後應為 provisioning: %s", state)
	}
	accounts.mu.Lock()
	accounts.createErr = nil
	accounts.mu.Unlock()
	if err := directory.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	user, err := directory.GetUser(ctx, "usr_"+requestHashSuffix(spec.ClientID))
	if err != nil {
		t.Fatalf("查詢恢復後的使用者: %v", err)
	}
	if user.State != "active" || user.UnixUID == 0 {
		t.Fatalf("恢復後應為 active: %+v", user)
	}
	accounts.mu.Lock()
	createCalls := accounts.createCalls
	accounts.mu.Unlock()
	if createCalls != 3 {
		t.Fatalf("helper 應在失敗、重送與 Recover 各呼叫一次: %d", createCalls)
	}
	waitForEvents(t, events, 2)
}

func TestCreateUserKeyConflict(t *testing.T) {
	directory, _, _, _ := newHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, directory)
	base := protocol.UserSpec{ClientID: "member-client", Name: "member", DisplayName: "成員", Role: "member"}
	if _, err := directory.CreateUser(ctx, principal(owner), base); err != nil {
		t.Fatalf("建立成員: %v", err)
	}
	changed := base
	changed.DisplayName = "改過的名稱"
	if _, err := directory.CreateUser(ctx, principal(owner), changed); !errors.Is(err, identity.ErrConflict) {
		t.Fatalf("相同 client_id 不同內容應衝突: err=%v", err)
	}
}

func TestRoleMatrixAndOwnerProtection(t *testing.T) {
	directory, _, _, _ := newHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, directory)
	ownerPrincipal := principal(owner)
	member, err := directory.CreateUser(ctx, ownerPrincipal, protocol.UserSpec{
		ClientID: "member-client", Name: "member", DisplayName: "成員", Role: "member",
	})
	if err != nil {
		t.Fatalf("建立成員: %v", err)
	}
	memberPrincipal := protocol.Principal{UserID: member.ID, Role: member.Role}
	if _, err := directory.CreateUser(ctx, memberPrincipal, protocol.UserSpec{
		ClientID: "forbidden-client", Name: "forbidden", DisplayName: "禁止",
	}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("member 不應建立使用者: err=%v", err)
	}
	if _, err := directory.CreateUser(ctx, ownerPrincipal, protocol.UserSpec{
		ClientID: "admin-client", Name: "admin", DisplayName: "管理員", Role: "admin",
	}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("CreateUser 不應任命 admin: err=%v", err)
	}
	if err := directory.SetRole(ctx, ownerPrincipal, member.ID, "admin"); err != nil {
		t.Fatalf("owner 任命 admin: %v", err)
	}
	adminPrincipal := protocol.Principal{UserID: member.ID, Role: "admin"}
	if _, err := directory.CreateUser(ctx, adminPrincipal, protocol.UserSpec{
		ClientID: "admin-created", Name: "created", DisplayName: "新成員", Role: "member",
	}); err != nil {
		t.Fatalf("admin 應可建立 member: %v", err)
	}
	if _, err := directory.CreateUser(ctx, adminPrincipal, protocol.UserSpec{
		ClientID: "admin-escalate", Name: "escalate", DisplayName: "升級", Role: "admin",
	}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("admin 不應任命 admin: err=%v", err)
	}
	if err := directory.SetRole(ctx, adminPrincipal, owner.ID, "member"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("admin 不應變更 owner: err=%v", err)
	}
	if err := directory.SetRole(ctx, ownerPrincipal, owner.ID, "member"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("owner 不能被降級: err=%v", err)
	}
	if err := directory.DisableUser(ctx, ownerPrincipal, owner.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("owner 不能被停用: err=%v", err)
	}
}

func TestDisableIntentPrecedesHostStop(t *testing.T) {
	directory, _, accounts, events := newHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, directory)
	member, err := directory.CreateUser(ctx, principal(owner), protocol.UserSpec{
		ClientID: "member-client", Name: "member", DisplayName: "成員", Role: "member",
	})
	if err != nil {
		t.Fatalf("建立 member: %v", err)
	}
	stopped := make(chan struct{})
	accounts.hooks = []func(string){func(string) { close(stopped) }}

	var stopCalled bool
	accounts.createErr = nil
	accounts.disableErr = errors.New("helper 不可達")
	if err := directory.DisableUser(ctx, principal(owner), member.ID); err != nil {
		t.Fatalf("停用意圖: %v", err)
	}
	select {
	case <-stopped:
		t.Fatal("DisableUser 不應呼叫 helper 停用")
	default:
		stopCalled = false
	}
	user, err := directory.GetUser(ctx, member.ID)
	if err != nil {
		t.Fatalf("查詢停用狀態: %v", err)
	}
	if user.State != "disabled" || user.DisabledAt == nil {
		t.Fatalf("停用意圖應先提交: %+v", user)
	}
	pending, err := directory.PendingDisables(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != member.ID {
		t.Fatalf("待收尾清單不正確: pending=%+v err=%v", pending, err)
	}
	if err := directory.Recover(ctx); err != nil {
		t.Fatalf("Recover 不得提前停用 OS 帳號: %v", err)
	}
	if len(accounts.disableIds) != 0 {
		t.Fatalf("Recover 不應停用 OS 帳號: %v", accounts.disableIds)
	}
	if err := directory.FinishDisable(ctx, member.ID); !errors.Is(err, accounts.disableErr) {
		t.Fatalf("FinishDisable 應回報 helper 錯誤: err=%v", err)
	}
	if !stopCalled && len(accounts.disableIds) != 1 {
		t.Fatalf("FinishDisable 應呼叫 helper: %v", accounts.disableIds)
	}
	accounts.disableErr = nil
	if err := directory.FinishDisable(ctx, member.ID); err != nil {
		t.Fatalf("重試 FinishDisable: %v", err)
	}
	pending, err = directory.PendingDisables(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("收尾後不應有待停用: pending=%v err=%v", pending, err)
	}
	waitForEvents(t, events, 2)
}

func waitForEvents(t *testing.T, events *subscriber, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(events.types()) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 %d 個事件逾時: %v", want, events.types())
}

func requestHashSuffix(clientID string) string {
	sum := sha256.Sum256([]byte(clientID))
	return fmt.Sprintf("%x", sum[:16])
}
