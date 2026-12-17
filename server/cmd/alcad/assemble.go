package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/internal/domain/contextpack"
	"github.com/ihsieh31/alca-bots/server/internal/domain/credentials"
	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/internal/domain/policy"
	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/internal/edge/control"
	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/audit"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// Dependencies 是 coordinator 需要的外部能力；Engine 為 nil 時使用真 engine。
type Dependencies struct {
	Accounts host.Accounts
	Workers  host.Workers
	Logins   host.Logins
	Keys     vault.KeySource
	FS       host.FS
	Engine   orchestrator.Engine
	Static   fs.FS
}

// App 持有 coordinator 的所有元件與 listener。
type App struct {
	cfg           Config
	approvalAudit *approvalAudit

	db              *store.DB
	events          *bus.Bus
	gateway         *gateway.Gateway
	control         *control.Server
	controlListener *net.UnixListener
	scheduler       *orchestrator.Scheduler

	lifecycle         *orchestrator.Lifecycle
	directory         *identity.Directory
	library           *files.Library
	botFiles          *bots.Service
	sharing           *sharing.Decisions
	sharingRecovery   *sharing.Recovery
	credentialService *credentials.Service

	httpServer   *http.Server
	httpListener net.Listener

	serveCtx    context.Context
	cancelServe context.CancelFunc

	closeOnce sync.Once
	closeErr  error
}

// Assemble 組裝 coordinator，建立 SQLite、訂閱、恢復狀態與本機 listener。
func Assemble(ctx context.Context, cfg Config, deps Dependencies) (*App, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	if deps.Accounts == nil || deps.Workers == nil || deps.Logins == nil || deps.Keys == nil || deps.FS == nil {
		return nil, errors.New("alcad: 缺少必要的外部能力")
	}
	if deps.Static == nil {
		return nil, errors.New("alcad: 缺少靜態網頁；請先執行 embed-web.sh")
	}

	app := &App{cfg: cfg}
	dbPath := filepath.Join(cfg.DataDir, "db", "alca.sqlite")
	db, err := store.Open(dbPath, store.Options{})
	if err != nil {
		return nil, fmt.Errorf("alcad: 開啟資料庫: %w", err)
	}
	app.db = db
	sets := migrationSets()
	if cfg.GroupPreview {
		sets = append(sets, orchestrator.CollaborationMigrations())
	}
	if cfg.BudgetAdminPreview {
		sets = append(sets, governance.BudgetMigrations(), governance.PriceMigrations())
	}
	if cfg.EnableFileGrants {
		sets = append(sets, sharing.MigrationsGrants())
	}
	if cfg.EnableActionApprovals {
		sets = append(sets, policy.Migrations())
	}
	if err := db.Migrate(ctx, sets); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: 執行遷移: %w", err)
	}

	secrets, err := vault.New(filepath.Join(cfg.DataDir, "vault"), deps.Keys)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: 開啟 vault: %w", err)
	}
	app.events = bus.New()
	auditPub := &auditEventPublisher{events: app.events.For("audit")}
	auditLog := audit.New(db, auditPub)
	identityEvents := app.events.For("identity")

	// identity 取得 botService 以便建立帳號時同步準備主 bot；library 稍後注入 botService。
	botService := bots.New(db, directoryPlaceholder{}, nil, app.events.For("bots"))
	directory := identity.NewDirectory(db, deps.Accounts, identityEvents, botService)
	sessions := identity.NewSessions(db, directory, identityEvents)

	// files.Authorizer 與 sharing.SourceRuns 在建構時互相依賴；以延後綁定的窄轉接器打破循環。
	authorizer := &sharingAuthorizer{}
	lifecycleRuns := &sourceRuns{}
	library := files.NewLibrary(db, directory, deps.FS, cfg.DataDir, authorizer)
	deliveries := files.NewDeliveries(db, library, deps.FS, deps.Accounts, app.events.For("files"))
	credentialsIdentities := &workerIdentities{users: directory, dataDir: cfg.DataDir}
	credentialService := credentials.New(db, directory, secrets, deps.Logins, credentialsIdentities, app.events.For("credentials"))
	botService.SetFiles(library)
	botService.SetUsers(directory)
	governanceService := governance.New(db, app.events.For("governance"))

	messagingService := messaging.New(db, botService, library, app.events.For("messaging"))
	if !cfg.GroupPreview {
		containsGroups, err := messagingService.ContainsGroupRooms(ctx)
		if err != nil || containsGroups {
			_ = db.Close()
			if err != nil {
				return nil, err
			}
			return nil, errors.New("alcad: 此資料庫含預覽群組；請用 group_preview 啟動或選用另一個資料目錄")
		}
	}
	sharingRequests := sharing.NewRequests(db, directory, lifecycleRuns, app.events.For("sharing"))
	sharingDecisions := sharing.NewDecisions(db, sharingRequests, deliveries, app.events.For("sharing"))
	sharingRecovery := sharing.NewRecovery(db, sharingRequests, deliveries, auditLog, app.events.For("sharing"))
	authorizer.set(sharingRequests)
	app.library = library
	app.botFiles = botService
	app.sharing = sharingDecisions
	app.directory = directory
	app.sharingRecovery = sharingRecovery
	app.credentialService = credentialService

	// files 的 user.created 訂閱在 SubscribeCreated，不放在 NewLibrary 簽名。
	if err := library.SubscribeCreated(app.events.For("files")); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: files 訂閱: %w", err)
	}
	if err := botService.SubscribeCreated(app.events.For("bots")); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: bots 訂閱: %w", err)
	}

	contextLibrary := &contextpackLibrary{Library: library}
	contextBuilder := &workspaceContextBuilder{
		builder:  contextpack.New(botService, messagingService, contextLibrary, governanceService, emptyToolCatalog{}, ""),
		messages: messagingService,
	}
	var engineService orchestrator.Engine = deps.Engine
	if engineService == nil {
		engineService = engine.New(db, credentialService, governanceService, deps.Workers, credentialsIdentities, engine.Options{Workspaces: library})
	}
	repository := orchestrator.NewRepository(db)
	var schedulerMessages orchestrator.Messages = messagingService
	var httpMessages gateway.ChatMessages = messagingService
	var preview *groupPreview
	if cfg.GroupPreview {
		preview = newGroupPreview(messagingService, botService, repository)
		schedulerMessages, httpMessages = preview, preview
	}
	lifecycle := orchestrator.NewLifecycle(repository, directory, botService, schedulerMessages, contextBuilder, engineService, governanceService, app.events.For("orchestrator"))
	lifecycleRuns.set(lifecycle)
	app.lifecycle = lifecycle
	opts := orchestrator.SchedulerOptions{GlobalLimit: cfg.GlobalLimit}
	var runner orchestrator.Runner = lifecycle
	if preview != nil {
		opts.GroupTrigger = preview.groupTrigger
		opts.TaskTick = preview.taskTick
		preview.lifecycle = lifecycle
		runner = groupPreviewRunner{preview: preview, lifecycle: lifecycle, users: directory}
	}
	app.scheduler = orchestrator.NewScheduler(repository, schedulerMessages, directory, governanceService, runner, app.events.For("orchestrator"), opts)

	handler := gateway.New(sessions, app.events.For("gateway"), gateway.Options{PublicOrigin: cfg.PublicOrigin, Static: deps.Static})
	if err := gateway.RegisterIdentity(handler, directory, sessions, credentialService, governanceService); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: 註冊 identity 路由: %w", err)
	}
	if cfg.BudgetAdminPreview {
		if err := gateway.RegisterDraftRates(handler, governance.NewPriceCatalog(db)); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 註冊預估費率路由: %w", err)
		}
		if err := gateway.RegisterBudgetAdministration(handler, governance.NewBudgetLedger(db)); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 註冊預算預覽路由: %w", err)
		}
	}
	// 直接注入 *files.Library：CreateRoom 省略版本時以型別斷言呼叫 FreezeWorkspace。
	if err := gateway.RegisterChat(handler, httpMessages, lifecycle, botService); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: 註冊 chat 路由: %w", err)
	}
	if preview != nil {
		if err := gateway.RegisterGroupPreview(handler, preview.groups, preview.registry); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 註冊群組預覽路由: %w", err)
		}
		if err := gateway.RegisterTaskPreview(handler, preview); err != nil {
			_ = db.Close()
			return nil, err
		}

	}
	if err := gateway.RegisterSharing(handler, library, sharingRequests, sharingDecisions); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: 註冊 sharing 路由: %w", err)
	}
	if cfg.EnableFileGrants {
		if err := gateway.RegisterFileGrants(handler, sharingRequests, library); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 註冊檔案授權路由: %w", err)
		}
	}
	if cfg.EnableActionApprovals {
		approvals := policy.NewApprovals(db, lifecycle)
		if err := gateway.RegisterApprovals(handler, approvals); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("alcad: approval routes: %w", err)
		}
		app.approvalAudit = &approvalAudit{source: approvals, audit: auditLog}
	}
	app.gateway = handler
	app.control = control.New(directory, sessions, app, cfg.AdminGID)

	testListener := cfg.Listen == "127.0.0.1:0" || cfg.Listen == "[::1]:0"
	if !testListener {
		httpListener, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 監聽 gateway: %w", err)
		}
		app.httpListener = httpListener
	}
	staticFS, err := fs.Sub(deps.Static, ".")
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("alcad: 讀取靜態網頁: %w", err)
	}
	app.httpServer = &http.Server{
		Handler:           &staticFirstHandler{gateway: handler.Handler(), files: http.FileServerFS(staticFS)},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	if !testListener {
		controlPath := filepath.Join(cfg.DataDir, "run", "control.sock")
		if err := os.MkdirAll(filepath.Dir(controlPath), 0o700); err != nil {
			if app.httpListener != nil {
				_ = app.httpListener.Close()
			}
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 建立 control socket 目錄: %w", err)
		}
		if err := os.Remove(controlPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			if app.httpListener != nil {
				_ = app.httpListener.Close()
			}
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 移除舊 control socket: %w", err)
		}
		controlListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: controlPath, Net: "unix"})
		if err != nil {
			if app.httpListener != nil {
				_ = app.httpListener.Close()
			}
			_ = db.Close()
			return nil, fmt.Errorf("alcad: 監聽 control socket: %w", err)
		}
		app.controlListener = controlListener
	}

	if err := app.recover(ctx); err != nil {
		if app.controlListener != nil {
			_ = app.controlListener.Close()
		}
		if app.httpListener != nil {
			_ = app.httpListener.Close()
		}
		_ = db.Close()
		return nil, err
	}
	return app, nil
}

func migrationSets() []store.MigrationSet {
	return []store.MigrationSet{
		auditMigration(),
		identity.Migrations(), identity.MigrationsSessions(),
		governance.Migrations(), files.Migrations(), files.MigrationsDelivery(),
		credentials.Migrations(), bots.Migrations(), messaging.Migrations(),
		sharing.Migrations(), engine.Migrations(),
		orchestrator.Migrations(),
	}
}

func auditMigration() store.MigrationSet {
	return store.MigrationSet{Module: "audit", Layer: 1, FS: audit.Schema()}
}

// Handler 回傳 gateway 的 HTTP handler，供同 package 的端到端測試直接呼叫。
func (a *App) Handler() http.Handler {
	return a.gateway.Handler()
}

// staticFirstHandler 讓嵌入的 dist 接管非 API 路徑，API 仍交給 gateway。
type staticFirstHandler struct {
	gateway http.Handler
	files   http.Handler
}

func (h *staticFirstHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" || (!strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/health")) {
		h.files.ServeHTTP(w, r)
		return
	}
	h.gateway.ServeHTTP(w, r)
}

// Start 啟動 scheduler、gateway listener 與 control socket；排程迴圈非阻塞。
func (a *App) Start(ctx context.Context) error {
	serveCtx, cancel := context.WithCancel(ctx)
	a.serveCtx = serveCtx
	a.cancelServe = cancel
	go func() {
		if err := a.scheduler.Run(serveCtx); err != nil {
			slog.Error("alcad 排程結束", "module", "cmd", "code", "scheduler_failed", "error", err)
		}
	}()
	if a.approvalAudit != nil {
		go a.approvalAudit.run(serveCtx)
	}
	go func() {
		if a.httpServer == nil || a.httpListener == nil {
			return
		}
		if err := a.httpServer.Serve(a.httpListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("alcad gateway 服務結束", "module", "cmd", "code", "gateway_failed", "error", err)
		}
	}()
	go func() {
		if a.controlListener == nil {
			return
		}
		if err := a.control.Serve(serveCtx, a.controlListener); err != nil && serveCtx.Err() == nil {
			slog.Error("alcad control 服務結束", "module", "cmd", "code", "control_failed", "error", err)
		}
	}()
	return nil
}

// Close 先停止新請求與 scheduler，再依序收尾模組、bus 與資料庫。
func (a *App) Close(ctx context.Context) error {
	a.closeOnce.Do(func() {
		shutdownCtx, cancel := context.WithTimeout(ctx, time.Duration(a.cfg.ShutdownSeconds)*time.Second)
		defer cancel()
		if a.cancelServe != nil {
			a.cancelServe()
		}
		if a.controlListener != nil {
			_ = a.controlListener.Close()
		}
		if a.httpServer != nil {
			_ = a.httpServer.Shutdown(shutdownCtx)
		}
		if a.httpListener != nil {
			_ = a.httpListener.Close()
		}
		if a.scheduler != nil {
			if err := a.scheduler.Close(shutdownCtx); err != nil {
				a.closeErr = errors.Join(a.closeErr, fmt.Errorf("關閉 scheduler: %w", err))
			}
		}
		if a.lifecycle != nil {
			if err := a.lifecycle.Close(shutdownCtx); err != nil {
				a.closeErr = errors.Join(a.closeErr, fmt.Errorf("關閉 lifecycle: %w", err))
			}
		}
		if a.sharingRecovery != nil && a.sharingRecovery.Tick(shutdownCtx) != nil {
			// 關閉前的收據補查失敗不覆蓋主要 close 結果。
		}
		if a.approvalAudit != nil {
			if err := a.approvalAudit.sync(shutdownCtx); err != nil {
				a.closeErr = errors.Join(a.closeErr, fmt.Errorf("sync approval receipts: %w", err))
			}
		}
		if a.library != nil {
			_ = a.library.Close()
		}
		if a.botFiles != nil {
			_ = a.botFiles.Close()
		}
		if a.gateway != nil {
			if err := a.gateway.Close(shutdownCtx); err != nil {
				a.closeErr = errors.Join(a.closeErr, fmt.Errorf("關閉 gateway: %w", err))
			}
		}
		if a.events != nil {
			if err := a.events.Close(shutdownCtx); err != nil {
				a.closeErr = errors.Join(a.closeErr, fmt.Errorf("關閉 bus: %w", err))
			}
		}
		if a.db != nil {
			if err := a.db.Close(); err != nil {
				a.closeErr = errors.Join(a.closeErr, fmt.Errorf("關閉資料庫: %w", err))
			}
		}
	})
	return a.closeErr
}

// Health 供 control health 使用；helper 與 engine 的細部狀態由 host 另行檢查。
func (a *App) Health(ctx context.Context) (protocol.Health, error) {
	helper := "ok"
	if a.cfg.HelperSocket == "" {
		helper = "unavailable"
	} else if _, err := os.Stat(a.cfg.HelperSocket); err != nil {
		helper = "unavailable"
	}
	return protocol.Health{State: "ok", Helper: helper, Engine: "ok", Tailnet: "not_available", Sessiond: "not_available"}, nil
}

func (a *App) recover(ctx context.Context) error {
	if err := a.directory.Recover(ctx); err != nil {
		return fmt.Errorf("alcad: identity 恢復: %w", err)
	}
	if err := a.library.Recover(ctx); err != nil {
		return fmt.Errorf("alcad: files 恢復: %w", err)
	}
	if err := a.botFiles.Recover(ctx); err != nil {
		return fmt.Errorf("alcad: bots 恢復: %w", err)
	}
	if err := a.credentialService.Recover(ctx); err != nil {
		return fmt.Errorf("alcad: credentials 恢復: %w", err)
	}
	if err := a.sharingRecovery.Recover(ctx); err != nil {
		return fmt.Errorf("alcad: sharing 恢復: %w", err)
	}
	if a.approvalAudit != nil {
		if err := a.approvalAudit.sync(ctx); err != nil {
			return fmt.Errorf("alcad: approval audit recovery: %w", err)
		}
	}
	if err := a.lifecycle.Recover(ctx); err != nil {
		return fmt.Errorf("alcad: orchestrator 恢復: %w", err)
	}
	return nil
}

// directoryPlaceholder 讓 bots.Service 先於 identity.Directory 建立；
// 組裝完成後由 SetUsers 換成真正的目錄，主 bot 由 identity 同步呼叫注入的服務建立。
type directoryPlaceholder struct{}

func (directoryPlaceholder) ActiveUsers(context.Context) ([]protocol.User, error) {
	return nil, nil
}

// workerIdentities 是 engine 與 credentials 共用的同一個轉接器。
type workerIdentities struct {
	users interface {
		GetUser(context.Context, string) (protocol.User, error)
	}
	dataDir string
}

func (a *workerIdentities) WorkerIdentity(ctx context.Context, userID string) (host.WorkerIdentity, error) {
	user, err := a.users.GetUser(ctx, userID)
	if err != nil {
		return host.WorkerIdentity{}, fmt.Errorf("alcad: 查詢成員 %s: %w", userID, err)
	}
	if user.ID == "" || user.UnixUser == "" || user.UnixUID == 0 {
		return host.WorkerIdentity{}, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
	}
	return host.WorkerIdentityFor(a.dataDir, user.ID, user.UnixUser, user.UnixUID)
}

// sharingAuthorizer 延後綁定 sharing.Requests，避免 files 與 sharing 的建構循環。
type sharingAuthorizer struct {
	mu       sync.RWMutex
	decision files.Authorizer
}

func (a *sharingAuthorizer) set(value files.Authorizer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.decision = value
}

func (a *sharingAuthorizer) CanRead(ctx context.Context, principal protocol.Principal, ownerID, path string) (bool, string) {
	a.mu.RLock()
	value := a.decision
	a.mu.RUnlock()
	if value == nil {
		return false, "sharing.authorizer_unbound"
	}
	return value.CanRead(ctx, principal, ownerID, path)
}

// sourceRuns 延後綁定 Lifecycle，讓 sharing 與 orchestrator 不需互相匯入。
type sourceRuns struct {
	mu    sync.RWMutex
	owner interface {
		OwnsRun(context.Context, protocol.Principal, string) error
	}
}

func (s *sourceRuns) set(value interface {
	OwnsRun(context.Context, protocol.Principal, string) error
}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owner = value
}

func (s *sourceRuns) OwnsRun(ctx context.Context, principal protocol.Principal, runID string) error {
	s.mu.RLock()
	value := s.owner
	s.mu.RUnlock()
	if value == nil {
		return errors.New("sharing: run 來源尚未綁定")
	}
	return value.OwnsRun(ctx, principal, runID)
}

// auditEventPublisher 在 cmd 層轉發 audit.appended；事件擁有者由 audit 模組文件與 registry 宣告。
type auditEventPublisher struct {
	events interface {
		Publish(context.Context, bus.Event) error
	}
}

// emptyToolCatalog 是 M1 的空工具目錄：每次請求的固定內容保留工具章節但不列工具。
type emptyToolCatalog struct{}

func (emptyToolCatalog) Catalog(context.Context, string, string) (string, error) {
	return "", nil
}

// workspaceContextBuilder 補上 run 的觸發訊息工作區版本。
// Lifecycle 在 T35 前傳入空版本，cmd 以擁有者資料補查，避免 contextpack 誤判為非 normal 模式。
// contextpackLibrary 讓 contextpack 以模組自身的 system principal 讀取擁有者私人檔案；
// 這是 cmd 對模組邊界的明確授權，不改 files 的跨人分享規則。
type contextpackLibrary struct {
	*files.Library
}

func (l *contextpackLibrary) Open(ctx context.Context, principal protocol.Principal, ownerID, logical string) (io.ReadCloser, error) {
	if principal.UserID != "contextpack" {
		return l.Library.Open(ctx, principal, ownerID, logical)
	}
	return l.Library.Open(ctx, protocol.Principal{UserID: ownerID}, ownerID, logical)
}

type workspaceContextBuilder struct {
	builder  *contextpack.Builder
	messages interface {
		HistoryThrough(context.Context, string, string, int64, int) ([]protocol.Message, error)
	}
}

func (b *workspaceContextBuilder) Build(ctx context.Context, in contextpack.BuildInput) (protocol.Snapshot, error) {
	// Resolve the version from the immutable trigger message; a missing artifact
	// must fail the run, never fall back to the live workspace.
	history, err := b.messages.HistoryThrough(ctx, in.OwnerUserID, in.RoomID, in.TriggerSeq, 1)
	if err != nil {
		return protocol.Snapshot{}, fmt.Errorf("alcad: 查詢觸發訊息: %w", err)
	}
	if len(history) != 1 || history[0].ID != in.TriggerMessageID ||
		history[0].Seq != in.TriggerSeq || history[0].WorkspaceVersion == "" {
		return protocol.Snapshot{}, messaging.ErrNotFound
	}
	if in.WorkspaceVersion != "" && in.WorkspaceVersion != history[0].WorkspaceVersion {
		return protocol.Snapshot{}, messaging.ErrNotFound
	}
	in.WorkspaceVersion = history[0].WorkspaceVersion
	return b.builder.Build(ctx, in)
}

func (p *auditEventPublisher) Appended(ctx context.Context, _ int64, receipt protocol.Receipt) error {
	payload, err := bus.MarshalPayload(bus.AuditAppendedEvent{
		EntryID:      receipt.ID,
		Actor:        receipt.ActorUserID,
		TargetUserID: receipt.TargetUserID,
		Action:       receipt.Action,
	})
	if err != nil {
		return fmt.Errorf("alcad: 序列化 audit.appended: %w", err)
	}
	event, err := bus.NewEvent(bus.AuditAppended, []string{receipt.TargetUserID}, payload)
	if err != nil {
		return fmt.Errorf("alcad: 建立 audit.appended: %w", err)
	}
	if err := p.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("alcad: 發出 audit.appended: %w", err)
	}
	return nil
}

// serveControl 保留 control.Serve 的 RPC 介面給未來 hosttests 直接使用。
func (a *App) serveControl(ctx context.Context, listener *net.UnixListener) error {
	return a.control.Serve(ctx, listener)
}
