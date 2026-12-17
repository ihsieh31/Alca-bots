// Package rpc 定義本機程序間長度前綴 JSON frame 的共用封套與方法名稱。
package rpc

import (
	"encoding/json"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type Request struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *protocol.Error `json:"error,omitempty"`
}

type Frame struct {
	Kind     string                 `json:"kind"`
	Response *Response              `json:"response,omitempty"`
	Event    *protocol.AttemptEvent `json:"event,omitempty"`
	Raw      json.RawMessage        `json:"raw,omitempty"`
	Login    *protocol.LoginSession `json:"login,omitempty"`
}

// Frame.Kind 的固定值。
const (
	FrameResponse  = "response"
	FrameEvent     = "event"
	FrameRaw       = "raw"
	FrameLogin     = "login"
	FrameLoginCode = "login_code"
)

// Method 是本機 RPC 的方法名稱。
type Method string

// alca-helper 方法，對照 docs/contracts/rpc.md。
const (
	MethodPing         Method = "ping"
	MethodUserCreate   Method = "user.create"
	MethodUserDisable  Method = "user.disable"
	MethodUserDelete   Method = "user.delete"
	MethodACLSet       Method = "acl.set"
	MethodWorkerEnsure Method = "worker.ensure"
	MethodWorkerStop   Method = "worker.stop"
)

// 成員 worker 只接受以下方法；登入代碼走 worker.login 同連線的後續 frame。
const (
	MethodWorkerStatus     Method = "worker.status"
	MethodWorkerAuthStatus Method = "worker.auth_status"
	MethodWorkerStart      Method = "worker.start"
	MethodWorkerCancel     Method = "worker.cancel"
	MethodWorkerLogin      Method = "worker.login"
)

var helperMethods = []Method{
	MethodPing,
	MethodUserCreate,
	MethodUserDisable,
	MethodUserDelete,
	MethodACLSet,
	MethodWorkerEnsure,
	MethodWorkerStop,
}

var workerMethods = []Method{
	MethodWorkerStatus,
	MethodWorkerAuthStatus,
	MethodWorkerStart,
	MethodWorkerCancel,
	MethodWorkerLogin,
}

func HelperMethods() []Method {
	return append([]Method(nil), helperMethods...)
}

func WorkerMethods() []Method {
	return append([]Method(nil), workerMethods...)
}

func (m Method) IsHelper() bool {
	for _, method := range helperMethods {
		if m == method {
			return true
		}
	}
	return false
}

func (m Method) IsWorker() bool {
	for _, method := range workerMethods {
		if m == method {
			return true
		}
	}
	return false
}
