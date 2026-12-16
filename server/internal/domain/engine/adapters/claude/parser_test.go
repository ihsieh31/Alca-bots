package claude_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine/adapters/claude"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func feedLines(t *testing.T, parser *claude.Parser, lines ...string) []protocol.EngineEvent {
	t.Helper()
	var all []protocol.EngineEvent
	for _, line := range lines {
		events, err := parser.Feed([]byte(line))
		if err != nil {
			t.Fatalf("Feed(%s): %v", line, err)
		}
		all = append(all, events...)
	}
	return all
}

func eventTypes(events []protocol.EngineEvent) []string {
	types := make([]string, 0, len(events))
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func TestParserResultOnce(t *testing.T) {
	parser := claude.NewParser()
	first := feedLines(t, parser,
		`{"type":"system","subtype":"init","session_id":"sess_1"}`,
		`{"type":"assistant","session_id":"sess_1","message":{"content":[{"type":"text","text":"你好"}]}}`,
		`{"type":"result","subtype":"success","session_id":"sess_1","result":"你好"}`,
	)
	if got := strings.Join(eventTypes(first), ","); got != "session,text.done,done" {
		t.Fatalf("事件順序 = %s", got)
	}
	if first[0].SessionID != "sess_1" || first[1].Text != "你好" || first[2].Status != "ok" {
		t.Fatalf("事件內容 = %+v", first)
	}
	second := feedLines(t, parser, `{"type":"result","subtype":"success","result":"再見"}`)
	if len(second) != 0 {
		t.Fatalf("第二個 result 不應產生事件: %+v", second)
	}
	if err := parser.Finish(); err != nil {
		t.Fatal(err)
	}
	if err := parser.Finish(); err != nil {
		t.Fatal(err)
	}
	third := feedLines(t, parser, `{"type":"result","subtype":"success","result":"第三次"}`)
	if len(third) != 0 {
		t.Fatalf("Finish 後不得再產生事件: %+v", third)
	}
}

func TestParserToolPairAndUsage(t *testing.T) {
	parser := claude.NewParser()
	events := feedLines(t, parser,
		`{"type":"system","subtype":"init","session_id":"sess_2"}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":5},"content":[{"type":"tool_use","id":"tool_1","name":"Read","input":{"file_path":"README.md"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool_1","is_error":false,"content":"PELICAN"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"sess_2","result":"PELICAN"}`,
	)
	if got := strings.Join(eventTypes(events), ","); got != "session,usage,tool.call,tool.result,done" {
		t.Fatalf("事件順序 = %s", got)
	}
	usage := events[1]
	if usage.TokensIn != 100 || usage.TokensOut != 20 || usage.CachedIn != 35 {
		t.Fatalf("用量 = %+v", usage)
	}
	call := events[2]
	if call.CallID != "tool_1" || call.Name != "Read" || call.Category != "file" || call.InputSummary != "README.md" {
		t.Fatalf("tool.call = %+v", call)
	}
	if !json.Valid(call.Input) {
		t.Fatalf("tool input 不是有效 JSON: %s", call.Input)
	}
	result := events[3]
	if result.CallID != "tool_1" || !result.OK {
		t.Fatalf("tool.result = %+v", result)
	}
	encoded, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"tokens_in", "final_text", "retryable"} {
		if _, ok := fields[unwanted]; ok {
			t.Fatalf("tool.call 不應序列化 %s", unwanted)
		}
	}
}

func TestParserAuthAndCrashErrors(t *testing.T) {
	tests := []struct {
		name string
		line string
		code string
	}{
		{"auth", `{"type":"result","subtype":"error","is_error":true,"error":{"code":"oauth_expired","message":"登入過期","retryable":false}}`, "auth_expired"},
		{"crash", `{"type":"error","code":"engine_exit_1"}`, "process_crashed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parser := claude.NewParser()
			events := feedLines(t, parser, tc.line)
			var found bool
			for _, event := range events {
				if event.Type == "error" {
					found = true
					if event.Code != tc.code || event.Message == "" {
						t.Fatalf("error = %+v", event)
					}
				}
			}
			if !found {
				t.Fatalf("缺少 error 事件: %+v", events)
			}
		})
	}
}

func TestParserTruncatedAndUnknown(t *testing.T) {
	parser := claude.NewParser()
	if events, err := parser.Feed([]byte(`{"type":"result","subtype":"success"`)); err == nil || len(events) != 0 {
		t.Fatalf("截斷 JSON 應回錯且不得產生 done: events=%+v err=%v", events, err)
	}
	if events, err := parser.Feed([]byte(strings.Repeat("x", (8<<20)+1))); err == nil || len(events) != 0 {
		t.Fatalf("超過 8MiB 應回錯: events=%+v err=%v", events, err)
	}
	events := feedLines(t, parser, `{"type":"future_event","hint":"新協定"}`)
	if len(events) != 1 || events[0].Type != "notice" {
		t.Fatalf("未知事件 = %+v", events)
	}
	if strings.Contains(string(mustJSON(t, events[0])), "新事件") || strings.Contains(string(mustJSON(t, events[0])), "future.event") {
		t.Fatalf("notice 不得包含原始 JSON: %s", mustJSON(t, events[0]))
	}
	events = feedLines(t, parser, `{"type":"result","subtype":"success","is_error":false,"result":"完成"}`)
	if len(events) != 1 || events[0].Type != "done" {
		t.Fatalf("截斷行後仍應正常完成: %+v", events)
	}
}

func TestParserToolInputBounded(t *testing.T) {
	parser := claude.NewParser()
	parts := []string{
		`{"type":"stream_event","subtype":"content_block_start","content":{"type":"tool_use","id":"t1","name":"Bash","input":{}}}`,
		`{"type":"stream_event","subtype":"content_block_delta","content":{"type":"input_json_delta","id":"t1","partial_json":"{\"command\":\"cat README.md\"}"}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false,"content":"README.md"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"ok"}`,
	}
	events := feedLines(t, parser, parts...)
	if got := strings.Join(eventTypes(events), ","); got != "tool.call,tool.result,done" {
		t.Fatalf("事件順序 = %s", got)
	}
	if events[0].Category != "shell" || events[0].CallID != "t1" {
		t.Fatalf("tool.call = %+v", events[0])
	}
}

func TestRecordedClaudeContract(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "recorded", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Skip("needs-host: 尚無清理過且具版本檔頭的真 Claude 錄製；詳見 testdata/README.md")
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			parser := claude.NewParser()
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				if _, err := parser.Feed([]byte(line)); err != nil {
					t.Fatalf("錄製行無法解析: %v", err)
				}
			}
			if err := parser.Finish(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
