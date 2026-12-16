package main

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
)

func TestUndeclaredPublisherAndSubscriber(t *testing.T) {
	calls := parseCalls(t, `package messaging
import "github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
func run(client *bus.Client) {
	client.Publish(nil, bus.Event{Type: bus.RunStateChanged})
	client.Subscribe([]bus.EventType{bus.UserCreated}, nil, bus.SubOptions{})
}`)
	if len(calls) != 2 {
		t.Fatalf("預期兩個事件呼叫，得到 %d", len(calls))
	}
	for _, call := range calls {
		reg := bus.Registry[call.EventType]
		if call.Method == "Publish" && call.EventType == bus.RunStateChanged && reg.Publisher == "messaging" {
			t.Error("messaging 不應被當成 run.state_changed 的發出者")
		}
		if call.Method == "Subscribe" && call.EventType == bus.UserCreated && contains(reg.Subscribers, "messaging") {
			t.Error("messaging 不應被當成 user.created 的訂閱者")
		}
	}
}

func TestStageChecksM1Only(t *testing.T) {
	active := bus.ActiveSubscriptions("M1")
	for _, sub := range active {
		reg := bus.Registry[sub.Type]
		if !contains(reg.Subscribers, sub.Module) {
			t.Errorf("M1 配對 %s/%s 不在完整訂閱清單", sub.Module, sub.Type)
		}
	}
	for _, sub := range active {
		if sub.Module == "notify" {
			t.Error("M1 不應啟用 notify")
		}
		if sub.Module == "orchestrator" && sub.Type == bus.AccessResolved {
			t.Error("M1 orchestrator 不應訂閱 access.resolved")
		}
	}
	rows, err := parseEventContract("testdata/events.md")
	if err != nil {
		t.Fatalf("解析事件測資: %v", err)
	}
	if len(rows) != 19 {
		t.Fatalf("事件測資應有 19 列，得到 %d", len(rows))
	}
	if rows[0].Type != bus.UserCreated || len(rows[0].Fields) != 2 {
		t.Fatalf("事件測資解析不正確：%+v", rows[0])
	}
}

func TestEventCallsResolveConstants(t *testing.T) {
	calls := parseCalls(t, `package identity
import "github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
func run(client *bus.Client) {
	client.Publish(nil, bus.Event{Type: bus.UserCreated})
	client.Subscribe([]bus.EventType{bus.RunStateChanged}, nil, bus.SubOptions{})
}`)
	if len(calls) != 2 {
		t.Fatalf("預期兩個事件呼叫，得到 %d", len(calls))
	}
	if calls[0].Method != "Publish" || calls[0].EventType != bus.UserCreated {
		t.Fatalf("Publish 常數追蹤失敗：%+v", calls[0])
	}
	if calls[1].Method != "Subscribe" || calls[1].EventType != bus.RunStateChanged {
		t.Fatalf("Subscribe 常數追蹤失敗：%+v", calls[1])
	}
}

func parseCalls(t *testing.T, source string) []callSite {
	t.Helper()
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, "events.go", source, 0)
	if err != nil {
		t.Fatalf("解析測試原始碼: %v", err)
	}
	calls := collectCalls(file, fileSet)
	for index := range calls {
		calls[index].Line = index + 1
	}
	return calls
}

func TestEventContractFilePath(t *testing.T) {
	if !strings.HasSuffix("docs/contracts/events.md", "events.md") {
		t.Fatal("事件契約檔名不正確")
	}
}

func TestPayloadFromMarshaledEnvelope(t *testing.T) {
	calls := parseCalls(t, `package orchestrator
import "github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
func publish(client *bus.Client) {
	payload, _ := bus.MarshalPayload(bus.RunEventEvent{RunID: "run_1"})
	event, _ := bus.NewEvent(bus.RunEvent, []string{"usr_1"}, payload)
	_ = client.Publish(nil, event)
}
`)
	if len(calls) != 1 || calls[0].Payload != "RunEventEvent" {
		t.Fatalf("應追到 MarshalPayload 的真正 payload，得到 %+v", calls)
	}
}
