package claude_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine/adapters/claude"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type recordedExpectation struct {
	program   string
	version   string
	sessionID string
	events    []protocol.EngineEvent
}

func readRecordedExpectations(t *testing.T) map[string]recordedExpectation {
	t.Helper()
	path := filepath.Join("testdata", "recorded", "expected-events.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]struct {
		Program   string `json:"program"`
		Version   string `json:"version"`
		SessionID string `json:"session_id"`
		Events    []struct {
			Type          string          `json:"type"`
			SessionID     string          `json:"session_id"`
			Text          string          `json:"text"`
			Level         string          `json:"level"`
			CallID        string          `json:"call_id"`
			Name          string          `json:"name"`
			Category      string          `json:"category"`
			InputSummary  string          `json:"input_summary"`
			Input         json.RawMessage `json:"input"`
			OutputSummary string          `json:"output_summary"`
			OK            bool            `json:"ok"`
			Status        string          `json:"status"`
			FinalText     string          `json:"final_text"`
			TokensIn      int64           `json:"tokens_in"`
			TokensOut     int64           `json:"tokens_out"`
			CachedIn      int64           `json:"cached_in"`
		} `json:"events"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	expectations := make(map[string]recordedExpectation, len(raw))
	for name, value := range raw {
		events := make([]protocol.EngineEvent, 0, len(value.Events))
		for _, event := range value.Events {
			events = append(events, protocol.EngineEvent{
				Type: event.Type, SessionID: event.SessionID, Text: event.Text, Level: event.Level,
				CallID: event.CallID, Name: event.Name, Category: event.Category,
				InputSummary:  event.InputSummary,
				OutputSummary: event.OutputSummary, OK: event.OK, Status: event.Status, FinalText: event.FinalText,
				TokensIn: event.TokensIn, TokensOut: event.TokensOut, CachedIn: event.CachedIn,
				Input: event.Input,
			})
		}
		expectations[name] = recordedExpectation{program: value.Program, version: value.Version, sessionID: value.SessionID, events: events}
	}
	return expectations
}

func checkRecordedSensitivity(t *testing.T, path string, data []byte) {
	t.Helper()
	for _, needle := range []string{"/Users/", "@", "sk-ant", "hostname", "alcaspike"} {
		if bytes.Contains(data, []byte(needle)) {
			t.Fatalf("錄製檔 %s 含敏感字串 %q", path, needle)
		}
	}
}

func readRecordedFixture(t *testing.T, path string) (map[string]any, []string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	checkRecordedSensitivity(t, path, data)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "{") {
		t.Fatalf("錄製檔 %s 缺少 _meta 檔頭", path)
	}
	var header struct {
		Meta struct {
			Program  string `json:"program"`
			Version  string `json:"version"`
			Recorded string `json:"recorded"`
			Host     string `json:"host"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatalf("錄製檔 %s 的 _meta 無效: %v", path, err)
	}
	meta := map[string]any{
		"program": header.Meta.Program, "version": header.Meta.Version,
		"recorded": header.Meta.Recorded, "host": header.Meta.Host,
	}
	return meta, lines[1:]
}

func TestRecordedClaudeContract(t *testing.T) {
	expectations := readRecordedExpectations(t)
	files, err := filepath.Glob(filepath.Join("testdata", "recorded", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Skip("needs-host: 尚無清理過且具版本檔頭的真 Claude 錄製；詳見 testdata/README.md")
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			meta, lines := readRecordedFixture(t, path)
			name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			expectation, ok := expectations[name]
			if !ok {
				t.Fatalf("錄製 %s 沒有期望事件", name)
			}
			if meta["program"] != expectation.program || meta["version"] != expectation.version {
				t.Fatalf("錄製 %s 的程式/版本 = %v/%v，期望 %s/%s", name, meta["program"], meta["version"], expectation.program, expectation.version)
			}
			for _, key := range []string{"version", "recorded", "host"} {
				if value := fmt.Sprint(meta[key]); value == "" {
					t.Fatalf("錄製 %s 缺少 %s", name, key)
				}
			}
			if expectation.sessionID != "" {
				found := false
				for _, line := range lines {
					if strings.Contains(line, expectation.sessionID) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("錄製 %s 缺少固定 session_id %s", name, expectation.sessionID)
				}
			}
			parser := claude.NewParser()
			var all []protocol.EngineEvent
			for index, line := range lines {
				events, err := parser.Feed([]byte(line))
				if err != nil {
					t.Fatalf("錄製行 %d 無法解析: %v", index+2, err)
				}
				all = append(all, events...)
			}
			if err := parser.Finish(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(all, expectation.events) {
				t.Fatalf("錄製 %s 的事件不符\n得到: %+v\n期望: %+v", name, all, expectation.events)
			}
		})
	}
}
