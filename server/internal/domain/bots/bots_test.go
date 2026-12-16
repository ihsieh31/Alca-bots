package bots_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type fakeUsers struct {
	mu    sync.Mutex
	users []protocol.User
}

func (f *fakeUsers) ActiveUsers(context.Context) ([]protocol.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]protocol.User(nil), f.users...), nil
}

func (f *fakeUsers) add(user protocol.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users = append(f.users, user)
}

type fakeBotFiles struct {
	mu      sync.Mutex
	persona map[string]string
}

func newFakeBotFiles() *fakeBotFiles {
	return &fakeBotFiles{persona: map[string]string{}}
}

func (f *fakeBotFiles) EnsureBotFiles(context.Context, string, string) error { return nil }

func (f *fakeBotFiles) ReadBotFile(_ context.Context, ownerID, botID, name string) ([]byte, error) {
	if name != "persona.md" {
		return nil, errors.New("不允許的 bot 檔案")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	content, ok := f.persona[ownerID+"/"+botID]
	if !ok {
		return nil, files.ErrNotFound
	}
	return []byte(content), nil
}

func (f *fakeBotFiles) setPersona(ownerID, botID, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.persona[ownerID+"/"+botID] = content
}

type eventRecorder struct {
	mu     sync.Mutex
	events []bus.Event
}

func (r *eventRecorder) collect(_ context.Context, ev bus.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *eventRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

type fixture struct {
	service *bots.Service
	db      *store.DB
	users   *fakeUsers
	files   *fakeBotFiles
	bus     *bus.Bus
	events  *eventRecorder
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "bots.db"), store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	if err := db.Migrate(ctx, []store.MigrationSet{bots.Migrations()}); err != nil {
		t.Fatalf("執行 migration: %v", err)
	}
	users := &fakeUsers{}
	botFiles := newFakeBotFiles()
	busInstance := bus.New()
	service := bots.New(db, users, botFiles, busInstance.For("bots"))
	events := &eventRecorder{}
	if _, err := busInstance.For("gateway").Subscribe(
		[]bus.EventType{bus.BotCreated}, events.collect, bus.SubOptions{Capacity: 64},
	); err != nil {
		t.Fatalf("訂閱 bot.created: %v", err)
	}
	if err := service.SubscribeCreated(busInstance.For("bots")); err != nil {
		t.Fatalf("訂閱 user.created: %v", err)
	}
	fx := &fixture{service: service, db: db, users: users, files: botFiles, bus: busInstance, events: events}
	t.Cleanup(func() {
		_ = service.Close()
		_ = busInstance.Close(ctx)
		_ = db.Close()
	})
	return fx
}

func publishUserCreated(t *testing.T, fx *fixture, userID string) {
	t.Helper()
	payload, err := bus.MarshalPayload(bus.UserCreatedEvent{UserID: userID, UnixUser: userID})
	if err != nil {
		t.Fatalf("序列化 user.created: %v", err)
	}
	event, err := bus.NewEvent(bus.UserCreated, []string{userID}, payload)
	if err != nil {
		t.Fatalf("建立 user.created: %v", err)
	}
	if err := fx.bus.For("identity").Publish(context.Background(), event); err != nil {
		t.Fatalf("發出 user.created: %v", err)
	}
}

func waitForEventCount(t *testing.T, recorder *eventRecorder, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if recorder.count() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 %d 個事件逾時，實際 %d", want, recorder.count())
}

func countActiveMains(t *testing.T, fx *fixture, ownerID string) int {
	t.Helper()
	var count int
	if err := fx.db.Read(context.Background()).QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM bots_bots WHERE owner_id = ? AND kind = 'main' AND archived_at IS NULL`, ownerID,
	).Scan(&count); err != nil {
		t.Fatalf("計算主 bot: %v", err)
	}
	return count
}

func TestEnsureMainConcurrentExactlyOne(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	const ownerID = "usr_alice"

	const goroutines = 12
	start := make(chan struct{})
	results := make(chan protocol.Bot, goroutines)
	errs := make(chan error, goroutines)
	for range goroutines {
		go func() {
			<-start
			bot, err := fx.service.EnsureMain(ctx, ownerID)
			if err != nil {
				errs <- err
				return
			}
			results <- bot
		}()
	}
	close(start)
	first := <-results
	for range goroutines - 1 {
		bot := <-results
		if bot.ID != first.ID {
			t.Fatalf("併發建立應回同一個 bot: %s != %s", bot.ID, first.ID)
		}
	}
	select {
	case err := <-errs:
		t.Fatalf("併發建立失敗: %v", err)
	default:
	}
	if got := countActiveMains(t, fx, ownerID); got != 1 {
		t.Fatalf("主 bot 數量 = %d, want 1", got)
	}
	waitForEventCount(t, fx.events, 1)
	if got := fx.events.count(); got != 1 {
		t.Fatalf("bot.created 次數 = %d, want 1", got)
	}
}

func TestRecoverMissedUserEvent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	fx.users.add(protocol.User{ID: "usr_bob", Name: "bob", State: "active"})

	if err := fx.service.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	bot, err := fx.service.Main(ctx, "usr_bob")
	if err != nil {
		t.Fatalf("補建後查主 bot: %v", err)
	}
	if bot.OwnerID != "usr_bob" || bot.Kind != "main" {
		t.Fatalf("補建結果不正確: %+v", bot)
	}
	if err := fx.service.Recover(ctx); err != nil {
		t.Fatalf("重複 Recover: %v", err)
	}
	if got := countActiveMains(t, fx, "usr_bob"); got != 1 {
		t.Fatalf("重複補建後主 bot 數量 = %d, want 1", got)
	}
	waitForEventCount(t, fx.events, 1)
}

func TestPersonaExistingFilePreserved(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	const ownerID = "usr_carol"
	first, err := fx.service.EnsureMain(ctx, ownerID)
	if err != nil {
		t.Fatalf("第一次 EnsureMain: %v", err)
	}
	fx.files.setPersona(ownerID, first.ID, "# 自訂角色\n")
	second, err := fx.service.EnsureMain(ctx, ownerID)
	if err != nil {
		t.Fatalf("第二次 EnsureMain: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("重複建立應回同一個 bot")
	}
	persona, err := fx.service.ReadPersona(ctx, ownerID, first.ID)
	if err != nil {
		t.Fatalf("ReadPersona: %v", err)
	}
	if persona != "# 自訂角色\n" {
		t.Fatalf("既有 persona 被覆寫: %q", persona)
	}
}

func TestBotOwnerScope(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	alice, err := fx.service.EnsureMain(ctx, "usr_alice")
	if err != nil {
		t.Fatalf("建立 Alice 主 bot: %v", err)
	}
	if _, err := fx.service.EnsureMain(ctx, "usr_bob"); err != nil {
		t.Fatalf("建立 Bob 主 bot: %v", err)
	}
	if _, err := fx.service.Get(ctx, "usr_bob", alice.ID); !isNotFound(err) {
		t.Fatalf("跨 owner Get 應回 not_found，實際 %v", err)
	}
	if _, err := fx.service.ReadPersona(ctx, "usr_bob", alice.ID); !isNotFound(err) {
		t.Fatalf("跨 owner ReadPersona 應回 not_found，實際 %v", err)
	}
	if _, err := fx.service.Get(ctx, "usr_alice", "bot_missing"); !isNotFound(err) {
		t.Fatalf("不存在的 bot 應回 not_found，實際 %v", err)
	}
}

func TestUserCreatedSubscribesAndEnsuresMain(t *testing.T) {
	fx := newFixture(t)
	const ownerID = "usr_dave"
	fx.users.add(protocol.User{ID: ownerID, Name: "dave", State: "active"})
	publishUserCreated(t, fx, ownerID)

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := fx.service.Main(context.Background(), ownerID); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("user.created 沒有建立主 bot")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitForEventCount(t, fx.events, 1)
}

func isNotFound(err error) bool {
	var protocolErr *protocol.Error
	return errors.As(err, &protocolErr) && protocolErr.Code == "not_found"
}
