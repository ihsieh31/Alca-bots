package gateway

import (
	"context"
	"errors"
	"net/http"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type PreviewGroups interface {
	Create(context.Context, protocol.Principal, messaging.GroupSpec) (protocol.Room, error)
}
type PreviewBots interface {
	Create(context.Context, protocol.Principal, bots.BotSpec) (bots.DirectoryEntry, error)
	Directory(context.Context, string) ([]bots.DirectoryEntry, error)
}

type groupPreviewRequest struct {
	ClientID         string   `json:"client_id"`
	Title            string   `json:"title"`
	WorkspaceVersion string   `json:"workspace_version,omitempty"`
	LeadBotID        string   `json:"lead_bot_id,omitempty"`
	BotIDs           []string `json:"bot_ids"`
}

type botPreviewRequest struct {
	Name      string `json:"name"`
	Specialty string `json:"specialty,omitempty"`
}

// RegisterGroupPreview uses the same application auth, capabilities and CSRF
// checks as M1. It is never called by the default M1 configuration.
func RegisterGroupPreview(g *Gateway, groups PreviewGroups, registry PreviewBots) error {
	if g == nil || groups == nil || registry == nil {
		return errors.New("gateway: 缺少群組預覽用例")
	}
	if err := g.Register(http.MethodPost, "/api/v1/group-rooms", "room.post", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		var request groupPreviewRequest
		if err := decodeChatJSON(r, &request); err != nil {
			WriteError(w, err)
			return
		}
		result, err := groups.Create(r.Context(), p, messaging.GroupSpec{
			ClientID: request.ClientID, Title: request.Title, WorkspaceVersion: request.WorkspaceVersion,
			LeadBotID: request.LeadBotID, BotIDs: request.BotIDs,
		})
		if err != nil {
			WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, result)
	}); err != nil {
		return err
	}
	if err := g.Register(http.MethodGet, "/api/v1/preview/bots", "bot.manage", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		rows, err := registry.Directory(r.Context(), p.UserID)
		if err != nil {
			WriteError(w, err)
			return
		}
		list := make([]protocol.Bot, 0, len(rows))
		for _, row := range rows {
			list = append(list, row.Bot)
		}
		writeItems(w, list)
	}); err != nil {
		return err
	}
	return g.Register(http.MethodPost, "/api/v1/preview/bots", "bot.manage", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		var request botPreviewRequest
		if err := decodeChatJSON(r, &request); err != nil {
			WriteError(w, err)
			return
		}
		result, err := registry.Create(r.Context(), p, bots.BotSpec{Name: request.Name, Specialty: request.Specialty})
		if err != nil {
			WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, result.Bot)
	})
}
