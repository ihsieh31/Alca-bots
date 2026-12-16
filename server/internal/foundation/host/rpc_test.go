package host_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func TestFrameSplitReadAndOversize(t *testing.T) {
	t.Run("分割讀取與大端序長度", func(t *testing.T) {
		want := rpc.Request{
			ID:     "req_1",
			Method: "worker.start",
			Params: json.RawMessage(`{"run_id":"run_1","attempt_id":"att_1"}`),
		}
		var buf bytes.Buffer
		if err := host.WriteFrame(&buf, want); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		raw := buf.Bytes()
		if len(raw) <= 4 {
			t.Fatalf("frame 太短: %d bytes", len(raw))
		}
		gotLen := binary.BigEndian.Uint32(raw[:4])
		if gotLen != uint32(len(raw)-4) {
			t.Fatalf("長度前綴 = %d，預期 %d", gotLen, len(raw)-4)
		}
		var got rpc.Request
		if err := host.ReadFrame(iotest.OneByteReader(bytes.NewReader(raw)), &got); err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if got.ID != want.ID || got.Method != want.Method || string(got.Params) != string(want.Params) {
			t.Fatalf("roundtrip = %+v，預期 %+v", got, want)
		}
	})

	t.Run("超大 frame 標頭", func(t *testing.T) {
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], 8<<20+1)
		var got rpc.Request
		err := host.ReadFrame(bytes.NewReader(header[:]), &got)
		if err == nil {
			t.Fatal("超過 8MiB 的 frame 應回錯")
		}
		if errors.Is(err, io.EOF) {
			t.Fatalf("超大 frame 不應回 EOF: %v", err)
		}
	})

	t.Run("超大 frame 寫入", func(t *testing.T) {
		payload := struct {
			Data string `json:"data"`
		}{Data: strings.Repeat("a", 8<<20)}
		var buf bytes.Buffer
		if err := host.WriteFrame(&buf, payload); err == nil {
			t.Fatal("超過 8MiB 的 frame 應拒絕寫入")
		}
		if buf.Len() != 0 {
			t.Fatalf("失敗時不應寫出部分 frame，實際 %d bytes", buf.Len())
		}
	})

	t.Run("截斷與空 frame", func(t *testing.T) {
		var got rpc.Request
		if err := host.ReadFrame(bytes.NewReader([]byte{0, 0}), &got); err == nil {
			t.Fatal("截斷的長度前綴應回錯")
		}
		truncated := make([]byte, 4+8)
		binary.BigEndian.PutUint32(truncated[:4], 32)
		err := host.ReadFrame(bytes.NewReader(truncated), &got)
		if err == nil {
			t.Fatal("截斷的 frame 內容應回錯")
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("截斷錯誤應為 io.ErrUnexpectedEOF，實際 %v", err)
		}
		zero := make([]byte, 4)
		if err := host.ReadFrame(bytes.NewReader(zero), &got); err == nil {
			t.Fatal("長度 0 的 frame 應回錯")
		}
	})

	t.Run("正常 EOF", func(t *testing.T) {
		var got rpc.Request
		if err := host.ReadFrame(bytes.NewReader(nil), &got); !errors.Is(err, io.EOF) {
			t.Fatalf("空輸入應回 io.EOF，實際 %v", err)
		}
	})
}

func TestRPCErrorRoundTrip(t *testing.T) {
	t.Run("錯誤回應", func(t *testing.T) {
		want := rpc.Response{
			ID: "req_err",
			Error: &protocol.Error{
				Code:       "not_found",
				MessageKey: "errors.not_found",
				Detail:     map[string]string{"id": "run_1"},
			},
		}
		var buf bytes.Buffer
		if err := host.WriteFrame(&buf, want); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		var got rpc.Response
		if err := host.ReadFrame(&buf, &got); err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if got.ID != want.ID || got.Error == nil {
			t.Fatalf("roundtrip = %+v", got)
		}
		if got.Error.Code != "not_found" || got.Error.MessageKey != "errors.not_found" || got.Error.Detail["id"] != "run_1" {
			t.Fatalf("Error = %+v", got.Error)
		}
		if len(got.Result) != 0 {
			t.Fatalf("錯誤回應不應帶 result: %s", got.Result)
		}
	})

	t.Run("事件 frame", func(t *testing.T) {
		want := rpc.Frame{
			Kind: rpc.FrameEvent,
			Event: &protocol.AttemptEvent{
				RunID:     "run_1",
				AttemptID: "att_1",
				Seq:       3,
				Event:     protocol.EngineEvent{Type: "text.delta", Text: "你好"},
			},
		}
		var buf bytes.Buffer
		if err := host.WriteFrame(&buf, want); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		var got rpc.Frame
		if err := host.ReadFrame(&buf, &got); err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if got.Kind != want.Kind || got.Event == nil || got.Event.RunID != "run_1" || got.Event.Event.Text != "你好" {
			t.Fatalf("roundtrip = %+v", got)
		}
	})

	t.Run("寫入錯誤傳播", func(t *testing.T) {
		sentinel := errors.New("write failed")
		err := host.WriteFrame(failingWriter{err: sentinel}, rpc.Request{ID: "req_1", Method: "ping"})
		if !errors.Is(err, sentinel) {
			t.Fatalf("WriteFrame 應包裝底層錯誤，實際 %v", err)
		}
	})
}

type failingWriter struct{ err error }

func (w failingWriter) Write(p []byte) (int, error) { return 0, w.err }
