package gateway_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type grantDirectory map[string]protocol.User

func (d grantDirectory) GetUser(_ context.Context, id string) (protocol.User, error) {
	if user, ok := d[id]; ok {
		return user, nil
	}
	return protocol.User{}, &protocol.Error{Code: "not_found"}
}

func (d grantDirectory) ActiveUsers(context.Context) ([]protocol.User, error) {
	var out []protocol.User
	for _, u := range d {
		if u.State == "active" {
			out = append(out, u)
		}
	}
	return out, nil
}

// Real file and SQLite operations with a Linux-safe test-only ACL hook.
type grantFixtureFS struct{ host.FS }

func (grantFixtureFS) MemberAccess(context.Context, string, uint32, bool) error { return nil }

func TestOptInGrantHTTP(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx, []store.MigrationSet{files.Migrations(), sharing.Migrations(), sharing.MigrationsGrants()}); err != nil {
		t.Fatal(err)
	}
	users := grantDirectory{
		"usr_owner":  {ID: "usr_owner", Name: "owner", State: "active"},
		"usr_reader": {ID: "usr_reader", Name: "reader", State: "active"},
		"usr_other":  {ID: "usr_other", Name: "other", State: "active"},
	}
	if err := os.MkdirAll(filepath.Join(root, "homes", "owner"), 0o700); err != nil {
		t.Fatal(err)
	}
	fileStore := files.NewLibrary(db, users, grantFixtureFS{host.NewFS()}, root, nil)
	if err := fileStore.EnsureHome(ctx, "usr_owner"); err != nil {
		t.Fatal(err)
	}
	owner := protocol.Principal{UserID: "usr_owner", DeviceID: "dev_owner"}
	reader := protocol.Principal{UserID: "usr_reader", DeviceID: "dev_reader"}
	logical := "library/team/note.txt"
	const contents = "selected content"
	if _, err := fileStore.Upload(ctx, owner, logical, strings.NewReader(contents), int64(len(contents))); err != nil {
		t.Fatal(err)
	}
	events := bus.New()
	defer events.Close(ctx)
	service := sharing.NewRequests(db, users, nil, events.For("sharing"))
	req, err := service.RequestFiles(ctx, reader, protocol.RequestSpec{ClientID: "req", OwnerUserID: owner.UserID, Description: "note", Reason: "research", Paths: []string{logical}})
	if err != nil {
		t.Fatal(err)
	}
	// Fixture: the owner already completed the independent M1 approval workflow.
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE sharing_access_requests SET state='approved' WHERE id=?`, req.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	auth := newFakeAuth()
	auth.set("owner", owner)
	auth.set("reader", reader)
	auth.set("other", protocol.Principal{UserID: "usr_other", DeviceID: "dev_other", Role: "admin"})
	call := func(handler http.Handler, method, target, token, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, target, w.Code, status, w.Body.String())
		}
		return w
	}
	inactive := gateway.New(auth, nil, gateway.Options{PublicOrigin: testOrigin})
	call(inactive.Handler(), "GET", "/api/v1/grants", "reader", "", http.StatusNotFound)
	active := gateway.New(auth, nil, gateway.Options{PublicOrigin: testOrigin})
	if err := gateway.RegisterFileGrants(active, service, fileStore); err != nil {
		t.Fatal(err)
	}
	handler := active.Handler()
	call(handler, "GET", "/api/v1/grants", "", "", http.StatusUnauthorized)
	issue := "/api/v1/access-requests/" + req.ID + "/grants"
	body := `{"mode":"until","paths":["` + logical + `"],"expires_at":"` + time.Now().UTC().Add(time.Hour).Format(time.RFC3339) + `"}`
	call(handler, "POST", issue, "reader", body, http.StatusNotFound)
	created := call(handler, "POST", issue, "owner", body, http.StatusOK)
	var grant sharing.FileGrant
	if err := json.Unmarshal(created.Body.Bytes(), &grant); err != nil || grant.ID == "" {
		t.Fatalf("grant: %v %s", err, created.Body.String())
	}
	outsider := call(handler, "GET", "/api/v1/grants", "other", "", http.StatusOK)
	if strings.Contains(outsider.Body.String(), grant.ID) {
		t.Fatal("grant is not participant-scoped")
	}
	list := call(handler, "GET", "/api/v1/grants", "reader", "", http.StatusOK)
	if !strings.Contains(list.Body.String(), grant.ID) || list.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list: %s", list.Body.String())
	}
	url := "/api/v1/grants/" + grant.ID
	fetch := url + "/file?path=" + logical
	call(handler, "GET", fetch, "other", "", http.StatusNotFound)
	w := call(handler, "GET", fetch, "reader", "", http.StatusOK)
	if w.Body.String() != contents || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatal("grant did not return selected attachment")
	}
	// The grant source refuses aliases to another file and reports no hidden target.
	source := filepath.Join(root, "homes", "owner", "library", "team", "note.txt")
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(source), "other.txt"), []byte("not selected"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other.txt", source); err != nil {
		t.Fatal(err)
	}
	call(handler, "GET", fetch, "reader", "", http.StatusNotFound)
	call(handler, "DELETE", url, "reader", "", http.StatusNotFound)
	// The database clock window is expired before any later read may be authorized.
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE sharing_file_grants SET created_unix=?, expires_unix=? WHERE id=?`,
			time.Now().Unix()-20, time.Now().Unix()-10, grant.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	call(handler, "GET", fetch, "reader", "", http.StatusNotFound)
	expired := call(handler, "GET", url+"/history", "reader", "", http.StatusOK)
	var timeline sharing.GrantHistory
	if err := json.Unmarshal(expired.Body.Bytes(), &timeline); err != nil || timeline.State != "expired" || timeline.ExpiresAt.IsZero() {
		t.Fatalf("expired history: %s (%v)", expired.Body.String(), err)
	}
	for _, item := range timeline.Items {
		if item.Action == "grant.expired" || item.Action == "grant.downloaded" {
			t.Fatal("history invented an event")
		}
	}
	call(handler, "DELETE", url, "owner", "", http.StatusNoContent)
	call(handler, "DELETE", url, "owner", "", http.StatusNoContent)
}
