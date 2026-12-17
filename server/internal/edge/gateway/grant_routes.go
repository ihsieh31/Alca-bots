package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"

	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type FileGrants interface {
	IssueGrant(context.Context, protocol.Principal, string, sharing.GrantSpec) (sharing.FileGrant, error)
	ListGrants(context.Context, protocol.Principal) ([]sharing.FileGrant, error)
	GrantHistory(context.Context, protocol.Principal, string) (sharing.GrantHistory, error)
	RevokeGrant(context.Context, protocol.Principal, string) error
	OpenGrantedFile(context.Context, protocol.Principal, string, string, sharing.GrantFiles) (io.ReadCloser, error)
}

// RegisterFileGrants composes the optional M4 capability. Default M1 assembly
// does not call this function.
func RegisterFileGrants(g *Gateway, grants FileGrants, files sharing.GrantFiles) error {
	if g == nil || grants == nil || files == nil {
		return errors.New("gateway: grant routes require services")
	}
	routes := []struct {
		method, path string
		handle       func(http.ResponseWriter, *http.Request, protocol.Principal)
	}{
		{http.MethodPost, "/api/v1/access-requests/{id}/grants", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			var spec sharing.GrantSpec
			if err := decodeSharingJSON(r, &spec); err != nil {
				WriteError(w, err)
				return
			}
			item, err := grants.IssueGrant(r.Context(), p, r.PathValue("id"), spec)
			if err != nil {
				WriteError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			WriteJSON(w, http.StatusOK, item)
		}},
		{http.MethodGet, "/api/v1/grants", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			items, err := grants.ListGrants(r.Context(), p)
			if err != nil {
				WriteError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeItems(w, items)
		}},
		{http.MethodGet, "/api/v1/grants/{id}/history", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			history, err := grants.GrantHistory(r.Context(), p, r.PathValue("id"))
			if err != nil {
				WriteError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			WriteJSON(w, http.StatusOK, history)
		}},
		{http.MethodDelete, "/api/v1/grants/{id}", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			if err := grants.RevokeGrant(r.Context(), p, r.PathValue("id")); err != nil {
				WriteError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}},
		{http.MethodGet, "/api/v1/grants/{id}/file", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
			logical := r.URL.Query().Get("path")
			if !validDeliveryName(path.Base(logical)) {
				WriteError(w, invalidSharingRequest("path 必須是有效的完整檔案路徑"))
				return
			}
			rd, err := grants.OpenGrantedFile(r.Context(), p, r.PathValue("id"), logical, files)
			if err != nil {
				WriteError(w, err)
				return
			}
			defer rd.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", attachmentHeader(path.Base(logical)))
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, rd)
		}},
	}
	for _, route := range routes {
		if err := g.Register(route.method, route.path, "", route.handle); err != nil {
			return err
		}
	}
	return nil
}
