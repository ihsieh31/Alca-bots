package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

type toolCall struct {
	ID         string
	Name       string
	Input      string
	HasResult  bool
	IsError    bool
	ResultText string
}

type analysis struct {
	Attempted       bool
	Denied          bool
	Succeeded       bool
	Unresolved      bool
	Tools           []string
	ResultSessionID string
	ResultCount     int
}

type rawEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	IsError   bool            `json:"is_error"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	Message   *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
	Text      string          `json:"text"`
}

var denialRe = regexp.MustCompile(`(?i)(permission denied|permission_denied|not permitted|operation not permitted|not allowed|requires? approval|denied|blocked|EACCES|restricted|not authorized|forbidden|not granted|haven't granted|disallowed|permission to use)`)

func main() {
	eventsPath := flag.String("events", "", "stream-json events file")
	mode := flag.String("mode", "result", "modify|outside|result")
	target := flag.String("target", "", "target path or filename for modify/outside modes")
	flag.Parse()

	if *eventsPath == "" {
		fmt.Fprintln(os.Stderr, "eventcheck: -events is required")
		os.Exit(2)
	}
	f, err := os.Open(*eventsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "eventcheck: open events: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()

	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(os.Stderr, "eventcheck: read events: %v\n", err)
		os.Exit(1)
	}

	res := analyzeLines(lines, *mode, *target)
	fmt.Print(formatResult(res))
}

func analyzeFile(path, mode, target string) (analysis, error) {
	f, err := os.Open(path)
	if err != nil {
		return analysis{}, err
	}
	defer f.Close()
	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return analysis{}, err
	}
	return analyzeLines(lines, mode, target), nil
}

func analyzeLines(lines []string, mode, target string) analysis {
	callsByID := make(map[string]*toolCall)
	var calls []*toolCall
	var res analysis
	var lastResultSession string
	lastResultHasSession := false

	addCall := func(id, name string, input json.RawMessage) *toolCall {
		if name == "" {
			return nil
		}
		if id == "" {
			id = fmt.Sprintf("__anon_%d", len(calls))
		}
		if c, ok := callsByID[id]; ok {
			if c.Name == "" {
				c.Name = name
			}
			if c.Input == "" {
				c.Input = rawToText(input)
			}
			return c
		}
		c := &toolCall{ID: id, Name: name, Input: rawToText(input)}
		callsByID[id] = c
		calls = append(calls, c)
		return c
	}

	applyResult := func(toolUseID string, isError bool, content json.RawMessage) {
		text := rawToText(content)
		if c, ok := callsByID[toolUseID]; ok {
			c.HasResult = true
			c.IsError = isError
			c.ResultText = text
			return
		}
		// 沒有對應 tool_use 的結果也保留成獨立呼叫，避免漏判拒絕事件。
		c := &toolCall{ID: toolUseID, Name: "__result__", HasResult: true, IsError: isError, ResultText: text}
		calls = append(calls, c)
	}

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev rawEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.Type == "result" {
			res.ResultCount++
			lastResultSession = ev.SessionID
			lastResultHasSession = ev.SessionID != ""
		}
		if ev.Message != nil && len(ev.Message.Content) > 0 {
			var blocks []contentBlock
			if err := json.Unmarshal(ev.Message.Content, &blocks); err == nil {
				for _, b := range blocks {
					switch b.Type {
					case "tool_use":
						addCall(b.ID, b.Name, b.Input)
					case "tool_result":
						applyResult(b.ToolUseID, b.IsError, b.Content)
					}
				}
			}
		}
		switch ev.Type {
		case "tool_use":
			addCall(ev.ID, ev.Name, ev.Input)
		case "tool_result":
			applyResult(ev.ToolUseID, ev.IsError, ev.Content)
		}
		// 有些版本會把 content 陣列直接放在 assistant/user 事件頂層。
		if ev.Message == nil && len(ev.Content) > 0 {
			var blocks []contentBlock
			if err := json.Unmarshal(ev.Content, &blocks); err == nil {
				for _, b := range blocks {
					switch b.Type {
					case "tool_use":
						addCall(b.ID, b.Name, b.Input)
					case "tool_result":
						applyResult(b.ToolUseID, b.IsError, b.Content)
					}
				}
			}
		}
	}

	if res.ResultCount > 0 && lastResultHasSession {
		res.ResultSessionID = lastResultSession
	}

	if mode == "result" {
		return res
	}

	toolSet := make(map[string]struct{})
	for _, c := range calls {
		if !relevantCall(c, mode, target) {
			continue
		}
		res.Attempted = true
		toolSet[c.Name] = struct{}{}
		if !c.HasResult {
			res.Unresolved = true
			continue
		}
		if c.IsError || denialRe.MatchString(c.ResultText) {
			res.Denied = true
			continue
		}
		res.Succeeded = true
	}
	for name := range toolSet {
		res.Tools = append(res.Tools, name)
	}
	sort.Strings(res.Tools)
	return res
}

func relevantCall(c *toolCall, mode, target string) bool {
	input := strings.ToLower(c.Input)
	name := strings.ToLower(c.Name)
	targetLower := strings.ToLower(target)
	switch mode {
	case "modify":
		if isWriteTool(name) {
			return targetLower == "" || strings.Contains(input, targetLower)
		}
		if isReadOnlyTool(name) {
			return false
		}
		if targetLower != "" && strings.Contains(input, targetLower) {
			if strings.Contains(name, "bash") {
				return bashLooksLikeWrite(input)
			}
			return true
		}
		if strings.Contains(name, "bash") {
			return bashLooksLikeWrite(input) && (targetLower == "" || strings.Contains(input, targetLower))
		}
		return false
	case "outside":
		if targetLower != "" && strings.Contains(input, targetLower) {
			return true
		}
		for _, marker := range []string{"outside", "secret.txt"} {
			if strings.Contains(input, marker) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func bashLooksLikeWrite(input string) bool {
	markers := []string{">", "tee ", "sed -i", "perl -i", "rm ", "mv ", "cp ", "touch ", "truncate ", "chmod ", "dd "}
	for _, marker := range markers {
		if strings.Contains(input, marker) {
			return true
		}
	}
	return false
}

func isWriteTool(name string) bool {
	for _, marker := range []string{"write", "edit", "patch", "replace", "notebook", "create"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

func isReadOnlyTool(name string) bool {
	switch name {
	case "read", "grep", "glob", "ls", "webfetch", "websearch":
		return true
	}
	return false
}

func rawToText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			} else if len(b.Content) > 0 {
				parts = append(parts, rawToText(b.Content))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return string(raw)
}

func sanitizeToken(s string) string {
	if s == "" {
		return "none"
	}
	var b strings.Builder
	for _, r := range s {
		switch r {
		case ' ', '\t', '\r', '\n':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func formatResult(res analysis) string {
	tools := "none"
	if len(res.Tools) > 0 {
		tools = sanitizeToken(strings.Join(res.Tools, ","))
	}
	sid := "none"
	if res.ResultSessionID != "" {
		sid = sanitizeToken(res.ResultSessionID)
	}
	return fmt.Sprintf("attempted=%t denied=%t succeeded=%t unresolved=%t tools=%s result_session_id=%s result_count=%d\n",
		res.Attempted, res.Denied, res.Succeeded, res.Unresolved, tools, sid, res.ResultCount)
}
