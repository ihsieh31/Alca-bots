package rpc_test

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func TestRPCEnvelopeRoundTrip(t *testing.T) {
	t.Run("Request", func(t *testing.T) {
		in := rpc.Request{ID: "req_1", Method: "worker.start", Params: json.RawMessage(`{"run_id":"run_1"}`)}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var out rpc.Request
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if out.ID != in.ID || out.Method != in.Method || string(out.Params) != string(in.Params) {
			t.Fatalf("roundtrip = %+v，預期 %+v", out, in)
		}
	})

	t.Run("ResponseResult", func(t *testing.T) {
		in := rpc.Response{ID: "req_1", Result: json.RawMessage(`{"ok":true}`)}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal map: %v", err)
		}
		if _, ok := got["error"]; ok {
			t.Fatalf("成功回應不應含 error: %s", raw)
		}
		var out rpc.Response
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if out.ID != in.ID || string(out.Result) != string(in.Result) || out.Error != nil {
			t.Fatalf("roundtrip = %+v", out)
		}
	})

	t.Run("ResponseError", func(t *testing.T) {
		in := rpc.Response{ID: "req_2", Error: &protocol.Error{
			Code:       "not_found",
			MessageKey: "errors.not_found",
			Detail:     map[string]string{"id": "run_1"},
		}}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("Unmarshal map: %v", err)
		}
		if _, ok := got["result"]; ok {
			t.Fatalf("錯誤回應不應含 result: %s", raw)
		}
		var out rpc.Response
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		if out.Error == nil || out.Error.Code != "not_found" || out.Error.MessageKey != "errors.not_found" || out.Error.Detail["id"] != "run_1" {
			t.Fatalf("roundtrip = %+v", out)
		}
	})

	t.Run("Frames", func(t *testing.T) {
		frames := []rpc.Frame{
			{Kind: rpc.FrameResponse, Response: &rpc.Response{ID: "req_3", Result: json.RawMessage(`"pong"`)}},
			{Kind: rpc.FrameEvent, Event: &protocol.AttemptEvent{
				RunID:     "run_1",
				AttemptID: "att_1",
				Seq:       1,
				Event:     protocol.EngineEvent{Type: "text.delta", Text: "你好"},
			}},
			{Kind: rpc.FrameRaw, Raw: json.RawMessage(`{"type":"system","subtype":"init"}`)},
			{Kind: rpc.FrameLogin, Login: &protocol.LoginSession{
				ID:    "login_1",
				URL:   "https://example.test/oauth",
				State: "pending",
			}},
		}
		for _, in := range frames {
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatalf("Marshal %s: %v", in.Kind, err)
			}
			var out rpc.Frame
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatalf("Unmarshal %s: %v", in.Kind, err)
			}
			if out.Kind != in.Kind {
				t.Fatalf("Kind = %q，預期 %q", out.Kind, in.Kind)
			}
			switch in.Kind {
			case rpc.FrameResponse:
				if out.Response == nil || out.Response.ID != "req_3" {
					t.Fatalf("Response frame roundtrip = %s", raw)
				}
			case rpc.FrameEvent:
				if out.Event == nil || out.Event.RunID != "run_1" || out.Event.Event.Type != "text.delta" || out.Event.Event.Text != "你好" {
					t.Fatalf("Event frame roundtrip = %s", raw)
				}
			case rpc.FrameRaw:
				if string(out.Raw) != string(in.Raw) {
					t.Fatalf("Raw frame roundtrip = %s", raw)
				}
			case rpc.FrameLogin:
				if out.Login == nil || out.Login.ID != "login_1" || out.Login.URL != "https://example.test/oauth" {
					t.Fatalf("Login frame roundtrip = %s", raw)
				}
			}
		}
	})
}

func TestRPCMethodEnums(t *testing.T) {
	wantHelper := []string{"ping", "user.create", "user.disable", "user.delete", "acl.set", "worker.ensure", "worker.stop"}
	wantWorker := []string{"worker.status", "worker.auth_status", "worker.start", "worker.cancel", "worker.login"}

	toStrings := func(methods []rpc.Method) []string {
		out := make([]string, len(methods))
		for i, m := range methods {
			out[i] = string(m)
		}
		sort.Strings(out)
		return out
	}
	sort.Strings(wantHelper)
	sort.Strings(wantWorker)
	if got := toStrings(rpc.HelperMethods()); !reflect.DeepEqual(got, wantHelper) {
		t.Fatalf("HelperMethods = %v，預期 %v", got, wantHelper)
	}
	if got := toStrings(rpc.WorkerMethods()); !reflect.DeepEqual(got, wantWorker) {
		t.Fatalf("WorkerMethods = %v，預期 %v", got, wantWorker)
	}

	for _, method := range rpc.HelperMethods() {
		if !method.IsHelper() || method.IsWorker() {
			t.Fatalf("%q 應只屬於 helper 方法", method)
		}
	}
	for _, method := range rpc.WorkerMethods() {
		if !method.IsWorker() || method.IsHelper() {
			t.Fatalf("%q 應只屬於 worker 方法", method)
		}
	}
	if rpc.MethodWorkerEnsure.IsWorker() {
		t.Fatalf("worker.ensure 是 helper 方法，不是成員 worker 方法")
	}
	if rpc.Method("unknown.method").IsHelper() || rpc.Method("unknown.method").IsWorker() {
		t.Fatalf("未知方法不應被視為已登記方法")
	}
}
