package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type previewScriptEngine struct{ *testEngine }

func (e previewScriptEngine) Start(ctx context.Context, spec engine.RunSpec) (engine.Run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	text := "@研究員 接手"
	if spec.Bot.Kind == "worker" {
		text = "@主 bot 接手"
	}
	run := &testEngineRun{events: make(chan protocol.AttemptEvent), result: engine.Result{Status: "completed", FinalText: text}}
	e.mu.Lock()
	e.starts = append(e.starts, spec)
	e.mu.Unlock()
	return run, nil
}

func TestOptInGroupRoutesAndBoundedBotFollowup(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "group")
	cfg.GroupPreview = true
	base := &testEngine{plan: engine.EnginePlan{Engine: "claude-code", Model: "claude-sonnet-4", CredentialID: "cred_own_claude_sub", Source: "own_claude_sub"}}
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, previewScriptEngine{base}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	handler := app.Handler()
	if code, _ := requestStatusWithCookie(t, ctx, handler, http.MethodPost, "/api/v1/group-rooms", nil, map[string]any{"client_id": "grp", "title": "群組"}); code != http.StatusUnauthorized {
		t.Fatalf("anonymous group create = %d", code)
	}
	invite := bootstrapOwner(t, ctx, app)
	cookie := pairDevice(t, ctx, handler, invite)
	user, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	env := &e2eEnv{app: app, cfg: cfg, engine: base, handler: handler, cookie: cookie, user: user}
	raw := env.request(t, ctx, http.MethodPost, "/api/v1/preview/bots", map[string]any{"name": "研究員"})
	var worker protocol.Bot
	if err := json.Unmarshal(raw, &worker); err != nil || worker.Kind != "worker" {
		t.Fatalf("worker %s %v", raw, err)
	}
	raw = env.request(t, ctx, http.MethodPost, "/api/v1/group-rooms", map[string]any{"client_id": "grp", "title": "群組", "bot_ids": []string{worker.ID}})
	if err := json.Unmarshal(raw, &env.room); err != nil || env.room.Kind != "group" || env.room.LeadBotID == worker.ID {
		t.Fatalf("group %s %v", raw, err)
	}
	env.postMessage(t, ctx, "origin", "從主 bot 開始", "")
	var stop string
	waitFor(t, 8*time.Second, func() bool {
		if err := app.scheduler.Scan(ctx); err != nil {
			t.Fatal(err)
		}
		_ = app.db.Read(ctx).QueryRowContext(ctx, `SELECT halt_reason FROM orchestrator_handoffs WHERE owner_user_id=? AND halt_reason!=''`, user.ID).Scan(&stop)
		return stop != ""
	})
	if stop != "chain_pair_limit" {
		t.Fatalf("wrong stop reason %q", stop)
	}
	runs := env.runs(t, ctx)
	if len(runs) != 7 || base.count() != 7 {
		t.Fatalf("accepted group chain: runs=%d starts=%d", len(runs), base.count())
	}
	for _, run := range runs {
		if run.State != protocol.RunCompleted {
			t.Fatalf("run not completed: %+v", run)
		}
	}
	history := env.messages(t, ctx)
	if len(history) != 8 || history[0].AuthorKind != "user" {
		t.Fatalf("history %+v", history)
	}
	// Repeated reconstruction has no additional worker starts.
	for range 3 {
		if err := app.scheduler.Scan(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if base.count() != 7 {
		t.Fatalf("replayed group had %d starts", base.count())
	}
	var parent protocol.Run
	for _, run := range runs {
		if run.BotID == env.room.LeadBotID {
			parent = run
			break
		}
	}
	path := "/api/v1/group-rooms/" + env.room.ID + "/runs/" + parent.ID + "/task-batches"
	body := map[string]any{"client_id": "manual-1", "tasks": []map[string]string{{"assignee_bot_id": worker.ID, "instruction": "test receipt"}}}
	var batch struct {
		ID      string
		Pending int
		Ready   bool
	}
	if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, path, body), &batch); err != nil || batch.ID == "" || batch.Pending != 1 || batch.Ready {
		t.Fatalf("batch %+v %v", batch, err)
	}
	read := "/api/v1/group-rooms/" + env.room.ID + "/task-batches/" + batch.ID
	var got struct {
		ID      string
		Pending int
	}
	if err := json.Unmarshal(env.request(t, ctx, http.MethodGet, read, nil), &got); err != nil || got.ID != batch.ID || got.Pending != 1 {
		t.Fatalf("read %+v %v", got, err)
	}
	code, _ := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodGet, "/api/v1/group-rooms/not-this-room/task-batches/"+batch.ID, cookie, nil)
	if code != http.StatusNotFound {
		t.Fatalf("foreign room status=%d", code)
	}

	var finished struct {
		Ready              bool
		Succeeded, Pending int
	}
	waitFor(t, 5*time.Second, func() bool {
		if err := app.scheduler.Scan(ctx); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(env.request(t, ctx, http.MethodGet, read, nil), &finished); err != nil {
			t.Fatal(err)
		}
		return finished.Ready
	})
	if finished.Succeeded != 1 || finished.Pending != 0 || base.count() != 8 {
		t.Fatalf("group child aggregate %+v, starts=%d", finished, base.count())
	}

	listPath := "/api/v1/group-rooms/" + env.room.ID + "/task-batches"
	body["client_id"] = "manual-2"
	var second orchestrator.TaskBatch
	if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, path, body), &second); err != nil || second.ID == "" {
		t.Fatalf("second batch: %+v (%v)", second, err)
	}
	readSummaries := func(h http.Handler, cookie *http.Cookie) string {
		t.Helper()
		data := requestWithCookie(t, ctx, h, http.MethodGet, listPath, cookie, nil)
		var out orchestrator.TaskBatchHistory
		if err := json.Unmarshal(data, &out); err != nil || len(out.Items) != 2 || out.HasOlder || out.Items[0].ID != second.ID || out.Items[1].ID != batch.ID || out.Items[1].Succeeded != 1 {
			t.Fatalf("batch history: %s (%v)", data, err)
		}
		for _, key := range []string{"test receipt", "child_run_id", "result_message_id", "assignee_bot_id", "instruction"} {
			if strings.Contains(string(data), key) {
				t.Fatalf("private receipt detail: %s", data)
			}
		}
		return string(data)
	}
	before := readSummaries(handler, cookie)
	owner := protocol.Principal{UserID: user.ID, Role: "owner", Capabilities: []string{"admin.manage"}}
	outsider, err := app.directory.CreateUser(ctx, identity.ServicePrincipal("control"), protocol.UserSpec{Name: "outsider", DisplayName: "Outsider", ClientID: "group-history-outsider"})
	if err != nil {
		t.Fatal(err)
	}
	sessions := identity.NewSessions(app.db, app.directory, app.events.For("identity"))
	otherInvite, err := sessions.IssuePairCode(ctx, owner, outsider.ID, "invite")
	if err != nil {
		t.Fatal(err)
	}
	other := pairDevice(t, ctx, handler, otherInvite.Code)
	if status, _ := requestStatusWithCookie(t, ctx, handler, http.MethodGet, listPath, other, nil); status != http.StatusNotFound {
		t.Fatalf("nonparticipant status=%d", status)
	}

	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	reopened, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, base))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(ctx) })
	if after := readSummaries(reopened.Handler(), cookie); after != before {
		t.Fatal("receipt history changed across reopen")
	}
	// No human membership-removal route exists in this owner-only preview.
	// Exercise the persistence boundary directly for a former participant.
	if err := reopened.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM messaging_room_members WHERE owner_user_id=? AND room_id=? AND member_kind='user' AND member_id=?`, user.ID, env.room.ID, user.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{listPath, read} {
		if status, _ := requestStatusWithCookie(t, ctx, reopened.Handler(), http.MethodGet, target, cookie, nil); status != http.StatusNotFound {
			t.Fatalf("former participant %s returned %d", target, status)
		}
	}
	if err := reopened.Close(ctx); err != nil {
		t.Fatal(err)
	}

	cfg.GroupPreview = false
	downgraded, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, base))
	if downgraded != nil {
		_ = downgraded.Close(ctx)
	}
	if err == nil || !strings.Contains(err.Error(), "group_preview") {
		t.Fatalf("silent downgrade: %v", err)
	}
}

func TestDefaultModeOmitsGroupRoutesAndMigration(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "no-group")
	app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, &testEngine{}))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	var tables int
	if err := app.db.Read(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='orchestrator_handoffs'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("M1 preview tables=%d err=%v", tables, err)
	}
	code, _ := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodPost, "/api/v1/group-rooms", nil, map[string]any{"title": "never"})
	if code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("M1 preview route status=%d", code)
	}
	code, _ = requestStatusWithCookie(t, ctx, app.Handler(), http.MethodGet, "/api/v1/group-rooms/example/task-batches", nil, nil)
	if code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Fatalf("M1 batch history status=%d", code)
	}

}

type groupTaskScript struct {
	*testEngine
	block   bool
	failBot string
	running map[string]*testEngineRun
}

func (e *groupTaskScript) Start(ctx context.Context, spec engine.RunSpec) (engine.Run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.starts = append(e.starts, spec)
	if spec.Bot.ID == e.failBot {
		return nil, errors.New("scripted child start failure")
	}
	run := &testEngineRun{events: make(chan protocol.AttemptEvent, 1), result: engine.Result{Status: "completed", FinalText: "scripted result"}}
	if e.block {
		run.doneGate = &engineGate{}
	}
	e.running[spec.RunID] = run
	return run, nil
}

func (e *groupTaskScript) EnsureStopped(_ context.Context, _ protocol.User, runID, _ string) error {
	e.mu.Lock()
	r := e.running[runID]
	e.mu.Unlock()
	if r != nil {
		return r.Interrupt()
	}
	return nil
}

func TestGroupTaskLifecycleAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		cancel, restartDuringCancel bool
	}{
		{name: "partial_failure"},
		{name: "parent_cancel", cancel: true},
		{name: "parent_cancel_before_restart", cancel: true, restartDuringCancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cfg := testConfig(t, tc.name)
			cfg.GroupPreview = true
			script := &groupTaskScript{
				testEngine: &testEngine{plan: engine.EnginePlan{Engine: "claude-code", Model: "claude-sonnet-4", CredentialID: "cred_own_claude_sub", Source: "own_claude_sub"}},
				block:      tc.cancel, running: make(map[string]*testEngineRun),
			}
			deps := testDeps(cfg, &recordingLogins{}, script)
			env := &e2eEnv{cfg: cfg, engine: script.testEngine}
			reopen := func() {
				app, err := Assemble(ctx, cfg, deps)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = app.Close(context.Background()) })
				env.app, env.handler = app, app.Handler()
			}
			reopen()
			env.cookie = pairDevice(t, ctx, env.handler, bootstrapOwner(t, ctx, env.app))
			var err error
			env.user, err = env.app.directory.Owner(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var bots []protocol.Bot
			for _, name := range []string{"Research", "Review"} {
				var bot protocol.Bot
				if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, "/api/v1/preview/bots", map[string]any{"name": name}), &bot); err != nil || bot.ID == "" {
					t.Fatalf("create worker %+v: %v", bot, err)
				}
				bots = append(bots, bot)
			}
			if !tc.cancel {
				script.failBot = bots[1].ID
			}
			if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, "/api/v1/group-rooms", map[string]any{"client_id": "group", "title": "group", "bot_ids": []string{bots[0].ID, bots[1].ID}}), &env.room); err != nil {
				t.Fatal(err)
			}
			workerCtx, stopWorkers := context.WithCancel(ctx)
			defer stopWorkers()
			scanCtx := workerCtx
			scan := func() {
				if err := env.app.scheduler.Scan(scanCtx); err != nil {
					t.Fatal(err)
				}
			}
			env.postMessage(t, ctx, "parent", "begin", "")
			var parent protocol.Run
			waitFor(t, 5*time.Second, func() bool {
				scan()
				runs := env.runs(t, ctx)
				if len(runs) != 1 {
					return false
				}
				parent = runs[0]
				if tc.cancel {
					return parent.State == protocol.RunRunning && script.count() == 1
				}
				return parent.State == protocol.RunCompleted
			})
			path := "/api/v1/group-rooms/" + env.room.ID + "/runs/" + parent.ID + "/task-batches"
			body := map[string]any{"client_id": "batch", "tasks": []map[string]string{
				{"assignee_bot_id": bots[0].ID, "instruction": "research"},
				{"assignee_bot_id": bots[1].ID, "instruction": "review"},
			}}
			create := func() orchestrator.TaskBatch {
				var b orchestrator.TaskBatch
				if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, path, body), &b); err != nil {
					t.Fatal(err)
				}
				return b
			}
			initial := create()
			read := func() orchestrator.TaskBatch {
				var b orchestrator.TaskBatch
				if err := json.Unmarshal(env.request(t, ctx, http.MethodGet, "/api/v1/group-rooms/"+env.room.ID+"/task-batches/"+initial.ID, nil), &b); err != nil {
					t.Fatal(err)
				}
				return b
			}
			if initial.ID == "" || initial.Pending != 2 {
				t.Fatalf("batch start %+v", initial)
			}

			if tc.cancel {
				waitFor(t, 5*time.Second, func() bool { scan(); return script.count() == 2 })
				env.request(t, ctx, http.MethodPost, "/api/v1/runs/"+parent.ID+"/cancel", map[string]any{})
				if tc.restartDuringCancel {
					stopWorkers()
					if err := env.app.Close(ctx); err != nil {
						t.Fatal(err)
					}
					reopen()
					scanCtx = ctx
					var active protocol.Run
					for _, attempt := range script.specs() {
						if attempt.RunID != parent.ID {
							if err := json.Unmarshal(env.request(t, ctx, http.MethodGet, "/api/v1/runs/"+attempt.RunID, nil), &active); err != nil {
								t.Fatal(err)
							}
						}
					}
					if active.State != protocol.RunInterrupted {
						t.Fatalf("restart must reap child before cascade: %+v", active)
					}
				}
				var cascade orchestrator.TaskBatch
				waitFor(t, 5*time.Second, func() bool { scan(); cascade = read(); return cascade.Ready })
				if cascade.Cancelled != 2 {
					t.Fatalf("cascade %+v", cascade)
				}
				stopped := 0
				for _, child := range cascade.Tasks {
					script.mu.Lock()
					active := script.running[child.ChildRunID]
					script.mu.Unlock()
					if active != nil && active.wasStopped() {
						stopped++
						var run protocol.Run
						if err := json.Unmarshal(env.request(t, ctx, http.MethodGet, "/api/v1/runs/"+child.ChildRunID, nil), &run); err != nil || run.State != protocol.RunCancelled {
							t.Fatalf("child run not cancelled: %+v %v", run, err)
						}
						code, _ := requestStatusWithCookie(t, ctx, env.handler, http.MethodPost, "/api/v1/runs/"+run.ID+"/resume", env.cookie, map[string]any{"client_id": "after-cancel", "expected_attempt_id": run.CurrentAttemptID, "allow_fresh_attempt": true})
						if code != http.StatusConflict {
							t.Fatalf("resume after cascade: %d", code)
						}
					}
				}
				if stopped != 1 {
					t.Fatalf("expected one active child to be interrupted, got %d", stopped)
				}
			}
			if err := env.app.Close(ctx); err != nil {
				t.Fatal(err)
			}
			reopen()
			scanCtx = ctx
			if replay := create(); replay.ID != initial.ID {
				t.Fatalf("replay created batch %+v (first %s)", replay, initial.ID)
			}
			var done orchestrator.TaskBatch
			waitFor(t, 5*time.Second, func() bool { scan(); done = read(); return done.Ready })
			if done.Pending != 0 || len(done.Tasks) != 2 || done.Tasks[0].ChildRunID == "" || done.Tasks[1].ChildRunID == "" || done.Tasks[0].ChildRunID == done.Tasks[1].ChildRunID {
				t.Fatalf("invalid aggregate %+v", done)
			}
			if tc.cancel {
				if done.Cancelled != 2 || done.Succeeded != 0 || done.Failed != 0 {
					t.Fatalf("cancel aggregate after restart %+v", done)
				}
			} else if done.Succeeded != 1 || done.Failed != 1 || done.Cancelled != 0 || done.Tasks[0].ResultMessageID == "" || done.Tasks[1].ErrorCode == "" {
				t.Fatalf("partial-failure aggregate after restart %+v", done)
			}
			for range 3 {
				scan()
			}
			expectedStarts := 3
			if tc.cancel {
				expectedStarts = 2
			}
			if !reflect.DeepEqual(read(), done) || script.count() != expectedStarts {
				t.Fatalf("unstable aggregate or duplicate dispatch after replay: starts=%d", script.count())
			}
		})
	}
}

type groupVersionEngine struct {
	*testEngine
	first *engineGate
}

func (e groupVersionEngine) Start(_ context.Context, spec engine.RunSpec) (engine.Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run := &testEngineRun{events: make(chan protocol.AttemptEvent), result: engine.Result{FinalText: "完成"}}
	if len(e.starts) == 0 {
		run.doneGate = e.first
		run.result.FinalText = "@研究員 繼續同一版"
	}
	e.starts = append(e.starts, spec)
	return run, nil
}

func TestGroupHandoffKeepsOriginalWorkspace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cfg := testConfig(t, "group-workspace")
	cfg.GroupPreview = true
	base := &testEngine{plan: engine.EnginePlan{Engine: "claude-code", Model: "claude-sonnet-4", CredentialID: "cred_own_claude_sub", Source: "own_claude_sub"}}
	gate := &engineGate{}
	deps := testDeps(cfg, &recordingLogins{}, groupVersionEngine{base, gate})
	deps.FS = e2eFS{}
	app, err := Assemble(ctx, cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	defer gate.open()
	handler := app.Handler()
	cookie := pairDevice(t, ctx, handler, bootstrapOwner(t, ctx, app))
	owner, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	env := &e2eEnv{app: app, cfg: cfg, engine: base, handler: handler, cookie: cookie, user: owner}
	a := freezeE2EVersion(t, ctx, env, "first version")
	b := freezeE2EVersion(t, ctx, env, "second version")
	var worker protocol.Bot
	if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, "/api/v1/preview/bots", map[string]any{"name": "研究員"}), &worker); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(env.request(t, ctx, http.MethodPost, "/api/v1/group-rooms", map[string]any{"client_id": "workspace-group", "title": "workspace", "bot_ids": []string{worker.ID}, "workspace_version": a.Version}), &env.room); err != nil {
		t.Fatal(err)
	}
	scan := func() {
		if err := app.scheduler.Scan(ctx); err != nil {
			t.Fatal(err)
		}
	}
	env.postMessage(t, ctx, "start-a", "先在 A 開始", "")
	waitFor(t, 5*time.Second, func() bool { scan(); return base.count() == 1 })
	if specs := base.specs(); specs[0].Snapshot.WorkspaceVersion != a.Version {
		t.Fatalf("initial run not pinned to A: %+v", specs[0].Snapshot)
	}
	env.postMessage(t, ctx, "switch-b", "新工作切到 B", b.Version)
	gate.open()
	waitFor(t, 5*time.Second, func() bool {
		scan()
		return base.count() == 3
	})
	var handoff, nextHuman string
	for _, spec := range base.specs()[1:] {
		if spec.Bot.ID == worker.ID {
			handoff = spec.Snapshot.WorkspaceVersion
		} else {
			nextHuman = spec.Snapshot.WorkspaceVersion
		}
	}
	if handoff != a.Version || nextHuman != b.Version {
		t.Fatalf("handoff=%s want %s; new human=%s want %s", handoff, a.Version, nextHuman, b.Version)
	}
}
