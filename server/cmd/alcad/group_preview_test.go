package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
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

	if err := app.Close(ctx); err != nil {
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
}
