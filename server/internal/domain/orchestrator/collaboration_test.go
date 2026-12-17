package orchestrator_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type taskDirectory struct{}

func (taskDirectory) CheckDelegation(_ context.Context, owner, from, to string) error {
	if owner != ownerA || from == to || to == "foreign" {
		return orchestrator.ErrNotFound
	}
	return nil
}

func newCollaboration(t *testing.T) (*fixture, *orchestrator.Collaboration) {
	t.Helper()
	f := newFixture(t)
	if err := f.db.Migrate(f.ctx, []store.MigrationSet{orchestrator.CollaborationMigrations()}); err != nil {
		t.Fatal(err)
	}
	return f, orchestrator.NewCollaboration(f.repo, taskDirectory{})
}

func finishRun(t *testing.T, f *fixture, run protocol.Run, attempt orchestrator.Attempt, finalID string) {
	t.Helper()
	final := orchestrator.Finalization{OwnerUserID: run.OwnerUserID, RoomID: run.RoomID, RunID: run.ID, BotID: run.BotID, Text: "result"}
	claimed, err := f.repo.ClaimFinal(f.ctx, attempt.ID, final)
	if err != nil || !claimed {
		t.Fatalf("claim %v %v", claimed, err)
	}
	if err := f.repo.CompleteFinal(f.ctx, run.OwnerUserID, run.ID, finalID); err != nil {
		t.Fatal(err)
	}
}

func TestCollaborationTaskBatchWaitsForAllAndRecoversPartialResult(t *testing.T) {
	f, c := newCollaboration(t)
	parent, _ := f.startRun(t, ownerA, roomID, "parent", 1, "lead")
	specs := []orchestrator.TaskSpec{{AssigneeBotID: "a", Instruction: "gather"}, {AssigneeBotID: "b", Instruction: "summarize"}, {AssigneeBotID: "c", Instruction: "reserve"}}
	if _, err := c.CreateTaskBatch(f.ctx, ownerB, parent.ID, "plan", specs); !errors.Is(err, orchestrator.ErrNotFound) {
		t.Fatalf("cross owner: %v", err)
	}
	if _, err := c.CreateTaskBatch(f.ctx, ownerA, parent.ID, "no", []orchestrator.TaskSpec{{AssigneeBotID: "foreign", Instruction: "gather"}}); !errors.Is(err, orchestrator.ErrNotFound) {
		t.Fatalf("foreign assignee: %v", err)
	}
	batch, err := c.CreateTaskBatch(f.ctx, ownerA, parent.ID, "plan", specs)
	if err != nil || batch.Pending != 3 || batch.Ready {
		t.Fatalf("%+v %v", batch, err)
	}
	replay, err := c.CreateTaskBatch(f.ctx, ownerA, parent.ID, "plan", specs)
	if err != nil || replay.ID != batch.ID || replay.Tasks[0].ID != batch.Tasks[0].ID {
		t.Fatalf("replay %+v %v", replay, err)
	}
	if _, err := c.CreateTaskBatch(f.ctx, ownerA, parent.ID, "plan", specs[:2]); !errors.Is(err, orchestrator.ErrConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	one, oneAttempt := f.startRun(t, ownerA, "child-a", batch.Tasks[0].ID, 1, "a")
	two, twoAttempt := f.startRun(t, ownerA, "child-b", batch.Tasks[1].ID, 1, "b")
	if err := c.BindTaskRun(f.ctx, ownerA, batch.Tasks[0].ID, two.ID); !errors.Is(err, orchestrator.ErrConflict) {
		t.Fatalf("wrong child: %v", err)
	}
	for range 2 {
		if err := c.BindTaskRun(f.ctx, ownerA, batch.Tasks[0].ID, one.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.BindTaskRun(f.ctx, ownerA, batch.Tasks[1].ID, two.ID); err != nil {
		t.Fatal(err)
	}
	ok := orchestrator.TaskOutcome{ChildRunID: one.ID, State: orchestrator.TaskCompleted, ResultMessageID: "completed-a"}
	if _, err := c.FinishTask(f.ctx, ownerA, batch.Tasks[0].ID, ok); !errors.Is(err, orchestrator.ErrConflict) {
		t.Fatalf("uncommitted result: %v", err)
	}
	finishRun(t, f, one, oneAttempt, "completed-a")
	if err := f.repo.Transition(f.ctx, ownerA, two.ID, twoAttempt.ID, protocol.RunRunning, protocol.RunFailed, "engine_error"); err != nil {
		t.Fatal(err)
	}
	fail := orchestrator.TaskOutcome{ChildRunID: two.ID, State: orchestrator.TaskFailed, ErrorCode: "engine_error"}
	if b, err := c.FinishTask(f.ctx, ownerA, batch.Tasks[1].ID, fail); err != nil || b.Ready || b.Failed != 1 {
		t.Fatalf("%+v %v", b, err)
	}
	if b, err := c.FinishTask(f.ctx, ownerA, batch.Tasks[0].ID, ok); err != nil || b.Ready || b.Succeeded != 1 {
		t.Fatalf("%+v %v", b, err)
	}
	if err := c.AcknowledgeSummary(f.ctx, ownerA, batch.ID); !errors.Is(err, orchestrator.ErrConflict) {
		t.Fatalf("early ack: %v", err)
	}
	cancel := orchestrator.TaskOutcome{State: orchestrator.TaskCancelled, ErrorCode: "cancelled"}
	if got, err := c.FinishTask(f.ctx, ownerA, batch.Tasks[2].ID, cancel); err != nil || !got.Ready || got.Pending != 0 || got.Succeeded != 1 || got.Failed != 1 || got.Cancelled != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	c = orchestrator.NewCollaboration(orchestrator.NewRepository(f.db), taskDirectory{})
	if pending, err := c.PendingSummaries(f.ctx, ownerA, 10); err != nil || !slices.Equal(pending, []string{batch.ID}) {
		t.Fatalf("recover %v %v", pending, err)
	}
	if got, err := c.FinishTask(f.ctx, ownerA, batch.Tasks[2].ID, cancel); err != nil || !got.Ready {
		t.Fatalf("completion replay %+v %v", got, err)
	}
	cancel.ErrorCode = "different"
	if _, err := c.FinishTask(f.ctx, ownerA, batch.Tasks[2].ID, cancel); !errors.Is(err, orchestrator.ErrConflict) {
		t.Fatalf("changed terminal state: %v", err)
	}
	for range 2 {
		if err := c.AcknowledgeSummary(f.ctx, ownerA, batch.ID); err != nil {
			t.Fatal(err)
		}
	}
	if pending, err := c.PendingSummaries(f.ctx, ownerA, 10); err != nil || len(pending) != 0 {
		t.Fatalf("ack pending %v %v", pending, err)
	}
}

func startQueuedRun(t *testing.T, f *fixture, run protocol.Run) orchestrator.Attempt {
	t.Helper()
	a, err := f.repo.BeginAttempt(f.ctx, run.OwnerUserID, run.ID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Transition(f.ctx, run.OwnerUserID, run.ID, a.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Transition(f.ctx, run.OwnerUserID, run.ID, a.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestHandoffLimitsBeforeRunsAndImmutableReplay(t *testing.T) {
	f, c := newCollaboration(t)
	begin, attempt := f.startRun(t, ownerA, roomID, "initialize", 1, "a")
	limits := orchestrator.HandoffLimits{PerRun: 2, MaxHops: 3, ChainRuns: 8, PairTurns: 2}
	cause := orchestrator.HandoffCause{OwnerUserID: ownerA, RoomID: roomID, SourceRunID: begin.ID, MessageID: "out-a", Seq: 2, BotIDs: []string{"b", "b", "c"}}
	if _, err := c.QueueHandoffs(f.ctx, cause, limits); !errors.Is(err, orchestrator.ErrConflict) {
		t.Fatalf("pre-final %v", err)
	}
	finishRun(t, f, begin, attempt, "out-a")
	forged := cause
	forged.OwnerUserID = ownerB
	if _, err := c.QueueHandoffs(f.ctx, forged, limits); !errors.Is(err, orchestrator.ErrNotFound) {
		t.Fatalf("cross owner %v", err)
	}
	got, err := c.QueueHandoffs(f.ctx, cause, limits)
	if err != nil || len(got.Runs) != 2 || got.Runs[0].BotID != "b" || got.Runs[1].BotID != "c" {
		t.Fatalf("queue %+v %v", got, err)
	}
	cause.BotIDs = []string{"c"} // A durable decision survives changed active membership at cursor replay.
	replay, err := c.QueueHandoffs(f.ctx, cause, limits)
	if err != nil || len(replay.Runs) != 2 || replay.Runs[0].ID != got.Runs[0].ID {
		t.Fatalf("replay %+v %v", replay, err)
	}
	b := got.Runs[0]
	finishRun(t, f, b, startQueuedRun(t, f, b), "out-b")
	back, err := c.QueueHandoffs(f.ctx, orchestrator.HandoffCause{OwnerUserID: ownerA, RoomID: roomID, SourceRunID: b.ID, MessageID: "out-b", Seq: 3, BotIDs: []string{"a"}}, limits)
	if err != nil || len(back.Runs) != 1 {
		t.Fatalf("back %+v %v", back, err)
	}
	a := back.Runs[0]
	finishRun(t, f, a, startQueuedRun(t, f, a), "out-a2")
	repeat := orchestrator.HandoffCause{OwnerUserID: ownerA, RoomID: roomID, SourceRunID: a.ID, MessageID: "out-a2", Seq: 4, BotIDs: []string{"b"}}
	stopped, err := c.QueueHandoffs(f.ctx, repeat, limits)
	if err != nil || stopped.HaltReason != "chain_pair_limit" || len(stopped.Runs) != 0 {
		t.Fatalf("pair limit %+v %v", stopped, err)
	}
	limits.PairTurns = 6
	if d, err := c.QueueHandoffs(f.ctx, repeat, limits); err != nil || d.HaltReason != "chain_pair_limit" {
		t.Fatalf("replayed refusal %+v %v", d, err)
	}
}

func TestHandoffPerRunAndChainBounds(t *testing.T) {
	for _, tt := range []struct {
		name   string
		limits orchestrator.HandoffLimits
		want   string
	}{
		{"fanout", orchestrator.HandoffLimits{PerRun: 1, MaxHops: 3, ChainRuns: 8, PairTurns: 2}, "run_handoff_limit"},
		{"hop", orchestrator.HandoffLimits{PerRun: 2, MaxHops: 0, ChainRuns: 8, PairTurns: 2}, "chain_hop_limit"},
		{"chain", orchestrator.HandoffLimits{PerRun: 2, MaxHops: 3, ChainRuns: 2, PairTurns: 2}, "chain_run_limit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newCollaboration(t)
			root, a := f.startRun(t, ownerA, roomID, "initialize", 1, "a")
			finishRun(t, f, root, a, "out")
			result, err := c.QueueHandoffs(f.ctx, orchestrator.HandoffCause{OwnerUserID: ownerA, RoomID: roomID, SourceRunID: root.ID, MessageID: "out", Seq: 2, BotIDs: []string{"b", "c"}}, tt.limits)
			if err != nil || result.HaltReason != tt.want || len(result.Runs) != 0 {
				t.Fatalf("%+v %v", result, err)
			}
			if queued, err := f.repo.Queued(f.ctx); err != nil || len(queued) != 0 {
				t.Fatalf("partially queued %+v %v", queued, err)
			}
		})
	}
}
