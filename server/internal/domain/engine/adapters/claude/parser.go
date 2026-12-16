// Package claude 把 Claude Code 的 stream-json 輸出轉為正規化引擎事件。
package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	maxLineBytes = 8 << 20
	maxToolFeed  = 8 << 20
)

var errLineTooLarge = errors.New("stream-json 單行超過 8MiB")

// Parser 逐行解析同一個 Claude 回合的 stream-json 輸出。
// 單一 Parser 只處理一個回合；Parser 本身不保存或輸出完整原始 JSON。
type Parser struct {
	calls       map[string]*toolCall
	toolBytes   int
	done        bool
	sessionID   string
	seenSession bool
}

type toolCall struct {
	id       string
	name     string
	category string
	input    json.RawMessage
	summary  string
	feed     int
	reported bool
	emitted  bool
	result   bool
}

type streamLine struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	IsError   bool            `json:"is_error"`
	Result    json.RawMessage `json:"result"`
	Usage     *streamUsage    `json:"usage"`
	Retryable bool            `json:"retryable"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	ErrorCode string          `json:"code"`
	Text      string          `json:"text"`
	ErrorText string          `json:"error_message"`
	Content   json.RawMessage `json:"content"`
	Message   *streamMessage  `json:"message"`
	Error     json.RawMessage `json:"error"`
}

type streamMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Usage   *streamUsage    `json:"usage"`
	Model   string          `json:"model"`
	ID      string          `json:"id"`
}

type streamUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Index     int             `json:"index"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	ErrorCode string          `json:"code"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
	Text      string          `json:"text"`
	Partial   string          `json:"partial_json"`
	Thinking  string          `json:"thinking"`
}

// NewParser 建立一個回合的解析器。
func NewParser() *Parser {
	return &Parser{calls: make(map[string]*toolCall)}
}

// Feed 解析一行完整 stream-json；回傳這一行產生的正規化事件。
// 不完整的 JSON 只回錯誤，不會被當成回合結束。
func (p *Parser) Feed(line []byte) ([]protocol.EngineEvent, error) {
	if p == nil {
		return nil, errors.New("解析器未初始化")
	}
	if len(line) > maxLineBytes {
		return nil, errLineTooLarge
	}
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" {
		return nil, nil
	}
	var row streamLine
	if err := json.Unmarshal([]byte(trimmed), &row); err != nil {
		return nil, fmt.Errorf("解析 stream-json 失敗: %w", err)
	}

	out := make([]protocol.EngineEvent, 0, 4)
	appendEvent := func(event protocol.EngineEvent) {
		if event.Type != "" {
			out = append(out, event)
		}
	}

	if row.SessionID != "" {
		p.sessionID = row.SessionID
	}
	p.consumeUsage(row.Usage, appendEvent)

	switch row.Type {
	case "system":
		if p.sessionID != "" && !p.seenSession {
			p.seenSession = true
			appendEvent(protocol.EngineEvent{Type: "session", SessionID: p.sessionID})
		}
		if row.Subtype == "error" {
			appendEvent(errorFromRaw(nil, row.Subtype, row.Text, row.ErrorCode, row.ErrorText, row.Retryable))
			return out, nil
		}
	case "assistant":
		p.parseMessage(&row, appendEvent)
	case "user":
		p.parseMessage(&row, appendEvent)
	case "stream_event":
		p.parseStreamEvent(&row, appendEvent)
	case "result":
		if p.done {
			return out, nil
		}
		if p.sessionID == "" {
			p.sessionID = row.SessionID
		}
		p.done = true
		status := "ok"
		if row.IsError {
			status = "failed"
		}
		p.closePendingCalls(appendEvent)
		appendEvent(protocol.EngineEvent{
			Type: "done", Status: status, FinalText: rawText(row.Result),
		})
		if row.IsError {
			appendEvent(errorFromRaw(row.Error, row.Subtype, rawText(row.Result), row.ErrorCode, row.ErrorText, row.Retryable))
		}
		return out, nil
	case "tool_use":
		p.emitCall(row.ID, row.Name, row.Input, appendEvent)
	case "tool_result":
		p.emitToolResult(row.ToolUseID, !row.IsError, row.Content, "", appendEvent)
	case "error":
		appendEvent(errorFromRaw(row.Error, row.Subtype, "", row.ErrorCode, row.ErrorText, row.Retryable))
	default:
		appendEvent(protocol.EngineEvent{Type: "notice", Level: "info", Text: "略過未知的 stream-json 事件類型"})
	}

	if len(out) == 0 && p.sessionID != "" && !p.seenSession {
		p.seenSession = true
		appendEvent(protocol.EngineEvent{Type: "session", SessionID: p.sessionID})
	}
	return out, nil
}

// Finish 結束一個回合；尚未收到 result 時補一個中斷事件，且不再重複 done。
func (p *Parser) Finish() error {
	if p == nil {
		return errors.New("解析器未初始化")
	}
	if !p.done {
		p.done = true
	}
	return nil
}

func (p *Parser) consumeUsage(usage *streamUsage, appendEvent func(protocol.EngineEvent)) {
	if usage == nil {
		return
	}
	cached := usage.CacheReadInputTokens + usage.CacheCreationInputTokens
	if usage.InputTokens == 0 && usage.OutputTokens == 0 && cached == 0 {
		return
	}
	appendEvent(protocol.EngineEvent{
		Type: "usage", TokensIn: usage.InputTokens, TokensOut: usage.OutputTokens, CachedIn: cached,
	})
}

func (p *Parser) parseMessage(row *streamLine, appendEvent func(protocol.EngineEvent)) {
	if row.Message != nil {
		p.consumeUsage(row.Message.Usage, appendEvent)
		if p.parseBlocks(row.Message.Content, appendEvent) {
			return
		}
	}
	p.parseBlocks(row.Content, appendEvent)
}

func (p *Parser) parseStreamEvent(row *streamLine, appendEvent func(protocol.EngineEvent)) {
	content := row.Content
	if len(content) == 0 && row.Message != nil {
		content = row.Message.Content
	}
	if text := rawText(content); text != "" {
		content = json.RawMessage(text)
	}
	switch row.Subtype {
	case "content_block_start":
		var block contentBlock
		if raw, ok := streamObject(content, "content_block"); ok {
			block = contentBlock{}
			if err := json.Unmarshal(raw, &block); err == nil {
				p.emitCall(block.ID, block.Name, block.Input, appendEvent)
			}
		} else if err := json.Unmarshal(content, &block); err == nil {
			p.emitCall(block.ID, block.Name, block.Input, appendEvent)
		}
	case "content_block_delta":
		var block contentBlock
		if raw, ok := streamObject(content, "delta"); ok {
			block = contentBlock{}
			if err := json.Unmarshal(raw, &block); err != nil {
				return
			}
		} else if err := json.Unmarshal(content, &block); err != nil {
			return
		}
		switch block.Type {
		case "text_delta":
			if block.Text != "" {
				appendEvent(protocol.EngineEvent{Type: "text.delta", Text: block.Text})
			}
		case "thinking_delta":
			if block.Thinking != "" {
				appendEvent(protocol.EngineEvent{Type: "reasoning.summary", Text: block.Thinking})
			}
		case "input_json_delta":
			p.appendToolInput(block.ID, block.Partial)
		}
	case "message_delta":
		p.consumeUsage(row.Usage, appendEvent)
	}
}

func (p *Parser) parseBlocks(raw json.RawMessage, appendEvent func(protocol.EngineEvent)) bool {
	if len(raw) == 0 {
		return false
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		for _, block := range blocks {
			switch block.Type {
			case "text":
				if block.Text != "" {
					appendEvent(protocol.EngineEvent{Type: "text.done", Text: block.Text})
				}
			case "thinking":
				if block.Thinking != "" {
					appendEvent(protocol.EngineEvent{Type: "reasoning.summary", Text: block.Thinking})
				}
			case "tool_use":
				p.emitCall(block.ID, block.Name, block.Input, appendEvent)
			case "tool_result":
				p.emitToolResult(block.ToolUseID, !block.IsError, block.Content, "", appendEvent)
			}
		}
		return len(blocks) > 0
	}
	var single contentBlock
	if err := json.Unmarshal(raw, &single); err == nil && single.Type == "text" && single.Text != "" {
		appendEvent(protocol.EngineEvent{Type: "text.done", Text: single.Text})
		return true
	}
	return false
}

func (p *Parser) addCall(id, name string, input json.RawMessage) {
	if name == "" {
		return
	}
	if id == "" {
		id = fmt.Sprintf("claude_tool_%d", len(p.calls)+1)
	}
	call, ok := p.calls[id]
	if !ok {
		call = &toolCall{id: id, name: name, input: append(json.RawMessage(nil), input...), category: toolCategory(name)}
		call.summary = toolInputSummary(input)
		call.feed = len(call.input)
		p.toolBytes += call.feed
		p.calls[id] = call
		return
	}
	if len(input) > len(call.input) {
		call.input = append(json.RawMessage(nil), input...)
		call.summary = toolInputSummary(input)
	}
}

func (p *Parser) emitCall(id, name string, input json.RawMessage, appendEvent func(protocol.EngineEvent)) {
	if name == "" {
		return
	}
	p.addCall(id, name, input)
	if id == "" {
		id = fmt.Sprintf("claude_tool_%d", len(p.calls))
		if call := p.calls[id]; call == nil {
			p.addCall(id, name, input)
		}
	}
	call := p.calls[id]
	if call == nil || call.emitted {
		return
	}
	call.emitted = true
	appendEvent(protocol.EngineEvent{
		Type: "tool.call", CallID: call.id, Name: call.name, Category: call.category,
		InputSummary: call.summary, Input: append(json.RawMessage(nil), call.input...),
	})
}

func streamObject(raw json.RawMessage, key string) (json.RawMessage, bool) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, false
	}
	raw, ok := object[key]
	return raw, ok
}

func (p *Parser) appendToolInput(id, fragment string) {
	if fragment == "" {
		return
	}
	if id == "" && len(p.calls) == 1 {
		for _, call := range p.calls {
			id = call.id
		}
	}
	call := p.calls[id]
	if call == nil {
		return
	}
	next := append(json.RawMessage(nil), fragment...)
	if !json.Valid(next) {
		return
	}
	if len(next) > maxToolFeed || len(next)-call.feed > maxToolFeed-p.toolBytes {
		return
	}
	p.toolBytes += len(next) - call.feed
	call.feed = len(next)
	call.input = next
	call.summary = toolInputSummary(next)
}

func (p *Parser) emitToolResult(id string, ok bool, content json.RawMessage, outputRef string, appendEvent func(protocol.EngineEvent)) {
	call := p.calls[id]
	if call == nil || call.reported {
		return
	}
	call.result = ok
	call.reported = true
	appendEvent(protocol.EngineEvent{
		Type: "tool.result", CallID: id, OK: ok,
		OutputSummary: rawText(content), OutputRef: outputRef,
	})
}

func (p *Parser) closePendingCalls(appendEvent func(protocol.EngineEvent)) {
	for _, call := range p.calls {
		if !call.reported {
			call.reported = true
			appendEvent(protocol.EngineEvent{
				Type: "notice", Level: "warn", Text: "工具呼叫沒有對應結果",
			})
		}
	}
}

func toolCategory(name string) string {
	switch strings.ToLower(name) {
	case "read", "grep", "glob", "ls", "notebookread":
		return "file"
	case "bash", "shell":
		return "shell"
	case "webfetch", "websearch":
		return "web"
	default:
		if strings.HasPrefix(name, "mcp__") {
			return "mcp"
		}
		return "other"
	}
}

func toolInputSummary(input json.RawMessage) string {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(input, &object); err != nil {
		return "工具參數已省略"
	}
	parts := make([]string, 0, len(object))
	for _, key := range []string{"command", "file_path", "pattern", "path", "query", "url"} {
		value, ok := object[key]
		if !ok {
			continue
		}
		text := rawText(value)
		if text == "" {
			continue
		}
		if len(text) > 200 {
			text = text[:200] + "…"
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		return "工具參數已省略"
	}
	return strings.Join(parts, " ")
}

func rawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		parts := make([]string, 0, len(blocks))
		for _, block := range blocks {
			if part := rawText(block.Content); part != "" {
				parts = append(parts, part)
			} else if part := block.Text; part != "" {
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return ""
}

func errorFromRaw(raw json.RawMessage, subtype, fallback, code, message string, retryable bool) protocol.EngineEvent {
	var detail struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	}
	_ = json.Unmarshal(raw, &detail)
	if code == "" {
		code = detail.Code
	}
	if code == "" {
		code = subtype
	}
	if code == "" {
		code = "provider_error"
	}
	if message == "" {
		message = detail.Message
	}
	if message == "" {
		message = fallback
	}
	if message == "" {
		message = "引擎回報錯誤"
	}
	return protocol.EngineEvent{
		Type: "error", Code: mapErrorCode(code), Message: message, Retryable: retryable || detail.Retryable,
	}
}

func mapErrorCode(code string) string {
	lower := strings.ToLower(code)
	switch {
	case strings.Contains(lower, "auth"), strings.Contains(lower, "oauth"), strings.Contains(lower, "token"):
		return "auth_expired"
	case strings.Contains(lower, "quota"), strings.Contains(lower, "billing"):
		return "quota_exhausted"
	case strings.Contains(lower, "rate"), strings.Contains(lower, "overloaded"):
		return "rate_limited"
	case strings.Contains(lower, "crash"), strings.Contains(lower, "exit"):
		return "process_crashed"
	case strings.Contains(lower, "stall"):
		return "stalled"
	case strings.Contains(lower, "invalid"), strings.Contains(lower, "parameter"):
		return "invalid_request"
	default:
		return "provider_error"
	}
}
