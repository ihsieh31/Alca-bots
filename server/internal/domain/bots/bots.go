// Package bots 管理每位使用者的 bot 定義與主 bot 的唯一性。
package bots

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schemaFS embed.FS

const (
	defaultModel   = "claude-sonnet-4-5"
	defaultEngine  = "claude-code"
	defaultCreator = "claude-sub"
	mainBotName    = "主 bot"
	mainBotDir     = "main"
	instructionVer = "m1"
	mainSpecialty  = "日常助理與工作分派"
	mainAvatar     = "🤖"
)

var (
	// ErrNotFound 表示查不到指定 bot 或使用者。
	ErrNotFound = &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
)

// Users 只提供補查主 bot 所需的使用者目錄。
type Users interface {
	ActiveUsers(context.Context) ([]protocol.User, error)
}

// BotFiles 只提供建立bot資料夾與讀取固定檔案的能力。
type BotFiles interface {
	EnsureBotFiles(context.Context, string, string) error
	ReadBotFile(context.Context, string, string, string) ([]byte, error)
}

// Service 是 bots 模組的擁有者；所有寫入都經 store.DB.Write。
type Service struct {
	db      *store.DB
	users   Users
	library BotFiles
	mu      sync.RWMutex
	events  *bus.Client
	unsub   bus.Unsubscribe
}

// New 建立 Service；library 可用 SetFiles 在組裝完成後補上。
func New(db *store.DB, users Users, library BotFiles, events *bus.Client) *Service {
	return &Service{db: db, users: users, library: library, events: events}
}

// SetFiles 補上延後綁定的檔案能力。
func (s *Service) SetFiles(library BotFiles) {
	s.mu.Lock()
	s.library = library
	s.mu.Unlock()
}

// SetUsers 換掉延後綁定的使用者目錄。
func (s *Service) SetUsers(users Users) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users = users
}

// Migrations 回傳 bots 模組自己的遷移集合。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "bots", Layer: 3, FS: schemaFS}
}

// SubscribeCreated 向 bus 訂閱 user.created；組裝層呼叫後由 Close 一併取消。
func (s *Service) SubscribeCreated(events *bus.Client) error {
	if events == nil {
		return errors.New("bots: 事件 client 不可為 nil")
	}
	unsub, err := events.Subscribe([]bus.EventType{bus.UserCreated}, func(ctx context.Context, ev bus.Event) {
		var payload bus.UserCreatedEvent
		if err := decodePayload(ev.Payload, &payload); err != nil || payload.UserID == "" {
			return
		}
		if _, err := s.EnsureMain(ctx, payload.UserID); err != nil && ctx.Err() == nil {
			return
		}
	}, bus.SubOptions{Capacity: 16})
	if err != nil {
		return fmt.Errorf("bots: 訂閱 user.created: %w", err)
	}
	s.mu.Lock()
	previous := s.unsub
	s.events = events
	s.unsub = unsub
	s.mu.Unlock()
	if previous != nil {
		previous()
	}
	return nil
}

// Close 取消事件訂閱。
func (s *Service) Close() error {
	s.mu.Lock()
	unsub := s.unsub
	s.unsub = nil
	s.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	return nil
}

// EnsureMain 確保 owner 只有一個未封存主 bot；重複呼叫回既有資料。
func (s *Service) EnsureMain(ctx context.Context, ownerID string) (protocol.Bot, error) {
	if strings.TrimSpace(ownerID) == "" {
		return protocol.Bot{}, fmt.Errorf("%w: 缺少擁有者", ErrNotFound)
	}
	s.mu.RLock()
	library := s.library
	s.mu.RUnlock()
	if library == nil {
		return protocol.Bot{}, errors.New("bots: 尚未注入檔案能力")
	}
	var created bool
	var bot protocol.Bot
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		record, err := mainBotTx(ctx, tx, ownerID)
		if err == nil {
			bot = record
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		record, err = insertMainBotTx(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		bot = record
		created = true
		return nil
	})
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("bots: 建立主 bot: %w", err)
	}
	if err := library.EnsureBotFiles(ctx, ownerID, bot.ID); err != nil {
		return protocol.Bot{}, fmt.Errorf("bots: 建立主 bot 檔案: %w", err)
	}
	if created {
		if err := s.publishBotCreated(ctx, bot); err != nil {
			return protocol.Bot{}, err
		}
	}
	return bot, nil
}

// Main 回傳 owner 的未封存主 bot。
func (s *Service) Main(ctx context.Context, ownerID string) (protocol.Bot, error) {
	record, err := mainBot(ctx, s.db, ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Bot{}, ErrNotFound
	}
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("bots: 查詢主 bot: %w", err)
	}
	return record, nil
}

// Get 回傳指定擁有者的 bot；跨擁有者一律回 not_found。
func (s *Service) Get(ctx context.Context, ownerID, botID string) (protocol.Bot, error) {
	record, err := botByID(ctx, s.db, ownerID, botID)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Bot{}, ErrNotFound
	}
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("bots: 查詢 bot: %w", err)
	}
	return record, nil
}

// Names 一次回傳指定擁有者的一批 bot 顯示名稱；跨擁有者一律略過。
// 回傳 map 只包含找到的 bot，缺失的 ID 由呼叫端自行決定如何呈現。
func (s *Service) Names(ctx context.Context, ownerID string, botIDs []string) (map[string]string, error) {
	result := make(map[string]string, len(botIDs))
	if ownerID == "" || len(botIDs) == 0 {
		return result, nil
	}
	seen := make(map[string]struct{}, len(botIDs))
	ids := make([]string, 0, len(botIDs))
	for _, botID := range botIDs {
		if botID == "" {
			continue
		}
		if _, exists := seen[botID]; exists {
			continue
		}
		seen[botID] = struct{}{}
		ids = append(ids, botID)
	}
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, ownerID)
	for index, botID := range ids {
		placeholders[index] = "?"
		args = append(args, botID)
	}
	query := `SELECT id, name FROM bots_bots WHERE owner_id = ? AND id IN (` +
		strings.Join(placeholders, ",") + `)`
	rows, err := s.db.Read(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("bots: 批次查詢名稱: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var botID, name string
		if err := rows.Scan(&botID, &name); err != nil {
			return nil, fmt.Errorf("bots: 讀取批次名稱: %w", err)
		}
		result[botID] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bots: 讀取批次名稱: %w", err)
	}
	return result, nil
}

// ReadPersona 只讀取指定擁有者 bot 的 persona.md。
func (s *Service) ReadPersona(ctx context.Context, ownerID, botID string) (string, error) {
	if _, err := s.Get(ctx, ownerID, botID); err != nil {
		return "", err
	}
	s.mu.RLock()
	library := s.library
	s.mu.RUnlock()
	if library == nil {
		return "", errors.New("bots: 尚未注入檔案能力")
	}
	data, err := library.ReadBotFile(ctx, ownerID, botID, "persona.md")
	if isBotFileNotFound(err) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("bots: 讀取 persona: %w", err)
	}
	return string(data), nil
}

// Recover 依 active 使用者補建漏掉的主 bot。
func (s *Service) Recover(ctx context.Context) error {
	s.mu.RLock()
	usersService := s.users
	s.mu.RUnlock()
	if usersService == nil {
		return errors.New("bots: 尚未注入使用者目錄")
	}
	users, err := usersService.ActiveUsers(ctx)
	if err != nil {
		return fmt.Errorf("bots: 查詢 active 使用者: %w", err)
	}
	for _, user := range users {
		if _, err := s.EnsureMain(ctx, user.ID); err != nil {
			return fmt.Errorf("bots: 補建 %s 的主 bot: %w", user.ID, err)
		}
	}
	return nil
}

func decodePayload(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		return errors.New("事件缺少 payload")
	}
	return json.Unmarshal(raw, target)
}

func isBotFileNotFound(err error) bool {
	return errors.Is(err, files.ErrNotFound)
}

func (s *Service) publishBotCreated(ctx context.Context, bot protocol.Bot) error {
	s.mu.Lock()
	events := s.events
	s.mu.Unlock()
	if events == nil {
		return nil
	}
	payload, err := bus.MarshalPayload(bus.BotCreatedEvent{BotID: bot.ID, OwnerID: bot.OwnerID})
	if err != nil {
		return fmt.Errorf("bots: 序列化 bot.created: %w", err)
	}
	event, err := bus.NewEvent(bus.BotCreated, []string{bot.OwnerID}, payload)
	if err != nil {
		return fmt.Errorf("bots: 建立 bot.created: %w", err)
	}
	if err := events.Publish(ctx, event); err != nil {
		return fmt.Errorf("bots: 發出 bot.created: %w", err)
	}
	return nil
}

type botRecord struct {
	ID                 string
	OwnerID            string
	Name               string
	Kind               string
	Model              string
	EnginePref         string
	CredentialPref     string
	InstructionVersion string
	ToolsJSON          string
	SkillsJSON         string
	CreatedAt          string
}

const selectBotColumns = `id, owner_id, name, kind, model, engine_pref, credential_pref, instruction_version, tools_json, skills_json, created_at`

func scanBot(scanner interface{ Scan(...any) error }) (botRecord, error) {
	var record botRecord
	err := scanner.Scan(
		&record.ID, &record.OwnerID, &record.Name, &record.Kind, &record.Model,
		&record.EnginePref, &record.CredentialPref, &record.InstructionVersion,
		&record.ToolsJSON, &record.SkillsJSON, &record.CreatedAt,
	)
	return record, err
}

func (record botRecord) bot() (protocol.Bot, error) {
	createdAt, err := time.Parse(time.RFC3339, record.CreatedAt)
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("解析 %s 的建立時間: %w", record.ID, err)
	}
	var tools, skills []string
	if err := json.Unmarshal([]byte(record.ToolsJSON), &tools); err != nil {
		return protocol.Bot{}, fmt.Errorf("解析 %s 的工具清單: %w", record.ID, err)
	}
	if err := json.Unmarshal([]byte(record.SkillsJSON), &skills); err != nil {
		return protocol.Bot{}, fmt.Errorf("解析 %s 的 skills: %w", record.ID, err)
	}
	return protocol.Bot{
		ID:                 record.ID,
		OwnerID:            record.OwnerID,
		Name:               record.Name,
		Kind:               record.Kind,
		Model:              record.Model,
		EnginePref:         record.EnginePref,
		CredentialPref:     record.CredentialPref,
		InstructionVersion: record.InstructionVersion,
		Tools:              tools,
		Skills:             skills,
		CreatedAt:          createdAt.UTC(),
	}, nil
}

func mainBotTx(ctx context.Context, tx *sql.Tx, ownerID string) (protocol.Bot, error) {
	record, err := scanBot(tx.QueryRowContext(ctx,
		`SELECT `+selectBotColumns+` FROM bots_bots WHERE owner_id = ? AND kind = 'main' AND archived_at IS NULL`, ownerID,
	))
	if err != nil {
		return protocol.Bot{}, err
	}
	return record.bot()
}

func mainBot(ctx context.Context, db *store.DB, ownerID string) (protocol.Bot, error) {
	record, err := scanBot(db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+selectBotColumns+` FROM bots_bots WHERE owner_id = ? AND kind = 'main' AND archived_at IS NULL`, ownerID,
	))
	if err != nil {
		return protocol.Bot{}, err
	}
	return record.bot()
}

func botByID(ctx context.Context, db *store.DB, ownerID, botID string) (protocol.Bot, error) {
	record, err := scanBot(db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+selectBotColumns+` FROM bots_bots WHERE owner_id = ? AND id = ?`, ownerID, botID,
	))
	if err != nil {
		return protocol.Bot{}, err
	}
	return record.bot()
}

func insertMainBotTx(ctx context.Context, tx *sql.Tx, ownerID string) (protocol.Bot, error) {
	botID, err := protocol.NewID("bot")
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("產生 bot 識別碼: %w", err)
	}
	tools, err := json.Marshal([]string{"delegate"})
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("序列化工具清單: %w", err)
	}
	skills, err := json.Marshal([]string{})
	if err != nil {
		return protocol.Bot{}, fmt.Errorf("序列化 skills: %w", err)
	}
	createdAt := time.Now().UTC().Format(time.RFC3339)
	_, err = tx.ExecContext(ctx, `INSERT INTO bots_bots(id, owner_id, name, kind, avatar, specialty, model, engine_pref, credential_pref, tools_json, skills_json, instruction_version, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		botID, ownerID, mainBotName, "main", mainAvatar, mainSpecialty, defaultModel, defaultEngine, defaultCreator,
		string(tools), string(skills), instructionVer, createdAt,
	)
	if err != nil {
		return protocol.Bot{}, err
	}
	return mainBotTx(ctx, tx, ownerID)
}
