package bus

import "sort"

// Registry 是 events.md 完整目錄的 Go 登記表；key 是事件型別。
var Registry = map[EventType]Registration{
	UserCreated:             {Type: UserCreated, Publisher: "identity", Subscribers: []string{"files", "bots"}, Fields: []string{"user_id", "unix_user"}, Payload: UserCreatedEvent{}},
	UserDisabled:            {Type: UserDisabled, Publisher: "identity", Subscribers: []string{"orchestrator", "browser"}, Fields: []string{"user_id"}, Payload: UserDisabledEvent{}},
	DevicePaired:            {Type: DevicePaired, Publisher: "identity", Subscribers: []string{"gateway", "notify"}, Fields: []string{"user_id", "device_id"}, Payload: DevicePairedEvent{}},
	DeviceRevoked:           {Type: DeviceRevoked, Publisher: "identity", Subscribers: []string{"gateway", "notify"}, Fields: []string{"user_id", "device_id"}, Payload: DeviceRevokedEvent{}},
	BotCreated:              {Type: BotCreated, Publisher: "bots", Subscribers: []string{"gateway"}, Fields: []string{"bot_id", "owner_id"}, Payload: BotCreatedEvent{}},
	BotUpdated:              {Type: BotUpdated, Publisher: "bots", Subscribers: []string{"gateway"}, Fields: []string{"bot_id", "owner_id"}, Payload: BotUpdatedEvent{}},
	BotArchived:             {Type: BotArchived, Publisher: "bots", Subscribers: []string{"gateway"}, Fields: []string{"bot_id", "owner_id"}, Payload: BotArchivedEvent{}},
	RoomCreated:             {Type: RoomCreated, Publisher: "messaging", Subscribers: []string{"gateway"}, Fields: []string{"room_id"}, Payload: RoomCreatedEvent{}},
	RoomUpdated:             {Type: RoomUpdated, Publisher: "messaging", Subscribers: []string{"gateway"}, Fields: []string{"room_id"}, Payload: RoomUpdatedEvent{}},
	MessageCreated:          {Type: MessageCreated, Publisher: "messaging", Subscribers: []string{"orchestrator", "gateway", "notify"}, Fields: []string{"room_id", "message_id", "author", "mentions", "chain_id"}, Payload: MessageCreatedEvent{}},
	MessageUpdated:          {Type: MessageUpdated, Publisher: "messaging", Subscribers: []string{"gateway"}, Fields: []string{"room_id", "message_id"}, Payload: MessageUpdatedEvent{}},
	RunStateChanged:         {Type: RunStateChanged, Publisher: "orchestrator", Subscribers: []string{"gateway", "notify", "identity", "sandbox"}, Fields: []string{"run_id", "bot_id", "room_id", "from", "to", "error_code"}, Payload: RunStateChangedEvent{}},
	RunEvent:                {Type: RunEvent, Publisher: "orchestrator", Subscribers: []string{"gateway"}, Fields: []string{"run_id", "engine_event"}, Payload: RunEventEvent{}},
	TaskCreated:             {Type: TaskCreated, Publisher: "orchestrator", Subscribers: []string{"gateway"}, Fields: []string{"task_id", "parent_run_id", "assignee_bot_id"}, Payload: TaskCreatedEvent{}},
	TaskCompleted:           {Type: TaskCompleted, Publisher: "orchestrator", Subscribers: []string{"orchestrator", "gateway", "notify"}, Fields: []string{"task_id", "parent_run_id", "assignee_bot_id", "result_message_id"}, Payload: TaskCompletedEvent{}},
	ChainHalted:             {Type: ChainHalted, Publisher: "orchestrator", Subscribers: []string{"gateway", "notify"}, Fields: []string{"chain_id", "reason"}, Payload: ChainHaltedEvent{}},
	ApprovalRequested:       {Type: ApprovalRequested, Publisher: "policy", Subscribers: []string{"orchestrator", "notify", "gateway"}, Fields: []string{"approval_id", "run_id", "risk", "summary"}, Payload: ApprovalRequestedEvent{}},
	ApprovalResolved:        {Type: ApprovalResolved, Publisher: "policy", Subscribers: []string{"orchestrator", "notify", "gateway"}, Fields: []string{"approval_id", "run_id", "outcome"}, Payload: ApprovalResolvedEvent{}},
	ApprovalExpired:         {Type: ApprovalExpired, Publisher: "policy", Subscribers: []string{"orchestrator", "notify", "gateway"}, Fields: []string{"approval_id", "run_id"}, Payload: ApprovalExpiredEvent{}},
	AccessRequested:         {Type: AccessRequested, Publisher: "sharing", Subscribers: []string{"notify", "gateway"}, Fields: []string{"request_id", "requester", "owner"}, Payload: AccessRequestedEvent{}},
	AccessResolved:          {Type: AccessResolved, Publisher: "sharing", Subscribers: []string{"orchestrator", "notify", "gateway"}, Fields: []string{"request_id", "outcome", "delivery_id"}, Payload: AccessResolvedEvent{}},
	GrantRevoked:            {Type: GrantRevoked, Publisher: "sharing", Subscribers: []string{"gateway"}, Fields: []string{"grant_id"}, Payload: GrantRevokedEvent{}},
	GuestAnswered:           {Type: GuestAnswered, Publisher: "sharing", Subscribers: []string{"gateway"}, Fields: []string{"owner_id", "asker_id", "room_id"}, Payload: GuestAnsweredEvent{}},
	FileDelivered:           {Type: FileDelivered, Publisher: "files", Subscribers: []string{"gateway"}, Fields: []string{"to_user", "from_user", "path"}, Payload: FileDeliveredEvent{}},
	CredentialAdded:         {Type: CredentialAdded, Publisher: "credentials", Subscribers: []string{"gateway"}, Fields: []string{"credential_id", "owner", "status"}, Payload: CredentialAddedEvent{}},
	CredentialRemoved:       {Type: CredentialRemoved, Publisher: "credentials", Subscribers: []string{"gateway"}, Fields: []string{"credential_id", "owner", "status"}, Payload: CredentialRemovedEvent{}},
	PolicyChanged:           {Type: PolicyChanged, Publisher: "governance", Subscribers: []string{"orchestrator", "gateway"}, Fields: []string{"scope", "user_id"}, Payload: PolicyChangedEvent{}},
	BudgetThreshold:         {Type: BudgetThreshold, Publisher: "governance", Subscribers: []string{"notify", "gateway"}, Fields: []string{"user_id", "level", "spent", "budget"}, Payload: BudgetThresholdEvent{}},
	ConnectorChanged:        {Type: ConnectorChanged, Publisher: "connectors", Subscribers: []string{"gateway"}, Fields: []string{"user_id", "provider"}, Payload: ConnectorChangedEvent{}},
	SandboxOpened:           {Type: SandboxOpened, Publisher: "sandbox", Subscribers: []string{"gateway"}, Fields: []string{"sandbox_id", "run_id"}, Payload: SandboxOpenedEvent{}},
	SandboxApplied:          {Type: SandboxApplied, Publisher: "sandbox", Subscribers: []string{"gateway"}, Fields: []string{"sandbox_id", "run_id"}, Payload: SandboxAppliedEvent{}},
	SandboxClosed:           {Type: SandboxClosed, Publisher: "sandbox", Subscribers: []string{"gateway"}, Fields: []string{"sandbox_id", "run_id"}, Payload: SandboxClosedEvent{}},
	ScheduleFired:           {Type: ScheduleFired, Publisher: "scheduler", Subscribers: []string{"orchestrator"}, Fields: []string{"schedule_id", "bot_id", "room_id", "prompt", "late"}, Payload: ScheduleFiredEvent{}},
	ScheduleCreated:         {Type: ScheduleCreated, Publisher: "scheduler", Subscribers: []string{"notify", "gateway"}, Fields: []string{"schedule_id", "needs_approval"}, Payload: ScheduleCreatedEvent{}},
	AuditAppended:           {Type: AuditAppended, Publisher: "audit", Subscribers: []string{"gateway", "notify"}, Fields: []string{"entry_id", "actor", "target_user_id", "action"}, Payload: AuditAppendedEvent{}},
	BrowserHandoffDone:      {Type: BrowserHandoffDone, Publisher: "browser", Subscribers: []string{"orchestrator", "gateway"}, Fields: []string{"handoff_id", "run_id"}, Payload: BrowserHandoffDoneEvent{}},
	BrowserHandoffNeeded:    {Type: BrowserHandoffNeeded, Publisher: "browser", Subscribers: []string{"notify", "gateway"}, Fields: []string{"handoff_id", "user_id", "run_id", "url"}, Payload: BrowserHandoffNeededEvent{}},
	BrowserInstanceStopped:  {Type: BrowserInstanceStopped, Publisher: "browser", Subscribers: []string{"control"}, Fields: []string{"user_id"}, Payload: BrowserInstanceStoppedEvent{}},
	BrowserInstanceStarted:  {Type: BrowserInstanceStarted, Publisher: "browser", Subscribers: []string{"control"}, Fields: []string{"user_id"}, Payload: BrowserInstanceStartedEvent{}},
	CredentialStatusChanged: {Type: CredentialStatusChanged, Publisher: "credentials", Subscribers: []string{"notify", "gateway"}, Fields: []string{"credential_id", "owner", "status"}, Payload: CredentialStatusChangedEvent{}},
	FileVisibilityChanged:   {Type: FileVisibilityChanged, Publisher: "files", Subscribers: []string{"gateway"}, Fields: []string{"user_id", "path", "area"}, Payload: FileVisibilityChangedEvent{}},
}

// activeSubscriptions 是目前已核准的階段啟用配對；完整平台目錄仍在 Registry，
// 但未到達該階段的訂閱者不算啟用。
var activeSubscriptions = map[string][]Subscription{
	"M1": {
		{Module: "files", Type: UserCreated},
		{Module: "bots", Type: UserCreated},
		{Module: "orchestrator", Type: UserDisabled},
		{Module: "gateway", Type: DevicePaired},
		{Module: "gateway", Type: DeviceRevoked},
		{Module: "gateway", Type: BotCreated},
		{Module: "gateway", Type: RoomCreated},
		{Module: "gateway", Type: RoomUpdated},
		{Module: "orchestrator", Type: MessageCreated},
		{Module: "gateway", Type: MessageCreated},
		{Module: "gateway", Type: RunStateChanged},
		{Module: "gateway", Type: RunEvent},
		{Module: "gateway", Type: FileDelivered},
		{Module: "gateway", Type: AccessRequested},
		{Module: "gateway", Type: AccessResolved},
		{Module: "gateway", Type: CredentialAdded},
		{Module: "gateway", Type: CredentialStatusChanged},
		{Module: "orchestrator", Type: PolicyChanged},
		{Module: "gateway", Type: PolicyChanged},
		{Module: "gateway", Type: AuditAppended},
	},
}

// ActiveSubscriptions 回傳指定階段的實際 (模組, 事件) 配對，順序固定便於比對。
func ActiveSubscriptions(stage string) []Subscription {
	active := activeSubscriptions[stage]
	result := make([]Subscription, len(active))
	copy(result, active)
	sort.Slice(result, func(i, j int) bool {
		if result[i].Type == result[j].Type {
			return result[i].Module < result[j].Module
		}
		return result[i].Type < result[j].Type
	})
	return result
}

// activePublishers 是各階段允許的發出模組；與完整 Registry 分開保存。
var activePublishers = map[string]map[EventType]string{
	"M1": {
		UserCreated: "identity", UserDisabled: "identity",
		DevicePaired: "identity", DeviceRevoked: "identity",
		BotCreated:  "bots",
		RoomCreated: "messaging", RoomUpdated: "messaging", MessageCreated: "messaging",
		RunStateChanged: "orchestrator", RunEvent: "orchestrator",
		FileDelivered:   "files",
		AccessRequested: "sharing", AccessResolved: "sharing",
		CredentialAdded: "credentials", CredentialStatusChanged: "credentials",
		PolicyChanged: "governance",
		AuditAppended: "audit",
	},
}
