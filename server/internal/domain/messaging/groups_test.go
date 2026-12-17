package messaging_test

import (
	"context"
	"slices"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type groupDirectory map[string][]bots.DirectoryEntry

func (d groupDirectory) Directory(_ context.Context, owner string) ([]bots.DirectoryEntry, error) {
	return d[owner], nil
}

func groupFixture(t *testing.T) (*fixture, *messaging.Groups, groupDirectory, protocol.Principal) {
	t.Helper()
	fx := newFixture(t)
	a := testPrincipal("usr_alice", "member")
	d := groupDirectory{a.UserID: {
		{Bot: protocol.Bot{ID: "main", OwnerID: a.UserID, Name: "主 bot", Kind: "main"}},
		{Bot: protocol.Bot{ID: "r", OwnerID: a.UserID, Name: "研究員", Kind: "worker"}},
		{Bot: protocol.Bot{ID: "e", OwnerID: a.UserID, Name: "工程師", Kind: "worker"}},
		{Bot: protocol.Bot{ID: "foreign", OwnerID: "usr_bob", Name: "Bob", Kind: "worker"}},
	}}
	return fx, messaging.NewGroups(fx.service, d), d, a
}

func TestPersistedGroupDispatchAndDependentHandoff(t *testing.T) {
	fx, g, d, a := groupFixture(t)
	ctx := fx.ctx
	room, err := g.Create(ctx, a, messaging.GroupSpec{ClientID: "group1", Title: "交接", WorkspaceVersion: "v1", BotIDs: []string{"e", "r"}})
	if err != nil || room.LeadBotID != "main" || room.Kind != "group" {
		t.Fatalf("%+v %v", room, err)
	}
	replay, err := g.Create(ctx, a, messaging.GroupSpec{ClientID: "group1", Title: "交接", WorkspaceVersion: "v1", BotIDs: []string{"r", "e", "r"}})
	if err != nil || replay.ID != room.ID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	id, err := g.Post(ctx, a, room.ID, protocol.NewMessage{ClientID: "both", Text: "@研究員、@工程師，做各自的部分"})
	if err != nil {
		t.Fatal(err)
	}
	assertResponders := func(msg string, want ...string) {
		t.Helper()
		got, err := g.Responders(ctx, a.UserID, room.ID, msg)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("respond to %s: got %v want %v err %v", msg, got, want, err)
		}
	}
	assertResponders(id.ID, "r", "e")
	if ids, err := fx.service.Responders(ctx, a.UserID, room.ID, id.ID); err != nil || len(ids) != 0 {
		t.Fatalf("M1 should not dispatch group: %v %v", ids, err)
	}
	next, err := g.Post(ctx, a, room.ID, protocol.NewMessage{ClientID: "first", Text: "@研究員 先收集資料，再交給工程師"})
	if err != nil {
		t.Fatal(err)
	}
	assertResponders(next.ID, "r")
	finish, err := g.PostFinal(ctx, a.UserID, room.ID, "run_r", "r", "研究完成。@工程師 接手。")
	if err != nil {
		t.Fatal(err)
	}
	assertResponders(finish.ID, "e")
	again, err := g.PostFinal(ctx, a.UserID, room.ID, "run_r", "r", "研究完成。@工程師 接手。")
	if err != nil || again.ID != finish.ID {
		t.Fatalf("final replay: %+v %v", again, err)
	}
	noMention, err := g.PostFinal(ctx, a.UserID, room.ID, "run_e", "e", "已完成")
	if err != nil {
		t.Fatal(err)
	}
	assertResponders(noMention.ID)
	// A fresh entry point resolves the saved IDs after a rename.
	d[a.UserID][2].Bot.Name = "新版工程師"
	g = messaging.NewGroups(fx.service, d)
	assertResponders(finish.ID, "e")
	if err := g.SetMembers(ctx, a, room.ID, "", []string{"r"}); err != nil {
		t.Fatal(err)
	}
	assertResponders(finish.ID)
	if _, err := g.PostFinal(ctx, a.UserID, room.ID, "run_stale", "e", "@研究員"); !hasCode(err, "not_found") {
		t.Fatalf("former author: %v", err)
	}
}

func TestGroupAuthorizationAndPosting(t *testing.T) {
	fx, g, _, a := groupFixture(t)
	ctx := fx.ctx
	writeSpec := messaging.GroupSpec{ClientID: "key", Title: "群組", WorkspaceVersion: "v1", BotIDs: []string{"r"}}
	readOnly := a
	readOnly.Capabilities = []string{"room.read"}
	if _, err := g.Create(ctx, readOnly, writeSpec); !hasCode(err, "forbidden") {
		t.Fatalf("create capability: %v", err)
	}
	f := writeSpec
	f.BotIDs = []string{"foreign"}
	if _, err := g.Create(ctx, a, f); !hasCode(err, "not_found") {
		t.Fatalf("foreign member: %v", err)
	}
	room, err := g.Create(ctx, a, writeSpec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Post(ctx, readOnly, room.ID, protocol.NewMessage{ClientID: "x", Text: "Hello"}); !hasCode(err, "forbidden") {
		t.Fatalf("post capability: %v", err)
	}
	if err := g.SetMembers(ctx, readOnly, room.ID, "", nil); !hasCode(err, "forbidden") {
		t.Fatalf("set capability: %v", err)
	}
	b := testPrincipal("usr_bob", "admin")
	if err := g.SetMembers(ctx, b, room.ID, "", nil); !hasCode(err, "not_found") {
		t.Fatalf("owner bypass: %v", err)
	}
	if _, err := g.Post(ctx, b, room.ID, protocol.NewMessage{ClientID: "x", Text: "Hello"}); !hasCode(err, "not_found") {
		t.Fatalf("post owner bypass: %v", err)
	}
	if _, err := g.Post(ctx, a, room.ID, protocol.NewMessage{ClientID: "run:guess:final", Text: "Hello"}); !hasCode(err, "invalid_request") {
		t.Fatalf("reserved final key: %v", err)
	}
	if _, err := fx.service.Post(ctx, a, room.ID, protocol.NewMessage{ClientID: "m1", Text: "Hello"}); !hasCode(err, "not_found") {
		t.Fatalf("M1 post group: %v", err)
	}
}
