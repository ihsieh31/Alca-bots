package bots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

var (
	ErrBotDenied   = &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"}
	ErrInvalidBot  = &protocol.Error{Code: "invalid_bot", MessageKey: "errors.invalid_bot"}
	ErrBotNameUsed = &protocol.Error{Code: "bot_name_taken", MessageKey: "errors.bot_name_taken"}
	ErrMainArchive = &protocol.Error{Code: "bot_main_required", MessageKey: "errors.bot_main_required"}
	ErrDelegate    = &protocol.Error{Code: "delegate_not_allowed", MessageKey: "errors.delegate_not_allowed"}
)

// Registry exposes the M2 bot catalogue. M2's composition is responsible for
// passing a publisher enabled for the bot lifecycle events.
type Registry struct {
	bots      *Service
	publisher interface {
		Publish(context.Context, bus.Event) error
	}
}

func NewRegistry(service *Service, publisher interface {
	Publish(context.Context, bus.Event) error
}) *Registry {
	return &Registry{bots: service, publisher: publisher}
}

type BotSpec struct {
	Name, Avatar, Specialty, Model, EnginePref, CredentialPref string
	Tools, Skills                                              []string
}

type BotPatch struct {
	Name, Avatar, Specialty, Model, EnginePref, CredentialPref *string
	Tools, Skills                                              *[]string
}

type DirectoryEntry struct {
	Bot       protocol.Bot
	Avatar    string
	Specialty string
}

func authorizeBotManager(p protocol.Principal) error {
	if p.UserID == "" || !p.Can("bot.manage") {
		return ErrBotDenied
	}
	return nil
}

func normalizeRegistrySpec(spec BotSpec) (BotSpec, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	if spec.Name == "" || !utf8.ValidString(spec.Name) || utf8.RuneCountInString(spec.Name) > 80 ||
		strings.ContainsRune(spec.Name, '@') || strings.IndexFunc(spec.Name, unicode.IsControl) >= 0 {
		return BotSpec{}, ErrInvalidBot
	}
	if spec.EnginePref == "" {
		spec.EnginePref = "auto"
	}
	if spec.EnginePref != "auto" && spec.EnginePref != "claude-code" && spec.EnginePref != "codex" {
		return BotSpec{}, ErrInvalidBot
	}
	if spec.Model == "" {
		spec.Model = defaultModel
	}
	if spec.CredentialPref == "" {
		spec.CredentialPref = defaultCreator
	}
	for _, value := range []string{spec.Avatar, spec.Specialty, spec.Model, spec.CredentialPref} {
		if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 512 ||
			strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return BotSpec{}, ErrInvalidBot
		}
	}
	var err error
	spec.Tools, err = normalizeNames(spec.Tools, true)
	if err != nil {
		return BotSpec{}, err
	}
	spec.Skills, err = normalizeNames(spec.Skills, false)
	return spec, err
}

func normalizeNames(values []string, tools bool) ([]string, error) {
	if len(values) > 64 {
		return nil, ErrInvalidBot
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		if value == "" || len(value) > 128 || !utf8.ValidString(value) ||
			strings.TrimSpace(value) != value || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return nil, ErrInvalidBot
		}
		if tools {
			switch value {
			case "composio", "browser", "sandbox", "delegate":
			default:
				return nil, ErrInvalidBot
			}
		}
		if !seen[value] {
			out = append(out, value)
			seen[value] = true
		}
	}
	return out, nil
}

// nameAvailable serializes catalogue changes with the existing single writer.
// Unicode folding makes a human-readable mention name unambiguous per owner.
func nameAvailable(ctx context.Context, tx *sql.Tx, owner, botID, name string) error {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM bots_bots WHERE owner_id = ? AND id != ? AND archived_at IS NULL`, owner, botID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			return err
		}
		if strings.EqualFold(existing, name) {
			return ErrBotNameUsed
		}
	}
	return rows.Err()
}

const catalogueColumns = selectBotColumns + ", avatar, specialty"

func scanDirectory(scanner interface{ Scan(...any) error }) (DirectoryEntry, error) {
	var record botRecord
	var result DirectoryEntry
	if err := scanner.Scan(&record.ID, &record.OwnerID, &record.Name, &record.Kind, &record.Model, &record.EnginePref,
		&record.CredentialPref, &record.InstructionVersion, &record.ToolsJSON, &record.SkillsJSON, &record.CreatedAt,
		&result.Avatar, &result.Specialty); err != nil {
		return DirectoryEntry{}, err
	}
	bot, err := record.bot()
	result.Bot = bot
	return result, err
}

func (r *Registry) Create(ctx context.Context, p protocol.Principal, input BotSpec) (DirectoryEntry, error) {
	if err := authorizeBotManager(p); err != nil {
		return DirectoryEntry{}, err
	}
	spec, err := normalizeRegistrySpec(input)
	if err != nil {
		return DirectoryEntry{}, err
	}
	r.bots.mu.RLock()
	library := r.bots.library
	r.bots.mu.RUnlock()
	if library == nil {
		return DirectoryEntry{}, errors.New("bots: 尚未注入檔案能力")
	}
	id, err := protocol.NewID("bot")
	if err != nil {
		return DirectoryEntry{}, err
	}
	tools, _ := json.Marshal(spec.Tools)
	skills, _ := json.Marshal(spec.Skills)
	var entry DirectoryEntry
	err = r.bots.db.Write(ctx, func(tx *sql.Tx) error {
		if err := nameAvailable(ctx, tx, p.UserID, id, spec.Name); err != nil {
			return err
		}
		// The row remains private until the Files-owned directory is ready.
		if err := library.EnsureBotFiles(ctx, p.UserID, id); err != nil {
			return fmt.Errorf("bots: 建立專職 bot 檔案: %w", err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO bots_bots (id,owner_id,name,kind,avatar,specialty,model,engine_pref,credential_pref,tools_json,skills_json,instruction_version,created_at)
			VALUES(?,?,?,'worker',?,?,?,?,?,?,?,?,?)`, id, p.UserID, spec.Name, spec.Avatar, spec.Specialty, spec.Model, spec.EnginePref,
			spec.CredentialPref, string(tools), string(skills), instructionVer, time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			return err
		}
		entry, err = activeEntry(ctx, tx, p.UserID, id)
		return err
	})
	if err != nil {
		return DirectoryEntry{}, err
	}
	r.publish(ctx, bus.BotCreated, entry.Bot)
	return entry, nil
}

func activeEntry(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner, id string) (DirectoryEntry, error) {
	row, err := scanDirectory(q.QueryRowContext(ctx, `SELECT `+catalogueColumns+` FROM bots_bots WHERE owner_id=? AND id=? AND archived_at IS NULL`, owner, id))
	if errors.Is(err, sql.ErrNoRows) {
		return DirectoryEntry{}, ErrNotFound
	}
	return row, err
}

func (r *Registry) Directory(ctx context.Context, owner string) ([]DirectoryEntry, error) {
	if owner == "" {
		return nil, ErrNotFound
	}
	rows, err := r.bots.db.Read(ctx).QueryContext(ctx, `SELECT `+catalogueColumns+` FROM bots_bots WHERE owner_id=? AND archived_at IS NULL
		ORDER BY kind='main' DESC, name, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DirectoryEntry, 0)
	for rows.Next() {
		e, err := scanDirectory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func replace[T any](field *T, update *T) {
	if update != nil {
		*field = *update
	}
}

func (r *Registry) Update(ctx context.Context, p protocol.Principal, id string, patch BotPatch) (DirectoryEntry, error) {
	if err := authorizeBotManager(p); err != nil {
		return DirectoryEntry{}, err
	}
	var entry DirectoryEntry
	err := r.bots.db.Write(ctx, func(tx *sql.Tx) error {
		current, err := activeEntry(ctx, tx, p.UserID, id)
		if err != nil {
			return err
		}
		b := current.Bot
		spec := BotSpec{Name: b.Name, Avatar: current.Avatar, Specialty: current.Specialty, Model: b.Model,
			EnginePref: b.EnginePref, CredentialPref: b.CredentialPref, Tools: b.Tools, Skills: b.Skills}
		replace(&spec.Name, patch.Name)
		replace(&spec.Avatar, patch.Avatar)
		replace(&spec.Specialty, patch.Specialty)
		replace(&spec.Model, patch.Model)
		replace(&spec.EnginePref, patch.EnginePref)
		replace(&spec.CredentialPref, patch.CredentialPref)
		replace(&spec.Tools, patch.Tools)
		replace(&spec.Skills, patch.Skills)
		spec, err = normalizeRegistrySpec(spec)
		if err != nil {
			return err
		}
		if err := nameAvailable(ctx, tx, p.UserID, id, spec.Name); err != nil {
			return err
		}
		tools, _ := json.Marshal(spec.Tools)
		skills, _ := json.Marshal(spec.Skills)
		_, err = tx.ExecContext(ctx, `UPDATE bots_bots SET name=?,avatar=?,specialty=?,model=?,engine_pref=?,credential_pref=?,tools_json=?,skills_json=?
			WHERE owner_id=? AND id=? AND archived_at IS NULL`, spec.Name, spec.Avatar, spec.Specialty, spec.Model, spec.EnginePref,
			spec.CredentialPref, string(tools), string(skills), p.UserID, id)
		if err != nil {
			return err
		}
		entry, err = activeEntry(ctx, tx, p.UserID, id)
		return err
	})
	if err != nil {
		return DirectoryEntry{}, err
	}
	r.publish(ctx, bus.BotUpdated, entry.Bot)
	return entry, nil
}

func (r *Registry) Archive(ctx context.Context, p protocol.Principal, id string) error {
	if err := authorizeBotManager(p); err != nil {
		return err
	}
	var archived protocol.Bot
	err := r.bots.db.Write(ctx, func(tx *sql.Tx) error {
		var kind string
		var at sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT kind, archived_at FROM bots_bots WHERE owner_id=? AND id=?`, p.UserID, id).Scan(&kind, &at)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if kind == "main" {
			return ErrMainArchive
		}
		if at.Valid {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE bots_bots SET archived_at=? WHERE owner_id=? AND id=?`,
			time.Now().UTC().Format(time.RFC3339), p.UserID, id)
		if err == nil {
			archived = protocol.Bot{ID: id, OwnerID: p.UserID}
		}
		return err
	})
	if err == nil && archived.ID != "" {
		r.publish(ctx, bus.BotArchived, archived)
	}
	return err
}

// CheckDelegation checks existing active resources under the authorized run
// owner. Missing, archived, and cross-owner bots are indistinguishable.
func (r *Registry) CheckDelegation(ctx context.Context, owner, from, to string) error {
	if owner == "" || from == "" || to == "" {
		return ErrNotFound
	}
	if from == to {
		return ErrDelegate
	}
	rows, err := r.bots.db.Read(ctx).QueryContext(ctx, `SELECT id,tools_json FROM bots_bots
		WHERE owner_id=? AND archived_at IS NULL AND id IN (?,?)`, owner, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	count, delegate := 0, false
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		count++
		if id == from {
			var groups []string
			if err := json.Unmarshal([]byte(raw), &groups); err != nil {
				return err
			}
			for _, group := range groups {
				delegate = delegate || group == "delegate"
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != 2 {
		return ErrNotFound
	}
	if !delegate {
		return ErrDelegate
	}
	return nil
}

// Events are only wake-up hints. Once the mutation commits a temporarily
// unavailable publisher must not make the caller retry an already-made change.
func (r *Registry) publish(ctx context.Context, kind bus.EventType, bot protocol.Bot) {
	if r.publisher == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	users := []string{bot.OwnerID}
	var err error
	switch kind {
	case bus.BotCreated:
		rawCreated, e := bus.MarshalPayload(bus.BotCreatedEvent{BotID: bot.ID, OwnerID: bot.OwnerID})
		if e != nil {
			err = e
			break
		}
		created, e := bus.NewEvent(bus.BotCreated, users, rawCreated)
		err = e
		if err == nil {
			err = r.publisher.Publish(ctx, created)
		}
	case bus.BotUpdated:
		rawUpdated, e := bus.MarshalPayload(bus.BotUpdatedEvent{BotID: bot.ID, OwnerID: bot.OwnerID})
		if e != nil {
			err = e
			break
		}
		updated, e := bus.NewEvent(bus.BotUpdated, users, rawUpdated)
		err = e
		if err == nil {
			err = r.publisher.Publish(ctx, updated)
		}
	case bus.BotArchived:
		rawArchived, e := bus.MarshalPayload(bus.BotArchivedEvent{BotID: bot.ID, OwnerID: bot.OwnerID})
		if e != nil {
			err = e
			break
		}
		archived, e := bus.NewEvent(bus.BotArchived, users, rawArchived)
		err = e
		if err == nil {
			err = r.publisher.Publish(ctx, archived)
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "bots: 無法發出目錄通知", "event", kind, "error", err)
	}
}
