package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

// ErrClosed 表示資料庫已關閉，不再接受新的寫入。
var ErrClosed = errors.New("store: 資料庫已關閉")

type writeRequest struct {
	ctx     context.Context
	fn      func(*sql.Tx) error
	started atomic.Bool
	done    chan error
}

type writer struct {
	db        *sql.DB
	queue     chan *writeRequest
	stop      chan struct{}
	done      chan struct{}
	gate      sync.RWMutex
	closed    bool
	closeOnce sync.Once
}

func newWriter(db *sql.DB, queueSize int) *writer {
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	w := &writer{
		db:    db,
		queue: make(chan *writeRequest, queueSize),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go w.loop()
	return w
}

func (w *writer) loop() {
	defer close(w.done)
	for {
		select {
		case req := <-w.queue:
			w.handle(req)
		case <-w.stop:
			for {
				select {
				case req := <-w.queue:
					w.handle(req)
				default:
					return
				}
			}
		}
	}
}

func (w *writer) handle(req *writeRequest) {
	if err := req.ctx.Err(); err != nil {
		req.done <- err
		return
	}
	req.started.Store(true)
	if err := req.ctx.Err(); err != nil {
		req.done <- err
		return
	}
	req.done <- w.execute(req.ctx, req.fn)
}

func (w *writer) execute(ctx context.Context, fn func(*sql.Tx) error) (err error) {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: 開始交易: %w", err)
	}
	committed := false
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback()
			err = fmt.Errorf("store: 寫入 callback 發生 panic: %v", r)
			return
		}
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if err := fn(tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: 提交交易: %w", err)
	}
	committed = true
	return nil
}

func (w *writer) write(ctx context.Context, fn func(*sql.Tx) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return errors.New("store: 寫入 callback 不可為 nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	req := &writeRequest{
		ctx:  ctx,
		fn:   fn,
		done: make(chan error, 1),
	}

	w.gate.RLock()
	if w.closed {
		w.gate.RUnlock()
		return ErrClosed
	}
	select {
	case w.queue <- req:
		w.gate.RUnlock()
	case <-ctx.Done():
		w.gate.RUnlock()
		return ctx.Err()
	}

	select {
	case err := <-req.done:
		return err
	case <-ctx.Done():
		if !req.started.Load() {
			return ctx.Err()
		}
		return <-req.done
	}
}

func (w *writer) close() {
	w.closeOnce.Do(func() {
		w.gate.Lock()
		w.closed = true
		close(w.stop)
		w.gate.Unlock()
		<-w.done
	})
}
