package protocol_test

import (
	"encoding/hex"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestPrincipalCapabilities(t *testing.T) {
	cases := []struct {
		name       string
		principal  protocol.Principal
		capability string
		want       bool
	}{
		{"owner角色不自動取得能力", protocol.Principal{UserID: "usr_1", Role: "owner"}, "room.read", false},
		{"admin角色不自動取得能力", protocol.Principal{UserID: "usr_2", Role: "admin"}, "admin.manage", false},
		{"member明確能力可通過", protocol.Principal{UserID: "usr_3", Role: "member", Capabilities: []string{"room.read", "room.post"}}, "room.read", true},
		{"member未列管理能力被拒", protocol.Principal{UserID: "usr_3", Role: "member", Capabilities: []string{"room.read"}}, "admin.manage", false},
		{"owner角色不自動讀別人資料", protocol.Principal{UserID: "usr_1", Role: "owner", Capabilities: []string{"admin.manage"}}, "room.read", false},
		{"能力精確比對", protocol.Principal{Capabilities: []string{"room"}}, "room.read", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.principal.Can(tc.capability); got != tc.want {
				t.Fatalf("Can(%q) = %v，預期 %v", tc.capability, got, tc.want)
			}
		})
	}

	raw, err := json.Marshal(protocol.Principal{UserID: "usr_1", Role: "owner"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if string(got["capabilities"]) != "[]" {
		t.Fatalf("capabilities = %s，預期空陣列", got["capabilities"])
	}
	if _, ok := got["device_id"]; ok {
		t.Fatalf("空的 device_id 不應出現在 JSON: %s", raw)
	}
}

func TestIDPrefixAndEntropy(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 200; i++ {
		id, err := protocol.NewID("usr")
		if err != nil {
			t.Fatalf("NewID: %v", err)
		}
		if !strings.HasPrefix(id, "usr_") {
			t.Fatalf("ID %q 缺少 usr_ 前綴", id)
		}
		hexPart := strings.TrimPrefix(id, "usr_")
		if len(hexPart) != 32 {
			t.Fatalf("ID %q 的隨機部分長度 = %d，預期 32", id, len(hexPart))
		}
		if _, err := hex.DecodeString(hexPart); err != nil {
			t.Fatalf("ID %q 的隨機部分不是十六進位: %v", id, err)
		}
		if hexPart != strings.ToLower(hexPart) {
			t.Fatalf("ID %q 應使用小寫十六進位", id)
		}
		if seen[id] {
			t.Fatalf("產生重複 ID: %s", id)
		}
		seen[id] = true
	}

	dev, err := protocol.NewID("dev")
	if err != nil {
		t.Fatalf("NewID(dev): %v", err)
	}
	if !strings.HasPrefix(dev, "dev_") || len(dev) != len("dev_")+32 {
		t.Fatalf("dev ID = %q，長度或前綴不符", dev)
	}

	prefixed, err := protocol.NewID("usr_")
	if err != nil {
		t.Fatalf("NewID(usr_): %v", err)
	}
	if !strings.HasPrefix(prefixed, "usr_") || strings.HasPrefix(prefixed, "usr__") || len(prefixed) != len("usr_")+32 {
		t.Fatalf("usr_ ID = %q，不應重複底線且長度不符", prefixed)
	}

	bare, err := protocol.NewID("")
	if err != nil {
		t.Fatalf("NewID(empty): %v", err)
	}
	if len(bare) != 32 {
		t.Fatalf("空前綴 ID = %q，長度 = %d，預期 32", bare, len(bare))
	}
}

func TestEngineJSONContract(t *testing.T) {
	full := protocol.EngineEvent{
		Type:          "session",
		SessionID:     "sess_1",
		Text:          "文字",
		CallID:        "call_1",
		Name:          "Read",
		Category:      "file",
		InputSummary:  "輸入摘要",
		OutputSummary: "輸出摘要",
		OutputRef:     "ref_1",
		ApprovalID:    "apr_1",
		Level:         "warn",
		Status:        "ok",
		FinalText:     "完成",
		Code:          "auth_expired",
		Message:       "失敗",
		Input:         json.RawMessage(`{"path":"a.txt"}`),
		Paths:         []string{"a.txt"},
		OK:            true,
		Retryable:     true,
		TokensIn:      11,
		TokensOut:     22,
		CachedIn:      33,
	}

	cases := []struct {
		kind   string
		fields []string
		want   map[string]string
	}{
		{"session", []string{"session_id"}, map[string]string{"session_id": `"sess_1"`}},
		{"text.delta", []string{"text"}, map[string]string{"text": `"文字"`}},
		{"text.done", []string{"text"}, map[string]string{"text": `"文字"`}},
		{"reasoning.summary", []string{"text"}, map[string]string{"text": `"文字"`}},
		{"tool.call", []string{"call_id", "name", "category", "input_summary", "input"}, map[string]string{
			"call_id":       `"call_1"`,
			"name":          `"Read"`,
			"category":      `"file"`,
			"input_summary": `"輸入摘要"`,
			"input":         `{"path":"a.txt"}`,
		}},
		{"tool.result", []string{"call_id", "ok", "output_summary", "output_ref"}, map[string]string{
			"call_id":        `"call_1"`,
			"ok":             `true`,
			"output_summary": `"輸出摘要"`,
			"output_ref":     `"ref_1"`,
		}},
		{"file.changed", []string{"paths"}, map[string]string{"paths": `["a.txt"]`}},
		{"approval.needed", []string{"approval_id"}, map[string]string{"approval_id": `"apr_1"`}},
		{"usage", []string{"tokens_in", "tokens_out", "cached_in"}, map[string]string{
			"tokens_in":  `11`,
			"tokens_out": `22`,
			"cached_in":  `33`,
		}},
		{"notice", []string{"level", "text"}, map[string]string{"level": `"warn"`, "text": `"文字"`}},
		{"done", []string{"status", "final_text"}, map[string]string{"status": `"ok"`, "final_text": `"完成"`}},
		{"error", []string{"code", "message", "retryable"}, map[string]string{
			"code":      `"auth_expired"`,
			"message":   `"失敗"`,
			"retryable": `true`,
		}},
	}

	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			ev := full
			ev.Type = tc.kind
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			wantKeys := append([]string{"type"}, tc.fields...)
			sort.Strings(wantKeys)
			gotKeys := make([]string, 0, len(got))
			for key := range got {
				gotKeys = append(gotKeys, key)
			}
			sort.Strings(gotKeys)
			if !reflect.DeepEqual(gotKeys, wantKeys) {
				t.Fatalf("欄位 = %v，預期 %v；JSON=%s", gotKeys, wantKeys, raw)
			}
			if string(got["type"]) != `"`+tc.kind+`"` {
				t.Fatalf("type = %s，預期 %q", got["type"], tc.kind)
			}
			for key, want := range tc.want {
				if got := string(got[key]); got != want {
					t.Fatalf("%s = %s，預期 %s", key, got, want)
				}
			}
		})
	}

	t.Run("零值不吐其他欄位且空陣列是陣列", func(t *testing.T) {
		raw, err := json.Marshal(protocol.EngineEvent{Type: "file.changed"})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if !strings.HasPrefix(string(raw), `{"type":"file.changed"`) {
			t.Fatalf("JSON 應以 type 開頭: %s", raw)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if len(got) != 2 || string(got["paths"]) != "[]" {
			t.Fatalf("file.changed 零值 JSON = %s", raw)
		}
	})

	t.Run("tool.call 空 input 不讓序列化失敗", func(t *testing.T) {
		raw, err := json.Marshal(protocol.EngineEvent{Type: "tool.call", Input: json.RawMessage{}})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if string(got["input"]) != "null" {
			t.Fatalf("input = %s，預期 null；JSON=%s", got["input"], raw)
		}
	})

	t.Run("未知事件只留非零欄位", func(t *testing.T) {
		raw, err := json.Marshal(protocol.EngineEvent{Type: "future.event", Text: "新事件"})
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if len(got) != 2 || string(got["text"]) != `"新事件"` {
			t.Fatalf("未知事件 JSON = %s", raw)
		}
	})

	t.Run("AttemptEvent 巢狀事件只帶該事件欄位", func(t *testing.T) {
		ev := full
		ev.Type = "session"
		attempt := protocol.AttemptEvent{RunID: "run_1", AttemptID: "att_1", Seq: 7, Event: ev}
		raw, err := json.Marshal(attempt)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var got struct {
			RunID     string                     `json:"run_id"`
			AttemptID string                     `json:"attempt_id"`
			Seq       int64                      `json:"seq"`
			Event     map[string]json.RawMessage `json:"event"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if got.RunID != "run_1" || got.AttemptID != "att_1" || got.Seq != 7 {
			t.Fatalf("AttemptEvent 封套 = %s", raw)
		}
		if len(got.Event) != 2 || string(got.Event["type"]) != `"session"` || string(got.Event["session_id"]) != `"sess_1"` {
			t.Fatalf("AttemptEvent.Event = %s", raw)
		}
	})
}

func TestPrivateFieldsExcluded(t *testing.T) {
	pair := protocol.PairResult{
		Session: "sess_secret_value",
		Device: protocol.Device{
			ID:        "dev_1",
			UserID:    "usr_1",
			Name:      "iPhone",
			Kind:      "pwa",
			Current:   true,
			CreatedAt: time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC),
			ExpiresAt: time.Date(2027, 1, 16, 1, 2, 3, 0, time.UTC),
		},
		ExpiresAt: time.Date(2027, 1, 16, 1, 2, 3, 0, time.UTC),
	}
	raw, err := json.Marshal(pair)
	if err != nil {
		t.Fatalf("Marshal PairResult: %v", err)
	}
	if strings.Contains(string(raw), "sess_secret_value") || strings.Contains(string(raw), `"session"`) {
		t.Fatalf("PairResult.Session 不應序列化: %s", raw)
	}
	var pairJSON map[string]json.RawMessage
	if err := json.Unmarshal(raw, &pairJSON); err != nil {
		t.Fatalf("Unmarshal PairResult: %v", err)
	}
	if _, ok := pairJSON["session"]; ok {
		t.Fatalf("PairResult JSON 含 session 鍵: %s", raw)
	}
	if _, ok := pairJSON["device"]; !ok {
		t.Fatalf("PairResult JSON 缺少 device: %s", raw)
	}

	ws := protocol.Workspace{
		Version:        "v1",
		OwnerUserID:    "usr_1",
		Root:           "/Users/Shared/AlcaData/homes/alice",
		ManifestSHA256: "abc123",
	}
	raw, err = json.Marshal(ws)
	if err != nil {
		t.Fatalf("Marshal Workspace: %v", err)
	}
	if strings.Contains(string(raw), "/Users/Shared") || strings.Contains(string(raw), `"root"`) {
		t.Fatalf("Workspace.Root 不應序列化: %s", raw)
	}
	var wsJSON map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wsJSON); err != nil {
		t.Fatalf("Unmarshal Workspace: %v", err)
	}
	if _, ok := wsJSON["root"]; ok {
		t.Fatalf("Workspace JSON 含 root 鍵: %s", raw)
	}
	if string(wsJSON["version"]) != `"v1"` || string(wsJSON["manifest_sha256"]) != `"abc123"` {
		t.Fatalf("Workspace JSON = %s", raw)
	}
}

func TestHTTPDTOEnvelopes(t *testing.T) {
	raw, err := json.Marshal(protocol.Items[protocol.Room]{})
	if err != nil {
		t.Fatalf("Marshal Items: %v", err)
	}
	if string(raw) != `{"items":[]}` {
		t.Fatalf("空列表 = %s，預期 {\"items\":[]}", raw)
	}

	raw, err = json.Marshal(protocol.Items[protocol.Room]{Items: []protocol.Room{{ID: "room_1", Title: "測試"}}})
	if err != nil {
		t.Fatalf("Marshal Items: %v", err)
	}
	if !strings.Contains(string(raw), `"items":[{"id":"room_1"`) {
		t.Fatalf("列表 JSON = %s", raw)
	}

	me := protocol.MeResponse{
		User:             protocol.User{ID: "usr_1", Name: "alice"},
		Policy:           protocol.Policy{MaxConcurrentRuns: 2},
		MinClientVersion: protocol.MinClientVersion,
	}
	raw, err = json.Marshal(me)
	if err != nil {
		t.Fatalf("Marshal MeResponse: %v", err)
	}
	var meJSON map[string]json.RawMessage
	if err := json.Unmarshal(raw, &meJSON); err != nil {
		t.Fatalf("Unmarshal MeResponse: %v", err)
	}
	if string(meJSON["min_client_version"]) != `"m1"` {
		t.Fatalf("min_client_version = %s", meJSON["min_client_version"])
	}
	if _, ok := meJSON["user"]; !ok {
		t.Fatalf("MeResponse 缺少 user: %s", raw)
	}
	if _, ok := meJSON["policy"]; !ok {
		t.Fatalf("MeResponse 缺少 policy: %s", raw)
	}

	ack, err := json.Marshal(protocol.MessageAck{ID: "msg_1", Seq: 4})
	if err != nil {
		t.Fatalf("Marshal MessageAck: %v", err)
	}
	if string(ack) != `{"id":"msg_1","seq":4}` {
		t.Fatalf("MessageAck = %s", ack)
	}

	errResp, err := json.Marshal(protocol.ErrorResponse{Error: &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}})
	if err != nil {
		t.Fatalf("Marshal ErrorResponse: %v", err)
	}
	var errJSON struct {
		Error struct {
			Code       string            `json:"code"`
			MessageKey string            `json:"message_key"`
			Detail     map[string]string `json:"detail"`
		} `json:"error"`
	}
	if err := json.Unmarshal(errResp, &errJSON); err != nil {
		t.Fatalf("Unmarshal ErrorResponse: %v", err)
	}
	if errJSON.Error.Code != "not_found" || errJSON.Error.MessageKey != "errors.not_found" || errJSON.Error.Detail == nil {
		t.Fatalf("ErrorResponse = %s", errResp)
	}
}

func TestErrorStringAndEmptySlices(t *testing.T) {
	err := &protocol.Error{Code: "conflict", MessageKey: "errors.conflict", Detail: map[string]string{"field": "client_id"}}
	if got := err.Error(); !strings.Contains(got, "conflict") || !strings.Contains(got, "errors.conflict") {
		t.Fatalf("Error() = %q", got)
	}
	if strings.Contains(err.Error(), "client_id") {
		t.Fatalf("Error() 不應包含 detail: %q", err.Error())
	}
	var nilErr *protocol.Error
	if got := nilErr.Error(); got != "" {
		t.Fatalf("nil Error() = %q", got)
	}

	values := []struct {
		value     any
		sliceKeys []string
	}{
		{protocol.Policy{}, []string{"allowed_sources", "allowed_models"}},
		{protocol.Bot{}, []string{"tools", "skills"}},
		{protocol.Bundle{}, []string{"input", "skill_dirs"}},
		{protocol.RequestSpec{}, []string{"paths"}},
		{protocol.AccessRequest{}, []string{"paths"}},
		{protocol.Decision{}, []string{"selection"}},
		{protocol.Delivery{}, []string{"files"}},
	}
	for _, tc := range values {
		raw, marshalErr := json.Marshal(tc.value)
		if marshalErr != nil {
			t.Fatalf("Marshal %T: %v", tc.value, marshalErr)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal %T: %v", tc.value, err)
		}
		for _, key := range tc.sliceKeys {
			if string(got[key]) != "[]" {
				t.Fatalf("%T.%s = %s，預期空陣列", tc.value, key, got[key])
			}
		}
	}
}

func TestRunStateValues(t *testing.T) {
	want := []protocol.RunState{
		"queued", "starting", "running", "waiting_approval", "parked",
		"completed", "failed", "cancelled", "interrupted",
	}
	got := []protocol.RunState{
		protocol.RunQueued, protocol.RunStarting, protocol.RunRunning,
		protocol.RunWaitingApproval, protocol.RunParked, protocol.RunCompleted,
		protocol.RunFailed, protocol.RunCancelled, protocol.RunInterrupted,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RunState 常數 = %v，預期 %v", got, want)
	}
}
