package bus_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
)

func event(t *testing.T, kind bus.EventType) bus.Event {
	t.Helper()
	created, err := bus.NewEvent(kind, nil, nil)
	if err != nil {
		t.Fatalf("建立 %s 事件: %v", kind, err)
	}
	return created
}

func TestPublishAndSubscribeDenied(t *testing.T) {
	instance := bus.New()
	defer instance.Close(context.Background())

	client := instance.For("identity")
	if _, err := client.Subscribe([]bus.EventType{bus.RunStateChanged}, func(context.Context, bus.Event) {}, bus.SubOptions{}); err == nil {
		t.Error("identity 訂閱 run.state_changed 應被拒絕")
	}
	if err := instance.For("gateway").Publish(context.Background(), event(t, bus.BotCreated)); err == nil {
		t.Error("gateway 發出 bot.created 應被拒絕")
	}
	if err := client.Publish(context.Background(), event(t, bus.BotCreated)); err == nil {
		t.Error("identity 發出 bot.created 應被拒絕")
	}
	if err := client.Publish(context.Background(), event(t, bus.TaskCreated)); err == nil {
		t.Error("尚未啟用的事件應被拒絕")
	}
	if err := client.Publish(context.Background(), bus.Event{ID: "evt_unknown", Type: bus.EventType("unknown.event")}); err == nil {
		t.Error("未知事件應被拒絕")
	}
	if subs := instance.Subscriptions(); len(subs) != 0 {
		t.Errorf("拒絕後不應留下訂閱：%v", subs)
	}
}

func TestPublishDeliversAndUnsubscribe(t *testing.T) {
	instance := bus.New()
	defer instance.Close(context.Background())

	got := make(chan bus.Event, 2)
	unsubscribe, err := instance.For("gateway").Subscribe(
		[]bus.EventType{bus.BotCreated},
		func(_ context.Context, ev bus.Event) { got <- ev },
		bus.SubOptions{Capacity: 2},
	)
	if err != nil {
		t.Fatalf("訂閱: %v", err)
	}
	if subs := instance.Subscriptions(); len(subs) != 1 || subs[0] != (bus.Subscription{Module: "gateway", Type: bus.BotCreated}) {
		t.Fatalf("實際訂閱：%v", subs)
	}
	first := event(t, bus.BotCreated)
	if err := instance.For("bots").Publish(context.Background(), first); err != nil {
		t.Fatalf("發佈: %v", err)
	}
	select {
	case delivered := <-got:
		if delivered.ID != first.ID {
			t.Errorf("收到事件 %s，期望 %s", delivered.ID, first.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("事件沒有送達")
	}
	unsubscribe()
	if subs := instance.Subscriptions(); len(subs) != 0 {
		t.Errorf("取消訂閱後仍有訂閱：%v", subs)
	}
}

func TestSlowSubscriberDropsOldest(t *testing.T) {
	instance := bus.New()
	defer instance.Close(context.Background())

	release := make(chan struct{})
	handled := make(chan string, 4)
	_, err := instance.For("gateway").Subscribe(
		[]bus.EventType{bus.BotCreated},
		func(_ context.Context, ev bus.Event) {
			handled <- ev.ID
			<-release
		},
		bus.SubOptions{Capacity: 2},
	)
	if err != nil {
		t.Fatalf("訂閱: %v", err)
	}
	publisher := instance.For("bots")
	first := event(t, bus.BotCreated)
	if err := publisher.Publish(context.Background(), first); err != nil {
		t.Fatalf("發佈第一筆: %v", err)
	}
	select {
	case <-handled:
	case <-time.After(time.Second):
		t.Fatal("第一筆事件沒有進入 handler")
	}
	events := []bus.Event{{}, {}, {}, {}}
	for index := range events {
		events[index] = event(t, bus.BotCreated)
		if err := publisher.Publish(context.Background(), events[index]); err != nil {
			t.Fatalf("發佈第 %d 筆: %v", index+1, err)
		}
	}
	if dropped := instance.Dropped(); dropped != 2 {
		t.Errorf("丟棄計數=%d，期望 2", dropped)
	}
	close(release)
	seen := []string{first.ID}
	deadline := time.After(2 * time.Second)
	for len(seen) < 3 {
		select {
		case id := <-handled:
			seen = append(seen, id)
		case <-deadline:
			t.Fatalf("只處理 %d 筆事件", len(seen))
		}
	}
	if seen[1] != events[2].ID || seen[2] != events[3].ID {
		t.Errorf("處理順序=%v，期望最後兩筆 %s、%s", seen, events[2].ID, events[3].ID)
	}
}

func TestCloseDrainsWithDeadline(t *testing.T) {
	t.Run("handler finishes", func(t *testing.T) {
		instance := bus.New()
		started := make(chan struct{})
		release := make(chan struct{})
		_, err := instance.For("gateway").Subscribe(
			[]bus.EventType{bus.BotCreated},
			func(context.Context, bus.Event) {
				close(started)
				<-release
			},
			bus.SubOptions{Capacity: 1},
		)
		if err != nil {
			t.Fatalf("訂閱: %v", err)
		}
		if err := instance.For("bots").Publish(context.Background(), event(t, bus.BotCreated)); err != nil {
			t.Fatalf("發佈: %v", err)
		}
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("handler 沒有開始")
		}
		closed := make(chan error, 1)
		go func() { closed <- instance.Close(context.Background()) }()
		select {
		case err := <-closed:
			t.Fatalf("handler 未完成就結束 Close: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		select {
		case err := <-closed:
			if err != nil {
				t.Fatalf("Close: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Close 沒有等待 handler 結束")
		}
	})

	t.Run("deadline exceeded", func(t *testing.T) {
		instance := bus.New()
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		_, err := instance.For("gateway").Subscribe(
			[]bus.EventType{bus.BotCreated},
			func(context.Context, bus.Event) {
				once.Do(func() { close(started) })
				<-release
			},
			bus.SubOptions{Capacity: 2},
		)
		if err != nil {
			t.Fatalf("訂閱: %v", err)
		}
		publisher := instance.For("bots")
		for range 2 {
			if err := publisher.Publish(context.Background(), event(t, bus.BotCreated)); err != nil {
				t.Fatalf("發佈: %v", err)
			}
		}
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("handler 沒有開始")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		if err := instance.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Close err=%v，期望 context.DeadlineExceeded", err)
		}
		close(release)
	})
}

func TestStrictClientPanicsOnDenied(t *testing.T) {
	instance := bus.New()
	instance.Strict = true
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Error("strict 模式拒絕訂閱應 panic")
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := instance.Close(shutdownCtx); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	_, _ = instance.For("gateway").Subscribe(
		[]bus.EventType{bus.BotArchived},
		func(context.Context, bus.Event) {},
		bus.SubOptions{},
	)
}

func TestConcurrentPublishOrderIndependent(t *testing.T) {
	instance := bus.New()
	defer instance.Close(context.Background())
	var received atomic.Int64
	_, err := instance.For("gateway").Subscribe(
		[]bus.EventType{bus.BotCreated},
		func(context.Context, bus.Event) { received.Add(1) },
		bus.SubOptions{Capacity: 128},
	)
	if err != nil {
		t.Fatalf("訂閱: %v", err)
	}
	publisher := instance.For("bots")
	var wait sync.WaitGroup
	for range 32 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if err := publisher.Publish(context.Background(), event(t, bus.BotCreated)); err != nil {
				t.Errorf("併發發佈: %v", err)
			}
		}()
	}
	wait.Wait()
	deadline := time.Now().Add(2 * time.Second)
	for received.Load() < 32 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := received.Load(); got != 32 {
		t.Errorf("收到 %d 筆事件，期望 32", got)
	}
}
