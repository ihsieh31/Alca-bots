package protocol

import "encoding/json"

// MarshalJSON 逐列對照 docs/contracts/engine-events.md。每種事件只序列化
// 該表為它定義的欄位（並固定以 type 開頭），避免把整個 struct 的零值欄位都吐出去。
func (e EngineEvent) MarshalJSON() ([]byte, error) {
	switch e.Type {
	case "session":
		return json.Marshal(struct {
			Type      string `json:"type"`
			SessionID string `json:"session_id"`
		}{e.Type, e.SessionID})
	case "text.delta", "text.done", "reasoning.summary":
		return json.Marshal(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{e.Type, e.Text})
	case "tool.call":
		input := e.Input
		if len(input) == 0 {
			input = nil
		}
		return json.Marshal(struct {
			Type         string          `json:"type"`
			CallID       string          `json:"call_id"`
			Name         string          `json:"name"`
			Category     string          `json:"category"`
			InputSummary string          `json:"input_summary"`
			Input        json.RawMessage `json:"input"`
		}{e.Type, e.CallID, e.Name, e.Category, e.InputSummary, input})
	case "tool.result":
		return json.Marshal(struct {
			Type          string `json:"type"`
			CallID        string `json:"call_id"`
			OK            bool   `json:"ok"`
			OutputSummary string `json:"output_summary"`
			OutputRef     string `json:"output_ref"`
		}{e.Type, e.CallID, e.OK, e.OutputSummary, e.OutputRef})
	case "file.changed":
		paths := e.Paths
		if paths == nil {
			paths = []string{}
		}
		return json.Marshal(struct {
			Type  string   `json:"type"`
			Paths []string `json:"paths"`
		}{e.Type, paths})
	case "approval.needed":
		return json.Marshal(struct {
			Type       string `json:"type"`
			ApprovalID string `json:"approval_id"`
		}{e.Type, e.ApprovalID})
	case "usage":
		return json.Marshal(struct {
			Type      string `json:"type"`
			TokensIn  int64  `json:"tokens_in"`
			TokensOut int64  `json:"tokens_out"`
			CachedIn  int64  `json:"cached_in"`
		}{e.Type, e.TokensIn, e.TokensOut, e.CachedIn})
	case "notice":
		return json.Marshal(struct {
			Type  string `json:"type"`
			Level string `json:"level"`
			Text  string `json:"text"`
		}{e.Type, e.Level, e.Text})
	case "done":
		return json.Marshal(struct {
			Type      string `json:"type"`
			Status    string `json:"status"`
			FinalText string `json:"final_text"`
		}{e.Type, e.Status, e.FinalText})
	case "error":
		return json.Marshal(struct {
			Type      string `json:"type"`
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		}{e.Type, e.Code, e.Message, e.Retryable})
	default:
		return e.marshalUnknownEngineEvent()
	}
}

// marshalUnknownEngineEvent 對尚未登錄的事件只保留非零值欄位，避免未來事件被丟光。
func (e EngineEvent) marshalUnknownEngineEvent() ([]byte, error) {
	out := map[string]any{"type": e.Type}
	if e.SessionID != "" {
		out["session_id"] = e.SessionID
	}
	if e.Text != "" {
		out["text"] = e.Text
	}
	if e.CallID != "" {
		out["call_id"] = e.CallID
	}
	if e.Name != "" {
		out["name"] = e.Name
	}
	if e.Category != "" {
		out["category"] = e.Category
	}
	if e.InputSummary != "" {
		out["input_summary"] = e.InputSummary
	}
	if len(e.Input) > 0 {
		out["input"] = e.Input
	}
	if e.OK {
		out["ok"] = true
	}
	if e.OutputSummary != "" {
		out["output_summary"] = e.OutputSummary
	}
	if e.OutputRef != "" {
		out["output_ref"] = e.OutputRef
	}
	if len(e.Paths) > 0 {
		out["paths"] = e.Paths
	}
	if e.ApprovalID != "" {
		out["approval_id"] = e.ApprovalID
	}
	if e.TokensIn != 0 {
		out["tokens_in"] = e.TokensIn
	}
	if e.TokensOut != 0 {
		out["tokens_out"] = e.TokensOut
	}
	if e.CachedIn != 0 {
		out["cached_in"] = e.CachedIn
	}
	if e.Level != "" {
		out["level"] = e.Level
	}
	if e.Status != "" {
		out["status"] = e.Status
	}
	if e.FinalText != "" {
		out["final_text"] = e.FinalText
	}
	if e.Code != "" {
		out["code"] = e.Code
	}
	if e.Message != "" {
		out["message"] = e.Message
	}
	if e.Retryable {
		out["retryable"] = true
	}
	return json.Marshal(out)
}
