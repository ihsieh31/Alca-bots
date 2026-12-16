package governance_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func newTestService(t *testing.T) (*governance.Service, *bus.Bus, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "db", "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, []store.MigrationSet{governance.Migrations()}); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	events := bus.New()
	t.Cleanup(func() { _ = events.Close(ctx) })
	return governance.New(db, events.For("governance")), events, db
}

func adminPrincipal() protocol.Principal {
	return protocol.Principal{UserID: "usr_admin", Role: "admin", Capabilities: []string{"n.manage"}}
}

func TestEffectivePatchOnlySpecifiedFields(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	sources := []string{"own_claude_sub", "org_shared"}
	limit := 7
	if err := svc.SetOrg(ctx, adminPrincipal(), protocol.PolicyPatch{
		AllowedSources: &sources, MaxConcurrentRuns: &limit,
	}); err != nil {
		t.Fatalf("SetOrg: %v", err)
	}
	models := []string{"claude-sonnet-4"}
	if err := svc.SetUser(ctx, adminPrincipal(), "usr_1", protocol.PolicyPatch{AllowedModels: &models}); err != nil {
		t.Fatalf("SetUser: %v", err)
	}

	got, err := svc.Effective(ctx, "usr_1")
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	if strings.Join(got.AllowedSources, ",") != "own_claude_sub,org_shared" {
		t.Fatalf("AllowedSources = %v", got.AllowedSources)
	}
	if strings.Join(got.AllowedModels, ",") != "claude-sonnet-4" {
		t.Fatalf("AllowedModels = %v", got.AllowedModels)
	}
	if got.MaxConcurrentRuns != 7 || got.RunLimits.MaxMinutes != 30 || got.RunLimits.MaxToolCalls != 200 {
		t.Fatalf("合併結果保留預設失敗: %+v", got)
	}

	if err := svc.SetUser(ctx, adminPrincipal(), "usr_2", protocol.PolicyPatch{MaxConcurrentRuns: &limit}); err != nil {
		t.Fatalf("SetUser usr_2: %v", err)
	}
	other, err := svc.Effective(ctx, "usr_2")
	if err != nil {
		t.Fatalf("Effective usr_2: %v", err)
	}
	if strings.Join(other.AllowedModels, ",") != "claude-*" {
		t.Fatalf("usr_2 不應 inherits usr_1 的個人覆寫: %v", other.AllowedModels)
	}

	zero := 0
	if err := svc.SetOrg(ctx, adminPrincipal(), protocol.PolicyPatch{MaxConcurrentRuns: &zero}); err == nil {
		t.Fatal("零上限應拒絕")
	}
	negative := -1
	if err := svc.SetUser(ctx, adminPrincipal(), "usr_1", protocol.PolicyPatch{MaxConcurrentRuns: &negative}); err == nil {
		t.Fatal("負上限應拒絕")
	}
	badLimits := protocol.RunLimits{MaxMinutes: 0, MaxToolCalls: 5}
	if err := svc.SetOrg(ctx, adminPrincipal(), protocol.PolicyPatch{RunLimits: &badLimits}); err == nil {
		t.Fatal("零分鐘上限應拒絕")
	}
}

func TestPolicyChangeImmediate(t *testing.T) {
	svc, events, _ := newTestService(t)
	ctx := context.Background()

	changed := make(chan bus.Event, 4)
	unsub, err := events.For("gateway").Subscribe([]bus.EventType{bus.PolicyChanged}, func(_ context.Context, ev bus.Event) {
		changed <- ev
	}, bus.SubOptions{Capacity: 4})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(unsub)

	before, err := svc.Effective(ctx, "usr_1")
	if err != nil {
		t.Fatalf("Effective before: %v", err)
	}
	if before.MaxConcurrentRuns != 2 {
		t.Fatalf("預設併發 = %d，期望 2", before.MaxConcurrentRuns)
	}

	limit := 9
	if err := svc.SetOrg(ctx, adminPrincipal(), protocol.PolicyPatch{MaxConcurrentRuns: &limit}); err != nil {
		t.Fatalf("SetOrg: %v", err)
	}
	after, err := svc.Effective(ctx, "usr_1")
	if err != nil {
		t.Fatalf("Effective after: %v", err)
	}
	if after.MaxConcurrentRuns != 9 {
		t.Fatalf("更新後未立即生效: %d", after.MaxConcurrentRuns)
	}

	select {
	case ev := <-changed:
		var payload bus.PolicyChangedEvent
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			t.Fatalf("解析事件 payload: %v", err)
		}
		if payload.Scope != "org" || payload.UserID != "" {
			t.Fatalf("payload = %+v", payload)
		}
		if len(ev.UserIDs) != 0 {
			t.Fatalf("org 事件不應綁定單一使用者: %v", ev.UserIDs)
		}
	case <-time.After(time.Second):
		t.Fatal("沒有收到 policy.changed")
	}
}

func TestPolicyAdminCapability(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	cases := []protocol.Principal{
		{UserID: "usr_1", Role: "member", Capabilities: []string{"room.send"}},
		{UserID: "usr_admin", Role: "admin", Capabilities: []string{"n.read"}},
	}
	for _, by := range cases {
		if err := svc.SetOrg(ctx, by, protocol.PolicyPatch{}); err == nil {
			t.Fatalf("%+v 不應能改 org 政策", by)
		}
	}

	by := protocol.Principal{UserID: "usr_admin", Role: "admin", Capabilities: []string{"n.manage"}}
	if err := svc.SetOrg(ctx, by, protocol.PolicyPatch{}); err != nil {
		t.Fatalf("管理員 SetOrg: %v", err)
	}
	if err := svc.SetUser(ctx, by, "usr_1", protocol.PolicyPatch{}); err != nil {
		t.Fatalf("管理員 SetUser: %v", err)
	}
}
