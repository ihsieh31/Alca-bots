// Package engine 定義引擎轉接器與 orchestrator 共用的正規化事件。
package engine

import "github.com/ihsieh31/alca-bots/server/pkg/protocol"

// Event 是 engine-events 契約的單一 Go 定義入口。
// 真正的欄位與 JSON 序列化由 protocol.EngineEvent 擁有。
type Event = protocol.EngineEvent
