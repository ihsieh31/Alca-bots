// Package protocol 定義跨模組、RPC 與 Client API 共用的資料契約。
package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// MinClientVersion 是 M1 客戶端的最低版本識別。
const MinClientVersion = "m1"

// Principal 是通過驗證的呼叫者身分與能力集合。
type Principal struct {
	UserID       string   `json:"user_id,omitempty"`
	DeviceID     string   `json:"device_id,omitempty"`
	Role         string   `json:"role"`
	Capabilities []string `json:"capabilities"`
}

// Can 只檢查 Principal 明確擁有的能力；角色不會自動賦予能力或資料可見性。
func (p Principal) Can(capability string) bool {
	for _, c := range p.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

func (p Principal) MarshalJSON() ([]byte, error) {
	if p.Capabilities == nil {
		p.Capabilities = []string{}
	}
	type alias Principal
	return json.Marshal(alias(p))
}

// Error 是跨 HTTP 與 RPC 的穩定錯誤形狀；內部原因不進對外訊息。
type Error struct {
	Code       string            `json:"code"`
	MessageKey string            `json:"message_key"`
	Detail     map[string]string `json:"detail"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" && e.MessageKey == "" {
		return "error"
	}
	if e.MessageKey == "" {
		return e.Code
	}
	if e.Code == "" {
		return e.MessageKey
	}
	return e.Code + ": " + e.MessageKey
}

func (e Error) MarshalJSON() ([]byte, error) {
	if e.Detail == nil {
		e.Detail = map[string]string{}
	}
	type alias Error
	return json.Marshal(alias(e))
}

// NewID 產生前綴加 128-bit 隨機值的識別碼。
func NewID(prefix string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("產生識別碼: %w", err)
	}
	id := hex.EncodeToString(raw[:])
	if prefix == "" {
		return id, nil
	}
	if strings.HasSuffix(prefix, "_") {
		return prefix + id, nil
	}
	return prefix + "_" + id, nil
}

type User struct {
	ID          string     `json:"id,omitempty"`
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Role        string     `json:"role"`
	UnixUser    string     `json:"unix_user"`
	UnixUID     uint32     `json:"unix_uid"`
	State       string     `json:"state"`
	CreatedAt   time.Time  `json:"created_at"`
	DisabledAt  *time.Time `json:"disabled_at"`
}

// TeamMember is the limited directory entry visible to signed-in members.
type TeamMember struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type UserSpec struct {
	ClientID    string `json:"client_id,omitempty"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

type Device struct {
	ID        string     `json:"id,omitempty"`
	UserID    string     `json:"user_id,omitempty"`
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`
	Current   bool       `json:"current"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

type DeviceInfo struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type PairResult struct {
	Session   string    `json:"-"`
	Device    Device    `json:"device"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Invite struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

type RunLimits struct {
	MaxMinutes   int `json:"max_minutes"`
	MaxToolCalls int `json:"max_tool_calls"`
}

type Policy struct {
	AllowedSources    []string  `json:"allowed_sources"`
	AllowedModels     []string  `json:"allowed_models"`
	MaxConcurrentRuns int       `json:"max_concurrent_runs"`
	RunLimits         RunLimits `json:"run_limits"`
}

func (p Policy) MarshalJSON() ([]byte, error) {
	if p.AllowedSources == nil {
		p.AllowedSources = []string{}
	}
	if p.AllowedModels == nil {
		p.AllowedModels = []string{}
	}
	type alias Policy
	return json.Marshal(alias(p))
}

type PolicyPatch struct {
	AllowedSources    *[]string  `json:"allowed_sources"`
	AllowedModels     *[]string  `json:"allowed_models"`
	MaxConcurrentRuns *int       `json:"max_concurrent_runs"`
	RunLimits         *RunLimits `json:"run_limits"`
}

type UsageRecord struct {
	ReceiptID  string `json:"receipt_id,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	BotID      string `json:"bot_id,omitempty"`
	Source     string `json:"source"`
	Model      string `json:"model"`
	Purpose    string `json:"purpose"`
	Runs       int64  `json:"runs"`
	RunSeconds int64  `json:"run_seconds"`
	TokensIn   int64  `json:"tokens_in"`
	TokensOut  int64  `json:"tokens_out"`
}

type Bot struct {
	ID                 string    `json:"id,omitempty"`
	OwnerID            string    `json:"owner_id,omitempty"`
	Name               string    `json:"name"`
	Kind               string    `json:"kind"`
	Model              string    `json:"model"`
	EnginePref         string    `json:"engine_pref"`
	CredentialPref     string    `json:"credential_pref"`
	InstructionVersion string    `json:"instruction_version"`
	Tools              []string  `json:"tools"`
	Skills             []string  `json:"skills"`
	CreatedAt          time.Time `json:"created_at"`
}

func (b Bot) MarshalJSON() ([]byte, error) {
	if b.Tools == nil {
		b.Tools = []string{}
	}
	if b.Skills == nil {
		b.Skills = []string{}
	}
	type alias Bot
	return json.Marshal(alias(b))
}

type Room struct {
	ID               string           `json:"id,omitempty"`
	OwnerID          string           `json:"owner_id,omitempty"`
	Kind             string           `json:"kind"`
	Title            string           `json:"title"`
	LeadBotID        string           `json:"lead_bot_id,omitempty"`
	WorkspaceVersion string           `json:"workspace_version"`
	LastSeq          int64            `json:"last_seq"`
	LastMessage      *RoomLastMessage `json:"last_message"`
	BotName          string           `json:"bot_name"`
	ActiveRun        *RoomActiveRun   `json:"active_run"`
}

// RoomLastMessage 是房間投影中的最後一則可見訊息摘要；Preview 是純文字且不超過 140 字。
type RoomLastMessage struct {
	ID         string    `json:"id"`
	AuthorKind string    `json:"author_kind"`
	Preview    string    `json:"preview"`
	CreatedAt  time.Time `json:"created_at"`
}

// RoomActiveRun 是房間目前的活動執行摘要；狀態使用既有 RunState 列舉。
type RoomActiveRun struct {
	ID     string   `json:"id"`
	Status RunState `json:"status"`
}

type Message struct {
	ID               string    `json:"id,omitempty"`
	OwnerUserID      string    `json:"owner_user_id,omitempty"`
	RoomID           string    `json:"room_id,omitempty"`
	ClientID         string    `json:"client_id,omitempty"`
	AuthorKind       string    `json:"author_kind"`
	AuthorID         string    `json:"author_id,omitempty"`
	Kind             string    `json:"kind"`
	Text             string    `json:"text"`
	RunID            string    `json:"run_id,omitempty"`
	WorkspaceVersion string    `json:"workspace_version"`
	Seq              int64     `json:"seq"`
	CreatedAt        time.Time `json:"created_at"`
}

type NewMessage struct {
	ClientID         string `json:"client_id,omitempty"`
	Text             string `json:"text"`
	WorkspaceVersion string `json:"workspace_version"`
}

type RunState string

const (
	RunQueued          RunState = "queued"
	RunStarting        RunState = "starting"
	RunRunning         RunState = "running"
	RunWaitingApproval RunState = "waiting_approval"
	RunParked          RunState = "parked"
	RunCompleted       RunState = "completed"
	RunFailed          RunState = "failed"
	RunCancelled       RunState = "cancelled"
	RunInterrupted     RunState = "interrupted"
)

type Run struct {
	ID               string   `json:"id,omitempty"`
	OwnerUserID      string   `json:"owner_user_id,omitempty"`
	BotID            string   `json:"bot_id,omitempty"`
	RoomID           string   `json:"room_id,omitempty"`
	TriggerMessageID string   `json:"trigger_message_id,omitempty"`
	InputSnapshotID  string   `json:"input_snapshot_id,omitempty"`
	CurrentAttemptID string   `json:"current_attempt_id,omitempty"`
	FinalMessageID   string   `json:"final_message_id,omitempty"`
	ErrorCode        string   `json:"error_code"`
	TriggerSeq       int64    `json:"trigger_seq"`
	State            RunState `json:"state"`
	ResumeAvailable  bool     `json:"resume_available"`
}

type ResumeIntent struct {
	ClientID          string `json:"client_id,omitempty"`
	ExpectedAttemptID string `json:"expected_attempt_id,omitempty"`
	AllowFreshAttempt bool   `json:"allow_fresh_attempt"`
}

type InputPart struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type FixedTokens struct {
	Rules   int `json:"rules"`
	Catalog int `json:"catalog"`
	Tools   int `json:"tools"`
	Skills  int `json:"skills"`
	Total   int `json:"total"`
}

type Bundle struct {
	InstructionFiles map[string][]byte `json:"instruction_files"`
	AppendPrompt     string            `json:"append_prompt"`
	Input            []InputPart       `json:"input"`
	SkillDirs        []string          `json:"skill_dirs"`
	FixedTokens      FixedTokens       `json:"fixed_tokens"`
}

func (b Bundle) MarshalJSON() ([]byte, error) {
	if b.InstructionFiles == nil {
		b.InstructionFiles = map[string][]byte{}
	}
	if b.Input == nil {
		b.Input = []InputPart{}
	}
	if b.SkillDirs == nil {
		b.SkillDirs = []string{}
	}
	type alias Bundle
	return json.Marshal(alias(b))
}

type Snapshot struct {
	ID                 string `json:"id,omitempty"`
	OwnerUserID        string `json:"owner_user_id,omitempty"`
	RunID              string `json:"run_id,omitempty"`
	TriggerMessageID   string `json:"trigger_message_id,omitempty"`
	WorkspaceVersion   string `json:"workspace_version"`
	BotVersion         string `json:"bot_version"`
	InstructionVersion string `json:"instruction_version"`
	FromSeq            int64  `json:"from_seq"`
	ToSeq              int64  `json:"to_seq"`
	Bundle             Bundle `json:"bundle"`
}

type FileEntry struct {
	Path             string    `json:"path"`
	Name             string    `json:"name"`
	Area             string    `json:"area"`
	SHA256           string    `json:"sha256"`
	WorkspaceVersion string    `json:"workspace_version"`
	Size             int64     `json:"size"`
	MTime            time.Time `json:"mtime"`
}

type FileHash struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Workspace struct {
	Version        string `json:"version"`
	OwnerUserID    string `json:"owner_user_id,omitempty"`
	Root           string `json:"-"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

type RequestSpec struct {
	ClientID    string   `json:"client_id,omitempty"`
	OwnerUserID string   `json:"owner_user_id,omitempty"`
	Description string   `json:"description"`
	Reason      string   `json:"reason"`
	SourceRunID string   `json:"source_run_id,omitempty"`
	Paths       []string `json:"paths"`
}

func (r RequestSpec) MarshalJSON() ([]byte, error) {
	if r.Paths == nil {
		r.Paths = []string{}
	}
	type alias RequestSpec
	return json.Marshal(alias(r))
}

type AccessRequest struct {
	ID              string    `json:"id,omitempty"`
	RequesterUserID string    `json:"requester_user_id,omitempty"`
	RequesterName   string    `json:"requester_name"`
	OwnerUserID     string    `json:"owner_user_id,omitempty"`
	OwnerName       string    `json:"owner_name"`
	Description     string    `json:"description"`
	Reason          string    `json:"reason"`
	SourceRunID     string    `json:"source_run_id,omitempty"`
	State           string    `json:"state"`
	DeliveryID      string    `json:"delivery_id,omitempty"`
	Paths           []string  `json:"paths"`
	CreatedAt       time.Time `json:"created_at"`
	ExpiresAt       time.Time `json:"expires_at"`
	Delivery        *Delivery `json:"delivery"`
}

func (a AccessRequest) MarshalJSON() ([]byte, error) {
	if a.Paths == nil {
		a.Paths = []string{}
	}
	type alias AccessRequest
	return json.Marshal(alias(a))
}

type Decision struct {
	ClientID  string   `json:"client_id,omitempty"`
	Mode      string   `json:"mode"`
	Approve   bool     `json:"approve"`
	Selection []string `json:"selection"`
}

func (d Decision) MarshalJSON() ([]byte, error) {
	if d.Selection == nil {
		d.Selection = []string{}
	}
	type alias Decision
	return json.Marshal(alias(d))
}

type Delivery struct {
	ID          string     `json:"id,omitempty"`
	RequestID   string     `json:"request_id,omitempty"`
	FromUserID  string     `json:"from_user_id,omitempty"`
	ToUserID    string     `json:"to_user_id,omitempty"`
	Files       []FileHash `json:"files"`
	PublishedAt *time.Time `json:"published_at"`
}

func (d Delivery) MarshalJSON() ([]byte, error) {
	if d.Files == nil {
		d.Files = []FileHash{}
	}
	type alias Delivery
	return json.Marshal(alias(d))
}

type Receipt struct {
	ID           string          `json:"id,omitempty"`
	ActorKind    string          `json:"actor_kind"`
	ActorUserID  string          `json:"actor_user_id,omitempty"`
	ActorBotID   string          `json:"actor_bot_id,omitempty"`
	TargetUserID string          `json:"target_user_id,omitempty"`
	Action       string          `json:"action"`
	TargetRef    string          `json:"target_ref"`
	TS           time.Time       `json:"ts"`
	DetailJSON   json.RawMessage `json:"detail_json"`
}

type Credential struct {
	ID     string `json:"id,omitempty"`
	UserID string `json:"user_id,omitempty"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Status string `json:"status"`
}

type LoginSession struct {
	ID        string    `json:"id,omitempty"`
	UserID    string    `json:"user_id,omitempty"`
	URL       string    `json:"url"`
	State     string    `json:"state"`
	ExpiresAt time.Time `json:"expires_at"`
}

// EngineEvent 是各引擎轉接器共用的正規化事件。每種事件只序列化
// contracts/engine-events.md 為該事件定義的欄位（見 engine_json.go）。
type EngineEvent struct {
	Type          string          `json:"type"`
	SessionID     string          `json:"session_id,omitempty"`
	Text          string          `json:"text"`
	CallID        string          `json:"call_id,omitempty"`
	Name          string          `json:"name"`
	Category      string          `json:"category"`
	InputSummary  string          `json:"input_summary"`
	OutputSummary string          `json:"output_summary"`
	OutputRef     string          `json:"output_ref"`
	ApprovalID    string          `json:"approval_id,omitempty"`
	Level         string          `json:"level"`
	Status        string          `json:"status"`
	FinalText     string          `json:"final_text"`
	Code          string          `json:"code"`
	Message       string          `json:"message"`
	Input         json.RawMessage `json:"input"`
	Paths         []string        `json:"paths"`
	OK            bool            `json:"ok"`
	Retryable     bool            `json:"retryable"`
	TokensIn      int64           `json:"tokens_in"`
	TokensOut     int64           `json:"tokens_out"`
	CachedIn      int64           `json:"cached_in"`
}

type AttemptEvent struct {
	RunID     string      `json:"run_id,omitempty"`
	AttemptID string      `json:"attempt_id,omitempty"`
	Seq       int64       `json:"seq"`
	Event     EngineEvent `json:"event"`
}

type StreamLine struct {
	Type      string `json:"type"`
	Resource  string `json:"resource"`
	RunID     string `json:"run_id,omitempty"`
	AttemptID string `json:"attempt_id,omitempty"`
	Text      string `json:"text"`
	Seq       int64  `json:"seq"`
}

type Health struct {
	State    string `json:"state"`
	Helper   string `json:"helper"`
	Engine   string `json:"engine"`
	Tailnet  string `json:"tailnet"`
	Sessiond string `json:"sessiond"`
}

// Items 是所有 HTTP 列表回應的固定外層：{"items":[...]}。
type Items[T any] struct {
	Items []T `json:"items"`
}

func (i Items[T]) MarshalJSON() ([]byte, error) {
	if i.Items == nil {
		i.Items = []T{}
	}
	type alias Items[T]
	return json.Marshal(alias(i))
}

// MeResponse 是 GET /me 的固定回應形狀。
type MeResponse struct {
	User             User   `json:"user"`
	Policy           Policy `json:"policy"`
	MinClientVersion string `json:"min_client_version"`
}

// MessageAck 是 POST /rooms/{id}/messages 提交後的固定回應形狀。
type MessageAck struct {
	ID  string `json:"id,omitempty"`
	Seq int64  `json:"seq"`
}

// ErrorResponse 是所有 HTTP 錯誤的固定外層：{"error":Error}。
type ErrorResponse struct {
	Error *Error `json:"error"`
}
