package main

import (
	"context"
	"errors"
	"sync"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// engineGate 讓測試在 engine 的精確停機點暫停，不用時間 sleep 猜競爭順序。
type engineGate struct {
	mu     sync.Mutex
	opened bool
	wait   chan struct{}
}

func (g *engineGate) waitForOpen(ctx context.Context) error {
	g.mu.Lock()
	if g.opened {
		g.mu.Unlock()
		return nil
	}
	if g.wait == nil {
		g.wait = make(chan struct{})
	}
	wait := g.wait
	g.mu.Unlock()
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *engineGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opened {
		return
	}
	g.opened = true
	if g.wait != nil {
		close(g.wait)
	}
}

func (g *engineGate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opened = false
	g.wait = make(chan struct{})
}

// testEngine 是組裝在測試內的 orchestrator.Engine 替身，不是假 CLI，也不是真引擎。
type testEngine struct {
	mu              sync.Mutex
	plan            engine.EnginePlan
	starts          []engine.RunSpec
	run             *testEngineRun
	startGate       *engineGate
	doneGate        *engineGate
	events          []protocol.AttemptEvent
	result          engine.Result
	stopErr         error
	interruptOnStop bool
	beforeDone      func()
}

func (e *testEngine) Plan(context.Context, protocol.Bot, protocol.User) (engine.EnginePlan, error) {
	return e.plan, nil
}

func (e *testEngine) Start(ctx context.Context, spec engine.RunSpec) (engine.Run, error) {
	if e.startGate != nil {
		if err := e.startGate.waitForOpen(ctx); err != nil {
			return nil, err
		}
	}
	run := &testEngineRun{
		events:     make(chan protocol.AttemptEvent, len(e.events)+1),
		doneGate:   e.doneGate,
		result:     e.result,
		beforeDone: e.beforeDone,
	}
	for _, event := range e.events {
		event.RunID = spec.RunID
		event.AttemptID = spec.AttemptID
		run.events <- event
	}
	e.mu.Lock()
	e.starts = append(e.starts, spec)
	e.run = run
	e.mu.Unlock()
	return run, nil
}

func (e *testEngine) EnsureStopped(context.Context, protocol.User, string, string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.stopErr
	e.stopErr = nil
	if err == nil && e.interruptOnStop && e.run != nil {
		return e.run.Interrupt()
	}
	return err
}

func (e *testEngine) Checkpoint(context.Context, string, string, string, string) (string, bool, error) {
	return "", false, nil
}

func (e *testEngine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.starts)
}

func (e *testEngine) specs() []engine.RunSpec {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.RunSpec(nil), e.starts...)
}

type testEngineRun struct {
	events     chan protocol.AttemptEvent
	doneGate   *engineGate
	result     engine.Result
	beforeDone func()
	once       sync.Once
	mu         sync.Mutex
	stopped    bool
}

func (r *testEngineRun) Events() <-chan protocol.AttemptEvent { return r.events }

func (r *testEngineRun) Interrupt() error {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	if r.doneGate != nil {
		r.doneGate.open()
	}
	return nil
}

func (r *testEngineRun) Wait() (engine.Result, error) {
	if r.doneGate != nil {
		if err := r.doneGate.waitForOpen(context.Background()); err != nil {
			return engine.Result{}, err
		}
	}
	if r.beforeDone != nil {
		r.once.Do(func() { close(r.events) })
		r.beforeDone()
	}
	r.once.Do(func() { close(r.events) })
	result := r.result
	if result.Status == "" {
		result.Status = "completed"
	}
	if result.FinalText == "" {
		result.FinalText = testFinalAnswer
	}
	return result, nil
}

func (r *testEngineRun) wasStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

var (
	_                   orchestratorEngine = (*testEngine)(nil)
	errEngineGateClosed                    = errors.New("測試引擎閘門已關閉")
)

type orchestratorEngine interface {
	Plan(context.Context, protocol.Bot, protocol.User) (engine.EnginePlan, error)
	Start(context.Context, engine.RunSpec) (engine.Run, error)
	EnsureStopped(context.Context, protocol.User, string, string) error
	Checkpoint(context.Context, string, string, string, string) (string, bool, error)
}
