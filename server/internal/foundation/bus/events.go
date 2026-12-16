// Package bus 提供行程內的型別化事件匯流排，並以完整登記表限制誰可以發出與訂閱事件。
package bus

import (
	"encoding/json"
	"fmt"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// EventType 是 events.md 登記的事件名稱。
type EventType string

// 完整事件目錄。事件名稱是固定常數，讓 archcheck 能靜態追蹤發佈點。
const (
	UserCreated             EventType = "user.created"
	UserDisabled            EventType = "user.disabled"
	DevicePaired            EventType = "device.paired"
	DeviceRevoked           EventType = "device.revoked"
	BotCreated              EventType = "bot.created"
	BotUpdated              EventType = "bot.updated"
	BotArchived             EventType = "bot.archived"
	RoomCreated             EventType = "room.created"
	RoomUpdated             EventType = "room.updated"
	MessageCreated          EventType = "message.created"
	MessageUpdated          EventType = "message.updated"
	RunStateChanged         EventType = "run.state_changed"
	RunEvent                EventType = "run.event"
	TaskCreated             EventType = "task.created"
	TaskCompleted           EventType = "task.completed"
	ChainHalted             EventType = "chain.halted"
	ApprovalRequested       EventType = "approval.requested"
	ApprovalResolved        EventType = "approval.resolved"
	ApprovalExpired         EventType = "approval.expired"
	AccessRequested         EventType = "access.requested"
	AccessResolved          EventType = "access.resolved"
	GrantRevoked            EventType = "grant.revoked"
	GuestAnswered           EventType = "guest.answered"
	FileDelivered           EventType = "file.delivered"
	FileVisibilityChanged   EventType = "file.visibility_changed"
	CredentialAdded         EventType = "credential.added"
	CredentialRemoved       EventType = "credential.removed"
	CredentialStatusChanged EventType = "credential.status_changed"
	BrowserInstanceStarted  EventType = "browser.instance_started"
	BrowserInstanceStopped  EventType = "browser.instance_stopped"
	BrowserHandoffNeeded    EventType = "browser.handoff_needed"
	BrowserHandoffDone      EventType = "browser.handoff_done"
	PolicyChanged           EventType = "policy.changed"
	BudgetThreshold         EventType = "budget.threshold"
	ConnectorChanged        EventType = "connector.changed"
	SandboxOpened           EventType = "sandbox.opened"
	SandboxApplied          EventType = "sandbox.applied"
	SandboxClosed           EventType = "sandbox.closed"
	ScheduleFired           EventType = "schedule.fired"
	ScheduleCreated         EventType = "schedule.created"
	AuditAppended           EventType = "audit.appended"
)

// Event 是 Envelope；Payload 只有型別化事件的資料，Envelope 欄位不重複放進 Payload。
type Event struct {
	ID      string          `json:"id"`
	TS      json.RawMessage `json:"ts"`
	Type    EventType       `json:"type"`
	UserIDs []string        `json:"user_ids"`
	Payload json.RawMessage `json:"payload"`
}

// Registration 是 events.md 一列的完整登記資料。Fields 是 payload 的 JSON 欄位名稱，
// Payload 是指定的 payload 型別，registry_test 會同時檢查兩者。
type Registration struct {
	Type        EventType
	Publisher   string
	Subscribers []string
	Fields      []string
	Payload     any
}

// NewEvent 建立 envelopes；payload 需要先由 MarshalPayload 转成 json.RawMessage。
func NewEvent(kind EventType, users []string, payload json.RawMessage) (Event, error) {
	reg, ok := Registry[kind]
	if !ok {
		return Event{}, fmt.Errorf("未知事件 %q", kind)
	}
	if payload == nil || string(payload) == "null" {
		payload = json.RawMessage("{}")
	}
	var decoded any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return Event{}, fmt.Errorf("事件 %q payload 不是有效 JSON: %w", kind, err)
	}
	allowed := make(map[string]bool, len(reg.Fields))
	for _, field := range reg.Fields {
		allowed[field] = true
	}
	if object, ok := decoded.(map[string]any); ok {
		for field := range object {
			if !allowed[field] {
				return Event{}, fmt.Errorf("事件 %q payload 含未登記欄位 %q", kind, field)
			}
		}
	}
	id, err := protocol.NewID("evt")
	if err != nil {
		return Event{}, fmt.Errorf("產生事件識別碼: %w", err)
	}
	copiedUsers := append([]string(nil), users...)
	if copiedUsers == nil {
		copiedUsers = []string{}
	}
	return Event{
		ID:      id,
		Type:    kind,
		UserIDs: copiedUsers,
		Payload: append(json.RawMessage(nil), payload...),
	}, nil
}

// MarshalPayload 把事件 payload 轉成 NewEvent 需要的 json.RawMessage。
func MarshalPayload(payload any) (json.RawMessage, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化事件 payload: %w", err)
	}
	return encoded, nil
}

// 下列 payload 型別逐欄對照 events.md；json tag 同時是 registry_test 的檢查來源。

type UserCreatedEvent struct {
	UserID   string `json:"user_id"`
	UnixUser string `json:"unix_user"`
}

type UserDisabledEvent struct {
	UserID string `json:"user_id"`
}

type DevicePairedEvent struct {
	UserID   string `json:"user_id"`
	DeviceID string `json:"device_id"`
}

type DeviceRevokedEvent struct {
	UserID   string `json:"user_id"`
	DeviceID string `json:"device_id"`
}

type BotCreatedEvent struct {
	BotID   string `json:"bot_id"`
	OwnerID string `json:"owner_id"`
}

type BotUpdatedEvent struct {
	BotID   string `json:"bot_id"`
	OwnerID string `json:"owner_id"`
}

type BotArchivedEvent struct {
	BotID   string `json:"bot_id"`
	OwnerID string `json:"owner_id"`
}

type RoomCreatedEvent struct {
	RoomID string `json:"room_id"`
}

type RoomUpdatedEvent struct {
	RoomID string `json:"room_id"`
}

type MessageCreatedEvent struct {
	RoomID    string   `json:"room_id"`
	MessageID string   `json:"message_id"`
	Author    string   `json:"author"`
	Mentions  []string `json:"mentions"`
	ChainID   string   `json:"chain_id"`
}

type MessageUpdatedEvent struct {
	RoomID    string `json:"room_id"`
	MessageID string `json:"message_id"`
}

type RunStateChangedEvent struct {
	RunID     string `json:"run_id"`
	BotID     string `json:"bot_id"`
	RoomID    string `json:"room_id"`
	From      string `json:"from"`
	To        string `json:"to"`
	ErrorCode string `json:"error_code"`
}

type RunEventEvent struct {
	RunID       string                `json:"run_id"`
	EngineEvent protocol.AttemptEvent `json:"engine_event"`
}

type TaskCreatedEvent struct {
	TaskID        string `json:"task_id"`
	ParentRunID   string `json:"parent_run_id"`
	AssigneeBotID string `json:"assignee_bot_id"`
}

type TaskCompletedEvent struct {
	TaskID          string `json:"task_id"`
	ParentRunID     string `json:"parent_run_id"`
	AssigneeBotID   string `json:"assignee_bot_id"`
	ResultMessageID string `json:"result_message_id"`
}

type ChainHaltedEvent struct {
	ChainID string `json:"chain_id"`
	Reason  string `json:"reason"`
}

type ApprovalRequestedEvent struct {
	ApprovalID string `json:"approval_id"`
	RunID      string `json:"run_id"`
	Risk       string `json:"risk"`
	Summary    string `json:"summary"`
}

type ApprovalResolvedEvent struct {
	ApprovalID string `json:"approval_id"`
	RunID      string `json:"run_id"`
	Outcome    string `json:"outcome"`
}

type ApprovalExpiredEvent struct {
	ApprovalID string `json:"approval_id"`
	RunID      string `json:"run_id"`
}

type AccessRequestedEvent struct {
	RequestID string `json:"request_id"`
	Requester string `json:"requester"`
	Owner     string `json:"owner"`
}

type AccessResolvedEvent struct {
	RequestID  string  `json:"request_id"`
	Outcome    string  `json:"outcome"`
	DeliveryID *string `json:"delivery_id,omitempty"`
}

type GrantRevokedEvent struct {
	GrantID string `json:"grant_id"`
}

type GuestAnsweredEvent struct {
	OwnerID string `json:"owner_id"`
	AskerID string `json:"asker_id"`
	RoomID  string `json:"room_id"`
}

type FileDeliveredEvent struct {
	ToUser   string `json:"to_user"`
	FromUser string `json:"from_user"`
	Path     string `json:"path"`
}

type CredentialAddedEvent struct {
	CredentialID string `json:"credential_id"`
	Owner        string `json:"owner"`
	Status       string `json:"status"`
}

type CredentialRemovedEvent struct {
	CredentialID string `json:"credential_id"`
	Owner        string `json:"owner"`
	Status       string `json:"status"`
}

type FileVisibilityChangedEvent struct {
	UserID string `json:"user_id"`
	Path   string `json:"path"`
	Area   string `json:"area"`
}

type CredentialStatusChangedEvent struct {
	CredentialID string `json:"credential_id"`
	Owner        string `json:"owner"`
	Status       string `json:"status"`
}

type BrowserInstanceStartedEvent struct {
	UserID string `json:"user_id"`
}

type BrowserInstanceStoppedEvent struct {
	UserID string `json:"user_id"`
}

type BrowserHandoffNeededEvent struct {
	HandoffID string `json:"handoff_id"`
	UserID    string `json:"user_id"`
	RunID     string `json:"run_id"`
	URL       string `json:"url"`
}

type BrowserHandoffDoneEvent struct {
	HandoffID string `json:"handoff_id"`
	RunID     string `json:"run_id"`
}

type PolicyChangedEvent struct {
	Scope  string `json:"scope"`
	UserID string `json:"user_id"`
}

type BudgetThresholdEvent struct {
	UserID string `json:"user_id"`
	Level  string `json:"level"`
	Spent  int64  `json:"spent"`
	Budget int64  `json:"budget"`
}

type ConnectorChangedEvent struct {
	UserID   string `json:"user_id"`
	Provider string `json:"provider"`
}

type SandboxOpenedEvent struct {
	SandboxID string `json:"sandbox_id"`
	RunID     string `json:"run_id"`
}

type SandboxAppliedEvent struct {
	SandboxID string `json:"sandbox_id"`
	RunID     string `json:"run_id"`
}

type SandboxClosedEvent struct {
	SandboxID string `json:"sandbox_id"`
	RunID     string `json:"run_id"`
}

type ScheduleFiredEvent struct {
	ScheduleID string `json:"schedule_id"`
	BotID      string `json:"bot_id"`
	RoomID     string `json:"room_id"`
	Prompt     string `json:"prompt"`
	Late       bool   `json:"late"`
}

type ScheduleCreatedEvent struct {
	ScheduleID    string `json:"schedule_id"`
	NeedsApproval bool   `json:"needs_approval"`
}

type AuditAppendedEvent struct {
	EntryID      string `json:"entry_id"`
	Actor        string `json:"actor"`
	TargetUserID string `json:"target_user_id"`
	Action       string `json:"action"`
}
