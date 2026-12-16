package engine

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema/*.sql
var schemaFS embed.FS

const (
	engineClaudeCode    = "claude-code"
	credentialClaudeSub = "claude_sub"
	sourceOwnClaudeSub  = "own_claude_sub"
	modelPrefixClaude   = "claude-"

	defaultStallAfter = 5 * time.Minute
	defaultStopGrace  = 30 * time.Second
	dbTimeout         = 5 * time.Second
)

// Credentials 提供引擎規劃與啟動所需的憑證能力。
type Credentials interface {
	Available(ctx context.Context, userID string) ([]protocol.Credential, error)
	ResolveForRun(ctx context.Context, ownerID, runID, credentialID string) (vault.Secret, error)
	MarkExpired(ctx context.Context, ownerID, credentialID string) error
}

// Policies 提供成員目前生效的政策。
type Policies interface {
	Effective(ctx context.Context, userID string) (protocol.Policy, error)
}

// WorkerIdentities 提供成員的 worker 身分（含家目錄）。
// 由使用方在組裝時注入，engine 不自行拼接家目錄或 socket 路徑。
type WorkerIdentities interface {
	WorkerIdentity(ctx context.Context, userID string) (host.WorkerIdentity, error)
}

// Workspaces 由 files 提供資料庫內可信的版本雜湊。
type Workspaces interface {
	Workspace(context.Context, string, string) (protocol.Workspace, error)
}

// Options 注入可信工作區並調整監管行為；時間零值使用正式預設。
type Options struct {
	// Workspaces 必須由 files 提供。
	Workspaces Workspaces
	// StallAfter 是沒有事件多久後視為卡住；零值使用 5 分鐘。
	StallAfter time.Duration
	// StopGrace 是要求停止程序後等待回收的期限；零值使用 30 秒。
	StopGrace time.Duration
	// Now 是時鐘來源；nil 使用 time.Now。
	Now func() time.Time
}

// EnginePlan 是 Plan 選定的引擎、模型、憑證與來源。
type EnginePlan struct {
	Engine       string
	Model        string
	CredentialID string
	Source       string
}

// RunSpec 是一次引擎嘗試的啟動輸入。
type RunSpec struct {
	Owner     protocol.User
	Bot       protocol.Bot
	RoomID    string
	RunID     string
	AttemptID string
	Snapshot  protocol.Snapshot
	Plan      EnginePlan
	ResumeRef string
}

// Result 是引擎嘗試結束後的結果摘要。
type Result struct {
	Status    string
	FinalText string
	SessionID string
}

// Run 是執行中的一次引擎嘗試。
type Run interface {
	Events() <-chan protocol.AttemptEvent
	Interrupt() error
	Wait() (Result, error)
}

// Service 是 engine 模組的用例入口。
type Service struct {
	db         *store.DB
	creds      Credentials
	policy     Policies
	workers    host.Workers
	identities WorkerIdentities
	workspaces Workspaces
	stallAfter time.Duration
	stopGrace  time.Duration
	now        func() time.Time
}

// New 建立 engine 服務。
func New(db *store.DB, creds Credentials, policy Policies, workers host.Workers, identities WorkerIdentities, opts Options) *Service {
	stallAfter := opts.StallAfter
	if stallAfter <= 0 {
		stallAfter = defaultStallAfter
	}
	stopGrace := opts.StopGrace
	if stopGrace <= 0 {
		stopGrace = defaultStopGrace
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		db:         db,
		creds:      creds,
		policy:     policy,
		workers:    workers,
		identities: identities,
		workspaces: opts.Workspaces,
		stallAfter: stallAfter,
		stopGrace:  stopGrace,
		now:        now,
	}
}

// Migrations 回傳 engine 模組自己的 migration set。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "engine", Layer: 5, FS: schemaFS}
}

// Plan 依政策與本人可用的憑證選擇引擎；不可用時回 no_engine_available。
func (s *Service) Plan(ctx context.Context, bot protocol.Bot, user protocol.User) (EnginePlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.creds == nil || s.policy == nil {
		return EnginePlan{}, errors.New("engine: 服務未完整初始化")
	}
	if user.ID == "" {
		return EnginePlan{}, noEngine("missing_user", "缺少成員身分，請重新登入後再試。")
	}
	if user.State != "" && user.State != "active" {
		return EnginePlan{}, noEngine("user_inactive", "成員帳號尚未啟用或已停用，請找管理員確認成員狀態。")
	}
	if bot.OwnerID != "" && bot.OwnerID != user.ID {
		return EnginePlan{}, noEngine("bot_owner_mismatch", "這個 bot 不屬於目前成員，請使用自己的 bot。")
	}
	engineName, ok := normalizeEnginePref(bot.EnginePref)
	if !ok {
		return EnginePlan{}, noEngine("engine_unsupported", "M1 只支援 Claude Code 引擎；請把 bot 的引擎偏好設為 claude-code，或找管理員確認。")
	}
	source, ok := normalizeCredentialSource(bot.CredentialPref)
	if !ok {
		return EnginePlan{}, noEngine("credential_unsupported", "M1 只支援本人的 Claude 訂閱；請把 bot 的憑證偏好設為 claude-sub，或找管理員確認。")
	}
	model := strings.TrimSpace(bot.Model)
	if model == "" {
		return EnginePlan{}, noEngine("model_missing", "bot 尚未設定模型，請在 bot 設定選擇 Claude 模型。")
	}
	if !strings.HasPrefix(strings.ToLower(model), modelPrefixClaude) {
		return EnginePlan{}, noEngine("model_unsupported", "M1 只支援 Claude 模型，請改用 claude- 開頭的模型。")
	}

	policy, err := s.policy.Effective(ctx, user.ID)
	if err != nil {
		return EnginePlan{}, fmt.Errorf("engine: 讀取成員政策: %w", err)
	}
	if !containsString(policy.AllowedSources, source) {
		return EnginePlan{}, noEngine("source_not_allowed", "目前政策不允許使用本人的 Claude 訂閱，請找管理員調整 allowed_sources。")
	}
	if !modelAllowed(policy.AllowedModels, model) {
		return EnginePlan{}, noEngine("model_not_allowed", "目前政策不允許這個模型，請改用允許的 Claude 模型，或找管理員調整 allowed_models。")
	}

	available, err := s.creds.Available(ctx, user.ID)
	if err != nil {
		return EnginePlan{}, fmt.Errorf("engine: 查詢成員憑證: %w", err)
	}
	credentialID := ""
	for _, credential := range available {
		if credential.Kind != credentialClaudeSub || credential.Status != "active" {
			continue
		}
		if credential.UserID != "" && credential.UserID != user.ID {
			continue
		}
		credentialID = credential.ID
		break
	}
	if credentialID == "" {
		return EnginePlan{}, noEngine("credential_missing", "尚未登入本人的 Claude 訂閱，請由本人在「憑證」頁完成 Claude 訂閱登入；若無法登入請找管理員協助。")
	}
	return EnginePlan{Engine: engineName, Model: model, CredentialID: credentialID, Source: source}, nil
}

// Start 以成員自己的 worker 啟動一次引擎嘗試；失敗時不退回 coordinator 執行。
func (s *Service) Start(ctx context.Context, spec RunSpec) (Run, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.db == nil || s.creds == nil || s.policy == nil || s.workers == nil || s.identities == nil {
		return nil, errors.New("engine: 服務未完整初始化")
	}
	if spec.Owner.ID == "" || spec.Owner.UnixUser == "" || spec.Owner.UnixUID == 0 {
		return nil, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
	}
	if spec.Owner.State != "active" {
		return nil, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	}
	plan, err := validateRunPlan(spec.Plan)
	if err != nil {
		return nil, err
	}
	if spec.RunID == "" || spec.AttemptID == "" {
		return nil, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_attempt_reference"}
	}
	identity, err := s.resolveWorkerIdentity(ctx, spec.Owner)
	if err != nil {
		return nil, err
	}
	if s.workspaces == nil {
		return nil, errors.New("engine: 缺少可信工作區提供者")
	}
	workspace, err := s.workspaces.Workspace(ctx, spec.Owner.ID, spec.Snapshot.WorkspaceVersion)
	if err != nil {
		return nil, fmt.Errorf("engine: 讀取可信工作區: %w", err)
	}
	if workspace.OwnerUserID != spec.Owner.ID || workspace.Version != spec.Snapshot.WorkspaceVersion || len(workspace.ManifestSHA256) != 64 {
		return nil, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.workspace_integrity"}
	}
	policy, err := s.policy.Effective(ctx, spec.Owner.ID)
	if err != nil {
		return nil, fmt.Errorf("engine: 讀取成員政策: %w", err)
	}
	secret, err := s.creds.ResolveForRun(ctx, spec.Owner.ID, spec.RunID, plan.CredentialID)
	if err != nil {
		return nil, fmt.Errorf("engine: 取得執行憑證: %w", err)
	}
	if secret == nil {
		return nil, errors.New("engine: 取得執行憑證: 機密為空")
	}
	defer secret.Zero()

	var token []byte
	if err := secret.Use(func(plaintext []byte) error {
		token = append([]byte(nil), plaintext...)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("engine: 讀取執行憑證: %w", err)
	}
	defer zeroBytes(token)

	spawnSpec := host.SpawnSpec{
		Member:           identity,
		RunID:            spec.RunID,
		AttemptID:        spec.AttemptID,
		InputSnapshotID:  spec.Snapshot.ID,
		WorkspaceVersion: spec.Snapshot.WorkspaceVersion,
		ManifestSHA256:   workspace.ManifestSHA256,
		Bundle:           spec.Snapshot.Bundle,
		ResumeRef:        spec.ResumeRef,
		Model:            plan.Model,
		Token:            token,
	}
	proc, err := s.workers.Spawn(ctx, spawnSpec)
	zeroBytes(token)
	if err != nil {
		return nil, fmt.Errorf("engine: 啟動成員 worker 的引擎: %w", err)
	}
	if proc == nil {
		return nil, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	}
	run := newRun(s, spec, plan, policy.RunLimits, proc, context.WithoutCancel(ctx))
	go run.supervise()
	return run, nil
}

// EnsureStopped 請成員 worker 確認指定 attempt 的程序已收完；不假設程序已停止。
func (s *Service) EnsureStopped(ctx context.Context, owner protocol.User, runID, attemptID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.workers == nil || s.identities == nil {
		return errors.New("engine: 服務未完整初始化")
	}
	if owner.ID == "" || owner.UnixUser == "" || owner.UnixUID == 0 {
		return &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
	}
	if runID == "" || attemptID == "" {
		return &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_attempt_reference"}
	}
	identity, err := s.resolveWorkerIdentity(ctx, owner)
	if err != nil {
		return err
	}
	if _, err := s.workers.Status(ctx, identity); err != nil {
		return workerUnavailable(err)
	}
	if err := s.workers.StopAttempt(ctx, identity, runID, attemptID); err != nil {
		return workerUnavailable(err)
	}
	status, err := s.workers.Status(ctx, identity)
	if err != nil {
		return workerUnavailable(err)
	}
	for _, active := range status.ActiveAttemptIDs {
		if active == attemptID {
			return &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_stop_unconfirmed"}
		}
	}
	return nil
}

func workerUnavailable(err error) error {
	var protoErr *protocol.Error
	if errors.As(err, &protoErr) && protoErr != nil {
		return protoErr
	}
	return &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
}

// Checkpoint 只回傳精確綁定 owner、run、snapshot 與 workspace_version 的已確認 session。
func (s *Service) Checkpoint(ctx context.Context, ownerID, runID, snapshotID, workspaceVersion string) (string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.db == nil {
		return "", false, errors.New("engine: 服務未完整初始化")
	}
	if ownerID == "" || runID == "" || snapshotID == "" || workspaceVersion == "" {
		return "", false, nil
	}
	var sessionID string
	err := s.db.Read(ctx).QueryRowContext(ctx, `
		SELECT session_id FROM engine_checkpoints
		WHERE owner_user_id = ? AND run_id = ? AND snapshot_id = ? AND workspace_version = ? AND confirmed = 1
		ORDER BY rowid DESC LIMIT 1`,
		ownerID, runID, snapshotID, workspaceVersion,
	).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("engine: 查詢 checkpoint: %w", err)
	}
	if sessionID == "" {
		return "", false, nil
	}
	return sessionID, true, nil
}

func validateRunPlan(plan EnginePlan) (EnginePlan, error) {
	engineName, ok := normalizePlanEngine(plan.Engine)
	if !ok {
		return EnginePlan{}, noEngine("engine_unsupported", "M1 只支援 Claude Code 引擎。")
	}
	source, ok := normalizeCredentialSource(plan.Source)
	if !ok {
		return EnginePlan{}, noEngine("credential_unsupported", "M1 只支援本人的 Claude 訂閱。")
	}
	model := strings.TrimSpace(plan.Model)
	if model == "" {
		return EnginePlan{}, noEngine("model_missing", "尚未選定模型。")
	}
	if !strings.HasPrefix(strings.ToLower(model), modelPrefixClaude) {
		return EnginePlan{}, noEngine("model_unsupported", "M1 只支援 Claude 模型。")
	}
	if plan.CredentialID == "" {
		return EnginePlan{}, noEngine("credential_missing", "尚未選定執行憑證。")
	}
	plan.Engine = engineName
	plan.Model = model
	plan.Source = source
	return plan, nil
}

func normalizeEnginePref(pref string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "", engineClaudeCode, "claude", "claude_code":
		return engineClaudeCode, true
	default:
		return "", false
	}
}

func normalizePlanEngine(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case engineClaudeCode, "claude", "claude_code":
		return engineClaudeCode, true
	default:
		return "", false
	}
}

func normalizeCredentialSource(pref string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "", "claude-sub", credentialClaudeSub, sourceOwnClaudeSub:
		return sourceOwnClaudeSub, true
	default:
		return "", false
	}
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if strings.TrimSpace(item) == want {
			return true
		}
	}
	return false
}

func modelAllowed(patterns []string, model string) bool {
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if matched, err := path.Match(pattern, model); err == nil && matched {
			return true
		}
	}
	return false
}

func noEngine(reason, message string) *protocol.Error {
	return &protocol.Error{
		Code:       "no_engine_available",
		MessageKey: "errors.no_engine_available",
		Detail: map[string]string{
			"reason":  reason,
			"message": message,
		},
	}
}

func (s *Service) resolveWorkerIdentity(ctx context.Context, owner protocol.User) (host.WorkerIdentity, error) {
	if owner.ID == "" || owner.UnixUser == "" || owner.UnixUID == 0 {
		return host.WorkerIdentity{}, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
	}
	identity, err := s.identities.WorkerIdentity(ctx, owner.ID)
	if err != nil {
		var protoErr *protocol.Error
		if errors.As(err, &protoErr) && protoErr != nil {
			return host.WorkerIdentity{}, protoErr
		}
		return host.WorkerIdentity{}, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
	}
	if identity.UserID != owner.ID || identity.Name != owner.UnixUser || identity.Home == "" ||
		!filepath.IsAbs(identity.Home) || identity.UID == 0 || identity.UID != owner.UnixUID {
		return host.WorkerIdentity{}, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
	}
	return identity, nil
}

func zeroBytes(data []byte) {
	for i := range data {
		data[i] = 0
	}
}
