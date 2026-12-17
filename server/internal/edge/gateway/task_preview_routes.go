package gateway

import (
	"context"
	"net/http"

	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type TaskPreview interface {
	CreateTaskPreview(context.Context, protocol.Principal, string, string, string, []orchestrator.TaskSpec) (orchestrator.TaskBatch, error)
	ListTaskPreviews(context.Context, protocol.Principal, string) (orchestrator.TaskBatchHistory, error)
	GetTaskPreview(context.Context, protocol.Principal, string, string) (orchestrator.TaskBatch, error)
}

func RegisterTaskPreview(g *Gateway, tasks TaskPreview) error {
	if err := g.Register(http.MethodPost, "/api/v1/group-rooms/{id}/runs/{run}/task-batches", "task.delegate", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		var in struct {
			ClientID string `json:"client_id"`
			Tasks    []struct {
				Assignee    string `json:"assignee_bot_id"`
				Instruction string `json:"instruction"`
			} `json:"tasks"`
		}
		if err := decodeChatJSON(r, &in); err != nil {
			WriteError(w, err)
			return
		}
		specs := make([]orchestrator.TaskSpec, len(in.Tasks))
		for i, item := range in.Tasks {
			specs[i] = orchestrator.TaskSpec{AssigneeBotID: item.Assignee, Instruction: item.Instruction}
		}
		out, err := tasks.CreateTaskPreview(r.Context(), p, r.PathValue("id"), r.PathValue("run"), in.ClientID, specs)
		if err != nil {
			WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, out)
	}); err != nil {
		return err
	}
	if err := g.Register(http.MethodGet, "/api/v1/group-rooms/{id}/task-batches", "room.read", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		out, err := tasks.ListTaskPreviews(r.Context(), p, r.PathValue("id"))
		if err != nil {
			WriteError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		WriteJSON(w, http.StatusOK, out)
	}); err != nil {
		return err
	}
	return g.Register(http.MethodGet, "/api/v1/group-rooms/{id}/task-batches/{batch}", "room.read", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		out, err := tasks.GetTaskPreview(r.Context(), p, r.PathValue("id"), r.PathValue("batch"))
		if err != nil {
			WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, out)
	})
}
