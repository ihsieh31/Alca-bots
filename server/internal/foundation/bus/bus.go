package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultCapacity = 64
	closeTimeout    = 5 * time.Second
)

// Subscription 是一組實際註冊的 (模組, 事件)。
type Subscription struct {
	Module string
	Type   EventType
}

// SubOptions 設定單一訂閱者的佇列容量；Capacity <= 0 時用預設值。
type SubOptions struct {
	Capacity int
}

// Unsubscribe 移除一筆訂閱，可以安全重複呼叫。
type Unsubscribe func()

type subscriber struct {
	module  string
	event   EventType
	handler func(context.Context, Event)
	queue   chan Event
	done    chan struct{}
	stop    chan struct{}
	once    sync.Once
}

func (s *subscriber) close() {
	s.once.Do(func() { close(s.stop) })
}

// Bus 是行程內的事件匯流排；Strict 讓非法發佈與訂閱直接 panic。
type Bus struct {
	Strict bool

	mu        sync.RWMutex
	stage     string
	subs      map[EventType][]*subscriber
	active    map[Subscription]int
	closed    bool
	closeOnce sync.Once
	closeDone chan struct{}
	closeErr  error
	dropped   atomic.Uint64
}

type Client struct {
	bus    *Bus
	module string
}

type contextKey int

const busClientKey contextKey = 0

// New 建立空的 bus；Strict 由組裝層依環境設定。
func New() *Bus {
	return &Bus{
		stage:     "M1",
		subs:      make(map[EventType][]*subscriber),
		active:    make(map[Subscription]int),
		closeDone: make(chan struct{}),
		Strict:    strictBuild,
	}
}

const strictBuild = false

// For 回傳綁定模組名稱的用戶端；模組不能改換身分。
func (b *Bus) For(module string) *Client {
	return &Client{bus: b, module: module}
}

// WithClient 把綁定模組的 client 放進 context，供事件 helper 使用。
func (c *Client) WithClient(ctx context.Context) context.Context {
	return context.WithValue(ctx, busClientKey, c)
}

// ClientFromContext 取出組裝層放入的綁定 client。
func ClientFromContext(ctx context.Context) (*Client, bool) {
	c, ok := ctx.Value(busClientKey).(*Client)
	return c, ok
}

// Publish 非阻塞送到所有符合的訂閱者；佇列滿時丟最舊事件並計數。
func (c *Client) Publish(ctx context.Context, ev Event) error {
	if err := c.authorizePublish(ev.Type); err != nil {
		return err
	}
	if ev.ID == "" {
		return errors.New("事件缺少 id")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("發佈事件: %w", err)
	}
	if ev.UserIDs == nil {
		ev.UserIDs = []string{}
	}
	if ev.Payload == nil {
		ev.Payload = json.RawMessage("{}")
	}

	c.bus.mu.RLock()
	if c.bus.closed {
		c.bus.mu.RUnlock()
		return errors.New("bus 已關閉")
	}
	targets := append([]*subscriber(nil), c.bus.subs[ev.Type]...)
	c.bus.mu.RUnlock()

	for _, target := range targets {
		select {
		case <-target.done:
			continue
		default:
		}
		enqueue(target, ev, &c.bus.dropped)
	}
	return nil
}

func enqueue(target *subscriber, ev Event, dropped *atomic.Uint64) {
	select {
	case target.queue <- ev:
		return
	default:
	}
	select {
	case <-target.queue:
		dropped.Add(1)
	default:
	}
	select {
	case target.queue <- ev:
	default:
	}
}

// Subscribe 只接受 events.md 登記給此模組的事件型別。
func (c *Client) Subscribe(types []EventType, handler func(context.Context, Event), opts SubOptions) (Unsubscribe, error) {
	if handler == nil {
		return nil, errors.New("事件處理函式不能為 nil")
	}
	for _, event := range types {
		if err := c.checkSubscribe(event); err != nil {
			return nil, c.denied(err)
		}
	}
	capacity := opts.Capacity
	if capacity <= 0 {
		capacity = defaultCapacity
	}

	c.bus.mu.Lock()
	if c.bus.closed {
		c.bus.mu.Unlock()
		return nil, errors.New("bus 已關閉")
	}
	var created []*subscriber
	for _, event := range types {
		sub := &subscriber{
			module:  c.module,
			event:   event,
			handler: handler,
			queue:   make(chan Event, capacity),
			done:    make(chan struct{}),
			stop:    make(chan struct{}),
		}
		created = append(created, sub)
		c.bus.subs[event] = append(c.bus.subs[event], sub)
		key := Subscription{Module: c.module, Type: event}
		c.bus.active[key]++
	}
	c.bus.mu.Unlock()

	for _, sub := range created {
		go c.bus.runSubscriber(sub)
	}
	return func() {
		for _, sub := range created {
			c.removeSubscriber(sub)
		}
	}, nil
}

func (c *Client) authorizePublish(event EventType) error {
	reg, ok := Registry[event]
	if !ok {
		return c.denied(fmt.Errorf("未知事件 %q", event))
	}
	if reg.Publisher != c.module {
		return c.denied(fmt.Errorf("模組 %q 不得發出事件 %q", c.module, event))
	}
	if activePublishers[c.bus.stage][event] != c.module {
		return c.denied(fmt.Errorf("階段 %s 未啟用事件 %q", c.bus.stage, event))
	}
	return nil
}

func (c *Client) checkSubscribe(event EventType) error {
	if _, ok := Registry[event]; !ok {
		return fmt.Errorf("未知事件 %q", event)
	}
	for _, active := range activeSubscriptions[c.bus.stage] {
		if active.Module == c.module && active.Type == event {
			return nil
		}
	}
	return fmt.Errorf("模組 %q 不得訂閱事件 %q", c.module, event)
}

func (c *Client) denied(err error) error {
	if c.bus.Strict {
		panic(err)
	}
	return err
}

func (c *Client) removeSubscriber(sub *subscriber) {
	c.bus.mu.Lock()
	if list := c.bus.subs[sub.event]; len(list) > 0 {
		for i, candidate := range list {
			if candidate == sub {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(c.bus.subs, sub.event)
		} else {
			c.bus.subs[sub.event] = list
		}
	}
	key := Subscription{Module: c.module, Type: sub.event}
	if c.bus.active[key] > 0 {
		c.bus.active[key]--
		if c.bus.active[key] == 0 {
			delete(c.bus.active, key)
		}
	}
	c.bus.mu.Unlock()
	sub.close()
}

func (b *Bus) runSubscriber(sub *subscriber) {
	defer close(sub.done)
	for {
		select {
		case ev := <-sub.queue:
			sub.handler(context.Background(), ev)
		case <-sub.stop:
			for len(sub.queue) > 0 {
				sub.handler(context.Background(), <-sub.queue)
			}
			return
		}
	}
}

// Subscriptions 回傳目前實際註冊的 (模組, 事件)，順序固定。
func (b *Bus) Subscriptions() []Subscription {
	b.mu.RLock()
	defer b.mu.RUnlock()
	result := make([]Subscription, 0, len(b.active))
	for key := range b.active {
		result = append(result, key)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Type == result[j].Type {
			return result[i].Module < result[j].Module
		}
		return result[i].Type < result[j].Type
	})
	return result
}

// Dropped 回傳因訂閱者佇列已滿而丟棄的最舊事件數。
func (b *Bus) Dropped() uint64 { return b.dropped.Load() }

// Close 停止接收新事件，並等待已進入的 handler 結束；超過期限回 context.DeadlineExceeded。
func (b *Bus) Close(ctx context.Context) error {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed = true
		var pending []*subscriber
		for _, list := range b.subs {
			pending = append(pending, list...)
		}
		b.mu.Unlock()

		deadline := closeTimeout
		if limit, ok := ctx.Deadline(); ok {
			if remaining := time.Until(limit); remaining > 0 && remaining < deadline {
				deadline = remaining
			}
		}
		timer := time.NewTimer(deadline)
		defer timer.Stop()

		var wait sync.WaitGroup
		wait.Add(len(pending))
		finished := make(chan struct{})
		go func() {
			wait.Wait()
			close(finished)
		}()
		for _, sub := range pending {
			go func(target *subscriber) {
				defer wait.Done()
				<-target.done
			}(sub)
			sub.close()
		}

		select {
		case <-finished:
		case <-timer.C:
			b.closeErr = context.DeadlineExceeded
			for _, sub := range pending {
				sub.close()
			}
			select {
			case <-finished:
			case <-time.After(100 * time.Millisecond):
			}
		}
		close(b.closeDone)
	})
	<-b.closeDone
	return b.closeErr
}

func stagePublishers(stage string) map[EventType]string {
	return activePublishers[stage]
}
