package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/contextpack"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	defaultGlobalLimit  = 6
	defaultUserLimit    = 2
	defaultScanInterval = time.Second
	scanBatchLimit      = 200
)

// Messages 是 orchestrator 對 messaging 模組的需求；由 messaging.Service 實作。
type Messages interface {
	ListRooms(context.Context, protocol.Principal) ([]protocol.Room, error)
	Since(context.Context, string, string, int64, int) ([]protocol.Message, error)
	Responders(context.Context, string, string, string) ([]string, error)
	GetRoom(context.Context, protocol.Principal, string) (protocol.Room, error)
	PostFinal(context.Context, string, string, string, string, string) (protocol.Message, error)
	FinalByRun(context.Context, string, string, string) (protocol.Message, error)
}

// Users 是 orchestrator 對 identity 模組的需求；由 identity.Directory 實作。
type Users interface {
	GetUser(context.Context, string) (protocol.User, error)
	ActiveUsers(context.Context) ([]protocol.User, error)
	Principal(context.Context, string) (protocol.Principal, error)
	PendingDisables(context.Context) ([]protocol.User, error)
	FinishDisable(context.Context, string) error
}

// Bots 是 orchestrator 對 bots 模組的需求；由 bots.Service 實作。
type Bots interface {
	Get(context.Context, string, string) (protocol.Bot, error)
}

// Policies 是 orchestrator 對 governance 模組的需求；由 governance.Service 實作。
type Policies interface {
	Effective(context.Context, string) (protocol.Policy, error)
	RecordUsage(context.Context, protocol.UsageRecord) error
}

// Builder 是 orchestrator 對 contextpack 的需求；由 contextpack.Builder 實作。
type Builder interface {
	Build(context.Context, contextpack.BuildInput) (protocol.Snapshot, error)
}

// Runner 執行一個已保留名額的 run；由 Lifecycle 或組裝層轉接器實作。
type Runner interface {
	Execute(context.Context, protocol.Run) error
}

// SchedulerOptions 設定排程器的全域上限與補掃間隔；零值使用預設值。
type SchedulerOptions struct {
	TaskTick     func(context.Context, string) error
	GlobalLimit  int
	ScanInterval time.Duration

	// GroupTrigger is installed only by M2 composition. handled prevents the
	// ordinary trigger from admitting an already-guarded bot reply. wait
	// leaves this room cursor untouched until the source run is finalized.
	GroupTrigger func(context.Context, string, protocol.Message) (handled, wait bool, err error)
}

type pairKey struct {
	ownerID string
	botID   string
	roomID  string
}

// Scheduler 補掃已提交的訊息、建立 run，並依上限與擁有者輪流把 run 交給 Runner。
type Scheduler struct {
	repo     *Repository
	messages Messages
	users    Users
	policy   Policies
	runner   Runner
	events   *bus.Client

	globalLimit  int
	scanInterval time.Duration
	taskTick     func(context.Context, string) error
	groupTrigger func(context.Context, string, protocol.Message) (bool, bool, error)

	scanMu sync.Mutex
	mu     sync.Mutex
	closed bool
	cancel context.CancelFunc
	loopWG sync.WaitGroup
	wg     sync.WaitGroup

	wake chan struct{}

	running      map[string]bool
	pairs        map[pairKey]int
	ownerActive  map[string]int
	globalActive int
	lastOwner    string
}

// NewScheduler 建立排程器；runner 可在建構時以閉包接尚未建好的 Lifecycle，但啟動前必須非 nil。
func NewScheduler(repo *Repository, m Messages, users Users, policy Policies, runner Runner, events *bus.Client, opts SchedulerOptions) *Scheduler {
	if opts.GlobalLimit <= 0 {
		opts.GlobalLimit = defaultGlobalLimit
	}
	if opts.ScanInterval <= 0 {
		opts.ScanInterval = defaultScanInterval
	}
	return &Scheduler{
		repo:         repo,
		messages:     m,
		users:        users,
		policy:       policy,
		runner:       runner,
		events:       events,
		globalLimit:  opts.GlobalLimit,
		scanInterval: opts.ScanInterval,
		groupTrigger: opts.GroupTrigger,
		taskTick:     opts.TaskTick,
		wake:         make(chan struct{}, 1),
		running:      make(map[string]bool),
		pairs:        make(map[pairKey]int),
		ownerActive:  make(map[string]int),
	}
}

func (s *Scheduler) ready() error {
	if s.repo == nil || s.messages == nil || s.users == nil || s.policy == nil {
		return errors.New("orchestrator: 排程器缺少必要依賴")
	}
	if s.runner == nil {
		return errors.New("orchestrator: 排程器尚未設定 runner")
	}
	return nil
}

// Scan 補掃所有有效成員的房間並派發可執行的 run；可重複呼叫，結果以持久資料為準。
func (s *Scheduler) Scan(ctx context.Context) error {
	if err := s.ready(); err != nil {
		return err
	}
	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil
	}

	users, err := s.users.ActiveUsers(ctx)
	if err != nil {
		return fmt.Errorf("orchestrator: 列出有效使用者: %w", err)
	}
	for _, user := range users {
		if s.taskTick != nil {
			if err := s.taskTick(ctx, user.ID); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		principal, err := s.users.Principal(ctx, user.ID)
		if err != nil {
			return fmt.Errorf("orchestrator: 建立使用者 principal: %w", err)
		}
		rooms, err := s.messages.ListRooms(ctx, principal)
		if err != nil {
			return fmt.Errorf("orchestrator: 列出使用者房間: %w", err)
		}
		for _, room := range rooms {
			if err := s.scanRoom(ctx, user.ID, room.ID); err != nil {
				return err
			}
		}
	}
	return s.dispatchQueued(ctx)
}

func (s *Scheduler) scanRoom(ctx context.Context, ownerID, roomID string) error {
	cursor, err := s.repo.Cursor(ctx, ownerID, roomID)
	if err != nil {
		return err
	}
	for {
		messages, err := s.messages.Since(ctx, ownerID, roomID, cursor, scanBatchLimit)
		if err != nil {
			return fmt.Errorf("orchestrator: 讀取房間新訊息: %w", err)
		}
		if len(messages) == 0 {
			return nil
		}
		for _, message := range messages {
			var responders []string
			handled := false
			if s.groupTrigger != nil && message.AuthorKind == "bot" {
				var wait bool
				handled, wait, err = s.groupTrigger(ctx, ownerID, message)
				if err != nil {
					return fmt.Errorf("orchestrator: bot 轉交判斷: %w", err)
				}
				if wait {
					return nil
				}
			}
			if !handled {
				responders, err = s.messages.Responders(ctx, ownerID, roomID, message.ID)
				if err != nil {
					return fmt.Errorf("orchestrator: 決定訊息回應者: %w", err)
				}
			}
			if _, err := s.repo.RecordTrigger(ctx, Trigger{
				OwnerUserID: ownerID,
				RoomID:      roomID,
				MessageID:   message.ID,
				Seq:         message.Seq,
				BotIDs:      responders,
			}); err != nil {
				return err
			}
			cursor = message.Seq
		}
		if len(messages) < scanBatchLimit {
			return nil
		}
	}
}

func (s *Scheduler) dispatchQueued(ctx context.Context) error {
	queued, err := s.repo.Queued(ctx)
	if err != nil {
		return err
	}
	if len(queued) == 0 {
		return nil
	}

	byOwner := make(map[string][]protocol.Run)
	owners := make([]string, 0)
	for _, run := range queued {
		if _, ok := byOwner[run.OwnerUserID]; !ok {
			owners = append(owners, run.OwnerUserID)
		}
		byOwner[run.OwnerUserID] = append(byOwner[run.OwnerUserID], run)
	}
	sort.Strings(owners)
	limits := make(map[string]int)

	for {
		s.mu.Lock()
		if s.closed || s.globalActive >= s.globalLimit {
			s.mu.Unlock()
			return nil
		}
		start := s.nextOwnerLocked(owners)
		s.mu.Unlock()

		dispatched := false
		for offset := 0; offset < len(owners); offset++ {
			ownerID := owners[(start+offset)%len(owners)]
			limit, ok := limits[ownerID]
			if !ok {
				policy, err := s.policy.Effective(ctx, ownerID)
				if err != nil {
					return fmt.Errorf("orchestrator: 讀取使用者政策: %w", err)
				}
				limit = policy.MaxConcurrentRuns
				if limit <= 0 {
					limit = defaultUserLimit
				}
				limits[ownerID] = limit
			}

			s.mu.Lock()
			if s.closed || s.globalActive >= s.globalLimit {
				s.mu.Unlock()
				return nil
			}
			if s.ownerActive[ownerID] >= limit {
				s.mu.Unlock()
				continue
			}
			run, index, ok := s.pickRunLocked(byOwner[ownerID])
			if !ok {
				s.mu.Unlock()
				continue
			}
			byOwner[ownerID] = append(byOwner[ownerID][:index], byOwner[ownerID][index+1:]...)
			s.reserveLocked(run)
			s.mu.Unlock()

			dispatched = true
			go s.execute(ctx, run)
			break
		}
		if !dispatched {
			return nil
		}
	}
}

func (s *Scheduler) nextOwnerLocked(owners []string) int {
	if s.lastOwner == "" {
		return 0
	}
	index := sort.SearchStrings(owners, s.lastOwner)
	if index < len(owners) && owners[index] == s.lastOwner {
		return (index + 1) % len(owners)
	}
	return index % len(owners)
}

func (s *Scheduler) pickRunLocked(runs []protocol.Run) (protocol.Run, int, bool) {
	for index, run := range runs {
		if s.running[run.ID] {
			continue
		}
		key := pairKey{ownerID: run.OwnerUserID, botID: run.BotID, roomID: run.RoomID}
		if s.pairs[key] > 0 {
			continue
		}
		return run, index, true
	}
	return protocol.Run{}, 0, false
}

func (s *Scheduler) reserveLocked(run protocol.Run) {
	s.running[run.ID] = true
	s.pairs[pairKey{ownerID: run.OwnerUserID, botID: run.BotID, roomID: run.RoomID}]++
	s.ownerActive[run.OwnerUserID]++
	s.globalActive++
	s.lastOwner = run.OwnerUserID
	s.wg.Add(1)
}

func (s *Scheduler) execute(ctx context.Context, run protocol.Run) {
	defer s.wg.Done()
	defer s.release(run)
	if err := s.runner.Execute(ctx, run); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		slog.Warn("orchestrator: 執行 run 失敗", "module", "orchestrator", "user_id", run.OwnerUserID, "run_id", run.ID, "code", errorCode(err))
	}
}

func (s *Scheduler) release(run protocol.Run) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, run.ID)
	key := pairKey{ownerID: run.OwnerUserID, botID: run.BotID, roomID: run.RoomID}
	if s.pairs[key] <= 1 {
		delete(s.pairs, key)
	} else {
		s.pairs[key]--
	}
	if s.ownerActive[run.OwnerUserID] <= 1 {
		delete(s.ownerActive, run.OwnerUserID)
	} else {
		s.ownerActive[run.OwnerUserID]--
	}
	if s.globalActive > 0 {
		s.globalActive--
	}
}

// Run 啟動排程迴圈：先立即補掃，之後依 ScanInterval 週期補掃，並在喚醒事件到達時提前補掃。
func (s *Scheduler) Run(ctx context.Context) error {
	if err := s.ready(); err != nil {
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.loopWG.Add(1)
	s.mu.Unlock()
	defer s.loopWG.Done()
	defer cancel()

	if s.events != nil {
		unsubscribe, err := s.events.Subscribe(
			[]bus.EventType{bus.MessageCreated, bus.PolicyChanged},
			func(context.Context, bus.Event) { s.notify() },
			bus.SubOptions{Capacity: 16},
		)
		if err != nil {
			return fmt.Errorf("orchestrator: 訂閱排程喚醒事件: %w", err)
		}
		defer unsubscribe()
	}

	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-runCtx.Done():
			return nil
		case <-timer.C:
		case <-s.wake:
		}
		if err := s.Scan(runCtx); err != nil && runCtx.Err() == nil {
			slog.Warn("orchestrator: 排程補掃失敗", "module", "orchestrator", "code", errorCode(err))
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(s.scanInterval)
	}
}

func (s *Scheduler) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Close 停止排程迴圈與喚醒訂閱，並在 ctx 期限內等待執行中的 run 結束。
func (s *Scheduler) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		if s.cancel != nil {
			s.cancel()
		}
	}
	s.mu.Unlock()

	if err := waitForGroup(ctx, &s.loopWG); err != nil {
		return err
	}
	return waitForGroup(ctx, &s.wg)
}

func waitForGroup(ctx context.Context, group *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func errorCode(err error) string {
	var protoErr *protocol.Error
	if errors.As(err, &protoErr) && protoErr.Code != "" {
		return protoErr.Code
	}
	return "internal"
}
