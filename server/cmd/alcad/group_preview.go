package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// groupPreview supplies only the deliberate, opt-in M2 path. The M1
// composition does not register these routes, events or migrations.
type groupPreview struct {
	*messaging.Service
	groups        *messaging.Groups
	registry      *bots.Registry
	collaboration *orchestrator.Collaboration
	runs          *orchestrator.Repository
	lifecycle     *orchestrator.Lifecycle
}

func newGroupPreview(service *messaging.Service, catalogue *bots.Service, repo *orchestrator.Repository) *groupPreview {
	// The preview reads the authoritative catalogue; bot lifecycle streaming
	// remains part of the complete M2 contract.
	registry := bots.NewRegistry(catalogue, nil)
	return &groupPreview{
		Service: service, registry: registry, groups: messaging.NewGroups(service, registry),
		collaboration: orchestrator.NewCollaboration(repo, registry), runs: repo,
	}
}

func (g *groupPreview) Post(ctx context.Context, p protocol.Principal, roomID string, msg protocol.NewMessage) (protocol.Message, error) {
	room, err := g.GetRoom(ctx, p, roomID)
	if err != nil {
		return protocol.Message{}, err
	}
	if room.Kind == "group" {
		return g.groups.Post(ctx, p, roomID, msg)
	}
	return g.Service.Post(ctx, p, roomID, msg)
}

func (g *groupPreview) PostFinal(ctx context.Context, owner, roomID, run, bot, text string) (protocol.Message, error) {
	room, err := g.GetRoom(ctx, protocol.Principal{UserID: owner}, roomID)
	if err != nil {
		return protocol.Message{}, err
	}
	if room.Kind == "group" {
		source, err := g.runs.Get(ctx, owner, run)
		if err != nil {
			return protocol.Message{}, err
		}
		if source.RoomID != roomID || source.BotID != bot {
			return protocol.Message{}, orchestrator.ErrNotFound
		}
		return g.groups.PostFinalFromTrigger(ctx, owner, roomID, run, bot, text, source.TriggerMessageID)
	}
	return g.Service.PostFinal(ctx, owner, roomID, run, bot, text)
}

func (g *groupPreview) FinalByRun(ctx context.Context, owner, room, run string) (protocol.Message, error) {
	message, err := g.Service.FinalByRun(ctx, owner, room, run)
	if errors.Is(err, messaging.ErrNotFound) {
		return protocol.Message{}, orchestrator.ErrNotFound
	}
	return message, err
}

func (g *groupPreview) Responders(ctx context.Context, owner, room, message string) ([]string, error) {
	return g.groups.Responders(ctx, owner, room, message)
}

// New preview runs are bounded conservatively. The regular governor still
// enforces the owner and process concurrency limits for every admitted run.
var previewHandoffLimits = orchestrator.HandoffLimits{PerRun: 3, MaxHops: 8, ChainRuns: 20, PairTurns: 6}

func (g *groupPreview) groupTrigger(ctx context.Context, owner string, m protocol.Message) (handled, wait bool, err error) {
	p := protocol.Principal{UserID: owner}
	room, err := g.GetRoom(ctx, p, m.RoomID)
	if err != nil {
		return true, false, err
	}
	if room.Kind != "group" {
		return false, false, nil
	}
	targets, err := g.groups.Responders(ctx, owner, m.RoomID, m.ID)
	if err != nil {
		return true, false, err
	}
	if m.RunID == "" || len(targets) == 0 {
		return true, false, nil
	}
	source, err := g.runs.Get(ctx, owner, m.RunID)
	if err != nil {
		return true, false, err
	}
	if source.RoomID != m.RoomID || source.BotID != m.AuthorID {
		return true, false, orchestrator.ErrNotFound
	}
	switch source.State {
	case protocol.RunCompleted:
		// Final submission and final state commit are separate durable writes.
		if source.FinalMessageID != m.ID {
			return true, false, orchestrator.ErrConflict
		}
	case protocol.RunCancelled, protocol.RunFailed, protocol.RunInterrupted:
		return true, false, nil
	default:
		return true, true, nil
	}
	decision, err := g.collaboration.QueueHandoffs(ctx, orchestrator.HandoffCause{
		OwnerUserID: owner, RoomID: m.RoomID, SourceRunID: m.RunID, MessageID: m.ID, Seq: m.Seq, BotIDs: targets,
	}, previewHandoffLimits)
	if err == nil && decision.HaltReason != "" {
		slog.InfoContext(ctx, "alcad: 群組轉交達到限制", "run_id", m.RunID, "reason", decision.HaltReason)
	}
	return true, false, err
}

type groupPreviewRunner struct {
	preview   *groupPreview
	lifecycle *orchestrator.Lifecycle
	users     interface {
		Principal(context.Context, string) (protocol.Principal, error)
	}
}

func (r groupPreviewRunner) Execute(ctx context.Context, run protocol.Run) error {
	p, err := r.users.Principal(ctx, run.OwnerUserID)
	if err != nil {
		return err
	}
	room, err := r.preview.GetRoom(ctx, p, run.RoomID)
	if err != nil {
		return err
	}
	if room.Kind == "group" {
		allowed, err := r.preview.groups.CanRun(ctx, run.OwnerUserID, run.RoomID, run.BotID)
		if err != nil {
			return err
		}
		if !allowed {
			_, err = r.lifecycle.Cancel(ctx, p, run.ID)
			return err
		}
	}
	return r.lifecycle.Execute(ctx, run)
}

func (g *groupPreview) CreateTaskPreview(ctx context.Context, p protocol.Principal, room, parent, key string, tasks []orchestrator.TaskSpec) (orchestrator.TaskBatch, error) {
	if p.UserID == "" || !p.Can("task.delegate") {
		return orchestrator.TaskBatch{}, &protocol.Error{Code: "forbidden"}
	}
	group, err := g.GetRoom(ctx, p, room)
	if err != nil {
		return orchestrator.TaskBatch{}, err
	}
	run, err := g.runs.Get(ctx, p.UserID, parent)
	if err != nil {
		return orchestrator.TaskBatch{}, err
	}
	if group.Kind != "group" || run.RoomID != room {
		return orchestrator.TaskBatch{}, orchestrator.ErrNotFound
	}
	for _, task := range tasks {
		ok, err := g.groups.CanRun(ctx, p.UserID, room, task.AssigneeBotID)
		if err != nil {
			return orchestrator.TaskBatch{}, err
		}
		if !ok {
			return orchestrator.TaskBatch{}, orchestrator.ErrNotFound
		}
	}
	return g.collaboration.CreateOwnerTaskBatch(ctx, p.UserID, parent, key, tasks)
}

func (g *groupPreview) GetTaskPreview(ctx context.Context, p protocol.Principal, room, batch string) (orchestrator.TaskBatch, error) {
	if p.UserID == "" || !p.Can("room.read") {
		return orchestrator.TaskBatch{}, &protocol.Error{Code: "forbidden"}
	}
	if err := g.groups.RequireGroupCreator(ctx, p.UserID, room); err != nil {
		return orchestrator.TaskBatch{}, err
	}
	result, err := g.collaboration.TaskBatch(ctx, p.UserID, batch)
	if err != nil {
		return orchestrator.TaskBatch{}, err
	}
	run, err := g.runs.Get(ctx, p.UserID, result.ParentRunID)
	if err != nil {
		return orchestrator.TaskBatch{}, err
	}
	if run.RoomID != room {
		return orchestrator.TaskBatch{}, orchestrator.ErrNotFound
	}
	return result, nil
}

func (g *groupPreview) ListTaskPreviews(ctx context.Context, p protocol.Principal, room string) (orchestrator.TaskBatchHistory, error) {
	if p.UserID == "" || !p.Can("room.read") {
		return orchestrator.TaskBatchHistory{}, &protocol.Error{Code: "forbidden"}
	}
	if err := g.groups.RequireGroupCreator(ctx, p.UserID, room); err != nil {
		return orchestrator.TaskBatchHistory{}, err
	}
	return g.collaboration.RecentTaskBatches(ctx, p.UserID, room)
}

func (g *groupPreview) taskTick(ctx context.Context, owner string) error {
	tasks, err := g.collaboration.OpenTasks(ctx, owner)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		parent, err := g.runs.Get(ctx, owner, task.Parent)
		if err != nil {
			return err
		}
		p := protocol.Principal{UserID: owner}
		cancel := parent.State == protocol.RunCancelled || parent.State == protocol.RunFailed
		if task.Child == "" {
			allowed, err := g.groups.CanRun(ctx, owner, parent.RoomID, task.Assignee)
			if err != nil {
				return err
			}
			if cancel || !allowed {
				if _, err := g.collaboration.FinishTask(ctx, owner, task.ID, orchestrator.TaskOutcome{State: orchestrator.TaskCancelled}); err != nil {
					return err
				}
				continue
			}
			items, err := g.HistoryThrough(ctx, owner, parent.RoomID, parent.TriggerSeq, 1)
			if err != nil {
				return err
			}
			if len(items) != 1 || items[0].ID != parent.TriggerMessageID {
				return orchestrator.ErrConflict
			}
			m, err := g.groups.EnsureTaskInput(ctx, owner, parent.RoomID, task.ID, task.Assignee, items[0].WorkspaceVersion, task.Instruction)
			if err != nil {
				return err
			}
			if err := g.collaboration.QueueTask(ctx, owner, task.ID, m); err != nil && !errors.Is(err, orchestrator.ErrConflict) {
				return err
			}
			continue
		}
		child, err := g.runs.Get(ctx, owner, task.Child)
		if err != nil {
			return err
		}
		if cancel && child.State == protocol.RunInterrupted {
			child, err = g.collaboration.CancelInterruptedTaskChild(ctx, owner, task.ID, child.ID)
			if err != nil {
				return err
			}
		}
		if cancel && (child.State == protocol.RunQueued || child.State == protocol.RunRunning || child.State == protocol.RunStarting) {
			child, err = g.lifecycle.Cancel(ctx, p, child.ID)
			if err != nil {
				return err
			}
		}
		switch child.State {
		case protocol.RunCompleted, protocol.RunFailed, protocol.RunCancelled:
			if _, err := g.collaboration.FinishTask(ctx, owner, task.ID, orchestrator.TaskOutcome{ChildRunID: child.ID, State: orchestrator.TaskState(child.State), ResultMessageID: child.FinalMessageID, ErrorCode: child.ErrorCode}); err != nil {
				return err
			}
		}
	}
	return nil
}
