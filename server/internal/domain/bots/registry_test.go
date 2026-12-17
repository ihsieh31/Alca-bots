package bots_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type cataloguePublisher struct {
	events []bus.Event
	err    error
}

func (c *cataloguePublisher) Publish(_ context.Context, e bus.Event) error {
	c.events = append(c.events, e)
	return c.err
}

func manage(user string) protocol.Principal {
	return protocol.Principal{UserID: user, Role: "member", Capabilities: []string{"bot.manage"}}
}

func TestRegistryLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	main, err := f.service.EnsureMain(ctx, "usr_a")
	if err != nil {
		t.Fatal(err)
	}
	c := &cataloguePublisher{}
	r := bots.NewRegistry(f.service, c)
	a, b := manage("usr_a"), manage("usr_b")
	e, err := r.Create(ctx, a, bots.BotSpec{Name: "  Research  ", Avatar: "📚", Specialty: "研究", Tools: []string{"delegate", "delegate"}})
	if err != nil {
		t.Fatal(err)
	}
	if e.Bot.ID == "" || e.Bot.Kind != "worker" || e.Bot.Name != "Research" || e.Specialty != "研究" || len(e.Bot.Tools) != 1 {
		t.Fatalf("%+v", e)
	}
	if _, err := r.Create(ctx, a, bots.BotSpec{Name: "research"}); !errors.Is(err, bots.ErrBotNameUsed) {
		t.Fatalf("duplicate: %v", err)
	}
	other, err := r.Create(ctx, b, bots.BotSpec{Name: "research"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CheckDelegation(ctx, a.UserID, e.Bot.ID, other.Bot.ID); !errors.Is(err, bots.ErrNotFound) {
		t.Fatalf("cross owner: %v", err)
	}
	if err := r.CheckDelegation(ctx, a.UserID, e.Bot.ID, e.Bot.ID); !errors.Is(err, bots.ErrDelegate) {
		t.Fatalf("self: %v", err)
	}
	if err := r.CheckDelegation(ctx, a.UserID, e.Bot.ID, main.ID); err != nil {
		t.Fatal(err)
	}
	name, engine := "Engineer", "codex"
	noTools := []string{}
	if _, err := r.Update(ctx, b, e.Bot.ID, bots.BotPatch{Name: &name}); !errors.Is(err, bots.ErrNotFound) {
		t.Fatalf("cross owner update: %v", err)
	}
	e, err = r.Update(ctx, a, e.Bot.ID, bots.BotPatch{Name: &name, EnginePref: &engine, Tools: &noTools})
	if err != nil || e.Bot.Name != name || e.Bot.EnginePref != engine || e.Specialty != "研究" {
		t.Fatalf("%+v %v", e, err)
	}
	list, err := r.Directory(ctx, a.UserID)
	if err != nil || len(list) != 2 || list[0].Bot.ID != main.ID || list[1].Bot.ID != e.Bot.ID {
		t.Fatalf("%+v %v", list, err)
	}
	if err := r.CheckDelegation(ctx, a.UserID, e.Bot.ID, main.ID); !errors.Is(err, bots.ErrDelegate) {
		t.Fatalf("disabled: %v", err)
	}
	if err := r.Archive(ctx, a, main.ID); !errors.Is(err, bots.ErrMainArchive) {
		t.Fatalf("main archive: %v", err)
	}
	if err := r.Archive(ctx, a, e.Bot.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.Archive(ctx, a, e.Bot.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckDelegation(ctx, a.UserID, main.ID, e.Bot.ID); !errors.Is(err, bots.ErrNotFound) {
		t.Fatalf("archived target: %v", err)
	}
	if rows, err := r.Directory(ctx, a.UserID); err != nil || len(rows) != 1 || rows[0].Bot.ID != main.ID {
		t.Fatalf("%+v %v", rows, err)
	}
	if len(c.events) != 4 || c.events[0].Type != bus.BotCreated || c.events[2].Type != bus.BotUpdated || c.events[3].Type != bus.BotArchived {
		t.Fatalf("%+v", c.events)
	}
}

func TestRegistryRequiresCapabilityAndDoesNotRollbackCommittedEventFailure(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r := bots.NewRegistry(f.service, &cataloguePublisher{err: errors.New("unavailable")})
	if _, err := r.Create(ctx, protocol.Principal{UserID: "usr_a", Role: "owner"}, bots.BotSpec{Name: "Bot"}); !errors.Is(err, bots.ErrBotDenied) {
		t.Fatalf("unauthorized: %v", err)
	}
	if _, err := r.Create(ctx, manage("usr_a"), bots.BotSpec{Name: "bad@name"}); !errors.Is(err, bots.ErrInvalidBot) {
		t.Fatalf("invalid: %v", err)
	}
	if _, err := r.Create(ctx, manage("usr_a"), bots.BotSpec{Name: "Bot"}); err != nil {
		t.Fatalf("committed with unavailable bus: %v", err)
	}
	rows, err := r.Directory(ctx, "usr_a")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestRegistryConcurrentNameIsScopedAndUnique(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r := bots.NewRegistry(f.service, nil)
	const attempts = 8
	var wg sync.WaitGroup
	errs := make(chan error, attempts)
	for range attempts {
		wg.Go(func() {
			_, err := r.Create(ctx, manage("usr_a"), bots.BotSpec{Name: "共用名稱"})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, bots.ErrBotNameUsed) {
			t.Fatal(err)
		}
	}
	rows, err := r.Directory(ctx, "usr_a")
	if ok != 1 || err != nil || len(rows) != 1 {
		t.Fatalf("created %d rows %+v err %v", ok, rows, err)
	}
}
