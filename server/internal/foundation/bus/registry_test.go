package bus_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("取得工作目錄: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "docs", "contracts", "events.md")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("找不到 docs/contracts/events.md")
		}
		dir = parent
	}
}

func contractRows(t *testing.T) []bus.Registration {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "contracts", "events.md"))
	if err != nil {
		t.Fatalf("讀取事件契約: %v", err)
	}
	var rows []bus.Registration
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		parts := strings.Split(line, " | ")
		if len(parts) < 4 {
			continue
		}
		name := strings.Trim(parts[0], "| ` ")
		publisher := strings.TrimSpace(parts[1])
		fieldsPart := strings.TrimSpace(parts[2])
		subsPart := strings.TrimSuffix(strings.TrimSpace(parts[3]), "|")
		fieldsPart = strings.ReplaceAll(fieldsPart, `\|`, "|")
		var fields []string
		for _, field := range strings.Split(fieldsPart, ",") {
			field = strings.TrimSuffix(strings.TrimSpace(field), "?")
			if bracket := strings.IndexByte(field, '['); bracket >= 0 {
				field = field[:bracket]
			}
			fields = append(fields, field)
		}
		var subscribers []string
		for _, item := range strings.Split(subsPart, "、") {
			subscribers = append(subscribers, strings.TrimSpace(item))
		}
		rows = append(rows, bus.Registration{
			Type:        bus.EventType(name),
			Publisher:   publisher,
			Subscribers: subscribers,
			Fields:      fields,
		})
	}
	return rows
}

func TestRegistryMatchesMarkdown(t *testing.T) {
	rows := contractRows(t)
	if len(rows) == 0 {
		t.Fatal("事件契約沒有可解析的事件列")
	}
	if len(bus.Registry) != len(rows) {
		t.Fatalf("Registry 有 %d 列，events.md 有 %d 列", len(bus.Registry), len(rows))
	}
	for _, row := range rows {
		got, ok := bus.Registry[row.Type]
		if !ok {
			t.Errorf("Registry 缺少事件 %s", row.Type)
			continue
		}
		if got.Type != row.Type {
			t.Errorf("事件 %s 的 Type 欄位為 %s", row.Type, got.Type)
		}
		if got.Publisher != row.Publisher {
			t.Errorf("事件 %s 發出者：Registry=%s，契約=%s", row.Type, got.Publisher, row.Publisher)
		}
		if !reflect.DeepEqual(got.Subscribers, row.Subscribers) {
			t.Errorf("事件 %s 訂閱者：Registry=%v，契約=%v", row.Type, got.Subscribers, row.Subscribers)
		}
		if !reflect.DeepEqual(got.Fields, row.Fields) {
			t.Errorf("事件 %s 欄位：Registry=%v，契約=%v", row.Type, got.Fields, row.Fields)
		}
		if got.Payload == nil {
			t.Errorf("事件 %s 缺少 payload 型別", row.Type)
			continue
		}
		payloadType := reflect.TypeOf(got.Payload)
		if payloadType.Kind() != reflect.Struct {
			t.Errorf("事件 %s 的 payload 不是 struct", row.Type)
			continue
		}
		var tags []string
		for index := 0; index < payloadType.NumField(); index++ {
			tags = append(tags, strings.Split(payloadType.Field(index).Tag.Get("json"), ",")[0])
		}
		if !reflect.DeepEqual(tags, row.Fields) {
			t.Errorf("事件 %s 的 payload JSON tags=%v，契約欄位=%v", row.Type, tags, row.Fields)
		}
	}
}

func TestM1ActiveSubscriptions(t *testing.T) {
	want := []bus.Subscription{
		{Module: "gateway", Type: "access.requested"},
		{Module: "gateway", Type: "access.resolved"},
		{Module: "gateway", Type: "audit.appended"},
		{Module: "gateway", Type: "bot.created"},
		{Module: "gateway", Type: "credential.added"},
		{Module: "gateway", Type: "credential.status_changed"},
		{Module: "gateway", Type: "device.paired"},
		{Module: "gateway", Type: "device.revoked"},
		{Module: "gateway", Type: "file.delivered"},
		{Module: "gateway", Type: "message.created"},
		{Module: "orchestrator", Type: "message.created"},
		{Module: "gateway", Type: "policy.changed"},
		{Module: "orchestrator", Type: "policy.changed"},
		{Module: "gateway", Type: "room.created"},
		{Module: "gateway", Type: "room.updated"},
		{Module: "gateway", Type: "run.event"},
		{Module: "gateway", Type: "run.state_changed"},
		{Module: "bots", Type: "user.created"},
		{Module: "files", Type: "user.created"},
		{Module: "orchestrator", Type: "user.disabled"},
	}
	got := bus.ActiveSubscriptions("M1")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("M1 啟用配對不相符：got=%v want=%v", got, want)
	}
	if len(bus.ActiveSubscriptions("M4")) != 0 {
		t.Error("尚未定義的階段不應有啟用配對")
	}
}

func TestNewEvent(t *testing.T) {
	payload, err := bus.MarshalPayload(bus.BotCreatedEvent{BotID: "bot_1", OwnerID: "user_1"})
	if err != nil {
		t.Fatalf("序列化 payload: %v", err)
	}
	event, err := bus.NewEvent(bus.BotCreated, []string{"user_1"}, payload)
	if err != nil {
		t.Fatalf("建立事件: %v", err)
	}
	if event.ID == "" || event.Type != bus.BotCreated {
		t.Errorf("事件欄位不正確：%+v", event)
	}
	if !reflect.DeepEqual(event.UserIDs, []string{"user_1"}) {
		t.Errorf("user_ids=%v", event.UserIDs)
	}
	if string(event.Payload) != string(payload) {
		t.Errorf("payload=%s，期望 %s", event.Payload, payload)
	}
	if _, err := bus.NewEvent(bus.EventType("not.registered"), nil, payload); err == nil {
		t.Error("未知事件應回錯")
	}
	bad, err := bus.MarshalPayload(map[string]string{"bot_id": "bot_1", "unexpected": "x"})
	if err != nil {
		t.Fatalf("序列化額外欄位: %v", err)
	}
	if _, err := bus.NewEvent(bus.BotCreated, nil, bad); err == nil {
		t.Error("未登記欄位應回錯")
	}
}

func TestRegistryPayloadNamesUnique(t *testing.T) {
	seen := map[string]bus.EventType{}
	for event, registration := range bus.Registry {
		name := reflect.TypeOf(registration.Payload).String()
		if previous, ok := seen[name]; ok {
			t.Errorf("payload 型別 %s 同時給 %s 與 %s", name, previous, event)
		}
		seen[name] = event
	}
	keys := make([]string, 0, len(bus.Registry))
	for event := range bus.Registry {
		keys = append(keys, fmt.Sprint(event))
	}
	sort.Strings(keys)
	if len(keys) != len(bus.Registry) {
		t.Error("Registry key 重複")
	}
}
