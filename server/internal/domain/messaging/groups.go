package messaging

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/bots"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// Groups is the M2 entry point for persisted rooms and routing. The M1
// composition continues to use Service directly without installing Groups.
type Groups struct {
	service   *Service
	directory interface {
		Directory(context.Context, string) ([]bots.DirectoryEntry, error)
	}
}

func NewGroups(service *Service, directory interface {
	Directory(context.Context, string) ([]bots.DirectoryEntry, error)
}) *Groups {
	return &Groups{service: service, directory: directory}
}

type GroupSpec struct {
	ClientID, Title, WorkspaceVersion, LeadBotID string
	BotIDs                                       []string
}

var errGroupForbidden = &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"}

func authorizeGroup(p protocol.Principal) error {
	if p.UserID == "" || !p.Can("room.post") {
		return errGroupForbidden
	}
	return nil
}

func sortedBotIDs(in []string) ([]string, error) {
	ids := append([]string(nil), in...)
	for _, id := range ids {
		if id == "" || strings.TrimSpace(id) != id {
			return nil, ErrInvalidRequest
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (g *Groups) activeDirectory(ctx context.Context, owner string) (map[string]protocol.Bot, error) {
	if g.directory == nil {
		return nil, errors.New("messaging: 尚未注入群組 bot 目錄")
	}
	entries, err := g.directory.Directory(ctx, owner)
	if err != nil {
		return nil, err
	}
	result := make(map[string]protocol.Bot, len(entries))
	for _, e := range entries {
		if e.Bot.OwnerID == owner && e.Bot.ID != "" {
			result[e.Bot.ID] = e.Bot
		}
	}
	return result, nil
}

func activeGroupMembers(ids []string, lead string, directory map[string]protocol.Bot) ([]string, string, error) {
	if lead == "" {
		for _, b := range directory {
			if b.Kind == "main" {
				if lead != "" {
					return nil, "", ErrConflict
				}
				lead = b.ID
			}
		}
	}
	if lead == "" {
		return nil, "", ErrNotFound
	}
	full, err := sortedBotIDs(append(append([]string(nil), ids...), lead))
	if err != nil {
		return nil, "", err
	}
	for _, id := range full {
		if _, ok := directory[id]; !ok {
			return nil, "", ErrNotFound
		}
	}
	return full, lead, nil
}

// Create establishes the room, human owner and initial bot membership in a
// single messaging transaction, reusing the existing room schema.
func (g *Groups) Create(ctx context.Context, p protocol.Principal, spec GroupSpec) (protocol.Room, error) {
	if err := authorizeGroup(p); err != nil {
		return protocol.Room{}, err
	}
	spec.Title = strings.TrimSpace(spec.Title)
	if spec.Title == "" || strings.TrimSpace(spec.ClientID) == "" {
		return protocol.Room{}, ErrInvalidRequest
	}
	ids, err := sortedBotIDs(spec.BotIDs)
	if err != nil {
		return protocol.Room{}, err
	}
	spec.BotIDs = ids
	hash, err := sha256JSON(struct {
		Kind string
		Spec GroupSpec
	}{"group", spec})
	if err != nil {
		return protocol.Room{}, err
	}
	existing, oldHash, err := roomByClientID(ctx, g.service.db.Read(ctx), p.UserID, spec.ClientID)
	if err == nil {
		if existing.Kind != "group" || oldHash != hash {
			return protocol.Room{}, ErrConflict
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return protocol.Room{}, err
	}
	version, err := g.service.resolveRoomWorkspaceVersion(ctx, p, spec.WorkspaceVersion)
	if err != nil {
		return protocol.Room{}, err
	}
	id, err := protocol.NewID("room")
	if err != nil {
		return protocol.Room{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var room protocol.Room
	created := false
	err = g.service.db.Write(ctx, func(tx *sql.Tx) error {
		existing, oldHash, err := roomByClientID(ctx, tx, p.UserID, spec.ClientID)
		if err == nil {
			if existing.Kind != "group" || oldHash != hash {
				return ErrConflict
			}
			room = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		directory, err := g.activeDirectory(ctx, p.UserID)
		if err != nil {
			return err
		}
		botIDs, lead, err := activeGroupMembers(ids, spec.LeadBotID, directory)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO messaging_rooms(id,owner_id,kind,title,lead_bot_id,workspace_version,created_at,client_id,request_hash)
			VALUES(?,?,'group',?,?,?,?,?,?)`, id, p.UserID, spec.Title, lead, version, now, spec.ClientID, hash)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messaging_room_members(owner_user_id,room_id,member_kind,member_id,joined_at)
			VALUES(?,?,'user',?,?)`, p.UserID, id, p.UserID, now); err != nil {
			return err
		}
		if err := replaceGroupBots(ctx, tx, p.UserID, id, botIDs, now); err != nil {
			return err
		}
		room = protocol.Room{ID: id, OwnerID: p.UserID, Kind: "group", Title: spec.Title, LeadBotID: lead, WorkspaceVersion: version}
		created = true
		return nil
	})
	if err != nil {
		return protocol.Room{}, err
	}
	if created {
		if err := g.service.publishRoomCreated(ctx, p.UserID, room.ID); err != nil {
			return protocol.Room{}, err
		}
	}
	return room, nil
}

func replaceGroupBots(ctx context.Context, tx *sql.Tx, owner, room string, ids []string, now string) error {
	// Keep existing join timestamps and update only the actual set difference.
	recorded, err := groupBotIDs(ctx, tx, owner, room)
	if err != nil {
		return err
	}
	for _, id := range recorded {
		if !slices.Contains(ids, id) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM messaging_room_members WHERE owner_user_id=? AND room_id=? AND member_kind='bot' AND member_id=?`, owner, room, id); err != nil {
				return err
			}
		}
	}
	for _, id := range ids {
		if slices.Contains(recorded, id) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messaging_room_members(owner_user_id,room_id,member_kind,member_id,joined_at)
			VALUES(?,?,'bot',?,?)`, owner, room, id, now); err != nil {
			return err
		}
	}
	return nil
}

// SetMembers replaces the active bot set. Keeping the current lead is the
// default; when removing it, specify the new lead in the same operation.
func (g *Groups) SetMembers(ctx context.Context, p protocol.Principal, roomID, lead string, ids []string) error {
	if err := authorizeGroup(p); err != nil {
		return err
	}
	err := g.service.db.Write(ctx, func(tx *sql.Tx) error {
		room, err := requireGroup(ctx, tx, p.UserID, roomID)
		if err != nil {
			return err
		}
		if lead == "" {
			lead = room.LeadBotID
		}
		dir, err := g.activeDirectory(ctx, p.UserID)
		if err != nil {
			return err
		}
		botIDs, chosenLead, err := activeGroupMembers(ids, lead, dir)
		if err != nil {
			return err
		}
		if err := replaceGroupBots(ctx, tx, p.UserID, roomID, botIDs, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE messaging_rooms SET lead_bot_id=? WHERE owner_id=? AND id=?`, chosenLead, p.UserID, roomID)
		return err
	})
	if err != nil {
		return err
	}
	return g.service.publishRoomUpdated(ctx, p.UserID, roomID)
}

func requireGroup(ctx context.Context, q rowQuerier, owner, roomID string) (protocol.Room, error) {
	r, err := roomByID(ctx, q, owner, roomID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && r.Kind != "group") {
		return protocol.Room{}, ErrNotFound
	}
	return r, err
}

type groupQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func groupBotIDs(ctx context.Context, q groupQuerier, owner, room string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT member_id FROM messaging_room_members WHERE owner_user_id=? AND room_id=? AND member_kind='bot' ORDER BY member_id`, owner, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (g *Groups) targets(ctx context.Context, q groupQuerier, owner, room string) ([]MentionTarget, error) {
	ids, err := groupBotIDs(ctx, q, owner, room)
	if err != nil {
		return nil, err
	}
	dir, err := g.activeDirectory(ctx, owner)
	if err != nil {
		return nil, err
	}
	targets := make([]MentionTarget, 0, len(ids))
	for _, id := range ids {
		if b, ok := dir[id]; ok {
			targets = append(targets, MentionTarget{ID: id, Name: b.Name})
		}
	}
	return targets, nil
}

func (g *Groups) resolve(ctx context.Context, tx *sql.Tx, room protocol.Room, authorBot, text string) ([]string, error) {
	if room.Kind != "group" {
		return nil, ErrNotFound
	}
	targets, err := g.targets(ctx, tx, room.OwnerID, room.ID)
	if err != nil {
		return nil, err
	}
	if authorBot != "" && !slices.ContainsFunc(targets, func(t MentionTarget) bool { return t.ID == authorBot }) {
		return nil, ErrNotFound
	}
	return ParseRoomMentions(text, targets), nil
}

func (g *Groups) Post(ctx context.Context, p protocol.Principal, roomID string, msg protocol.NewMessage) (protocol.Message, error) {
	if err := authorizeGroup(p); err != nil {
		return protocol.Message{}, err
	}
	if strings.HasPrefix(msg.ClientID, "run:") {
		return protocol.Message{}, ErrInvalidRequest
	}
	if _, err := requireGroup(ctx, g.service.db.Read(ctx), p.UserID, roomID); err != nil {
		return protocol.Message{}, err
	}
	return g.service.post(ctx, p, roomID, msg, g.resolve)
}

// PostFinal is for the trusted run lifecycle, not a client endpoint. The
// caller supplies the persisted run's owner, room and executing bot.
func (g *Groups) PostFinal(ctx context.Context, owner, room, run, bot, text string) (protocol.Message, error) {
	if _, err := requireGroup(ctx, g.service.db.Read(ctx), owner, room); err != nil {
		return protocol.Message{}, err
	}
	return g.service.postFinal(ctx, owner, room, run, bot, text, g.resolve, "")
}

// PostFinalFromTrigger keeps a group reply on the immutable trigger version.
func (g *Groups) PostFinalFromTrigger(ctx context.Context, owner, room, run, bot, text, trigger string) (protocol.Message, error) {
	if trigger == "" {
		return protocol.Message{}, ErrNotFound
	}
	if _, err := requireGroup(ctx, g.service.db.Read(ctx), owner, room); err != nil {
		return protocol.Message{}, err
	}
	return g.service.postFinal(ctx, owner, room, run, bot, text, g.resolve, trigger)
}

// Responders is the M2 scheduler entry point. Ordinary M1 rooms keep their
// current rule. Group routing reads persisted mention IDs, not current names.
func (g *Groups) Responders(ctx context.Context, owner, roomID, messageID string) ([]string, error) {
	if owner == "" || roomID == "" || messageID == "" {
		return nil, ErrNotFound
	}
	db := g.service.db.Read(ctx)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	room, err := roomByID(ctx, tx, owner, roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if room.Kind != "group" {
		if err := tx.Rollback(); err != nil {
			return nil, err
		}
		return g.service.Responders(ctx, owner, roomID, messageID)
	}
	message, err := messageByID(ctx, tx, owner, roomID, messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	members, err := groupBotIDs(ctx, tx, owner, roomID)
	if err != nil {
		return nil, fmt.Errorf("messaging: 群組成員查詢: %w", err)
	}
	// Release the messaging connection before querying the Bots-owned
	// directory; both modules can share a one-connection reader pool.
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	directory, err := g.activeDirectory(ctx, owner)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(members))
	for _, id := range members {
		if _, active := directory[id]; active {
			ids = append(ids, id)
		}
	}
	return RoomResponderIDs(room, message.message(), ids, message.Mentions), nil
}

// ContainsGroupRooms prevents loading a preview database into an M1-only
// process whose scheduler is deliberately unaware of persisted group work.
func (s *Service) ContainsGroupRooms(ctx context.Context) (bool, error) {
	var present bool
	err := s.db.Read(ctx).QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messaging_rooms WHERE kind='group')`).Scan(&present)
	return present, err
}

// CanRun checks the latest room membership and owner-scoped active catalogue
// immediately before the M2 coordinator starts a run.
func (g *Groups) CanRun(ctx context.Context, owner, roomID, botID string) (bool, error) {
	if _, err := requireGroup(ctx, g.service.db.Read(ctx), owner, roomID); err != nil {
		return false, err
	}
	targets, err := g.targets(ctx, g.service.db.Read(ctx), owner, roomID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(targets, func(t MentionTarget) bool { return t.ID == botID }), nil
}

// EnsureTaskInput persists an isolated task room and its one triggering message.
func (g *Groups) EnsureTaskInput(ctx context.Context, owner, parent, taskID, botID, version, text string) (protocol.Message, error) {
	var out protocol.Message
	err := g.service.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := requireGroup(ctx, tx, owner, parent); err != nil {
			return err
		}
		key := "task:" + taskID
		existing, _, err := roomByClientID(ctx, tx, owner, key)
		if err == nil {
			record, err := messageByClientID(ctx, tx, owner, existing.ID, key)
			if err != nil {
				return err
			}
			if existing.Kind != "task" || existing.LeadBotID != botID || record.Text != text || record.WorkspaceVersion != version {
				return ErrConflict
			}
			out = record.message()
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		room, err := protocol.NewID("room")
		if err != nil {
			return err
		}
		msg, err := protocol.NewID("msg")
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `INSERT INTO messaging_rooms(id,owner_id,kind,title,lead_bot_id,parent_room_id,task_id,workspace_version,last_seq,created_at,client_id,request_hash) VALUES(?,?,'task','分派任務',?,?,?,?,1,?,?,?)`, room, owner, botID, parent, taskID, version, now, key, key); err != nil {
			return err
		}
		body, err := json.Marshal(messageBody{Text: text})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO messaging_messages(id,owner_user_id,room_id,seq,client_id,author_kind,author_id,kind,body_json,mentions_json,workspace_version,request_hash,created_at) VALUES(?,?,?,1,?,'user',?,'text',?,'[]',?,?,?)`, msg, owner, room, key, owner, string(body), version, key, now); err != nil {
			return err
		}
		record, err := messageByID(ctx, tx, owner, room, msg)
		out = record.message()
		return err
	})
	return out, err
}
