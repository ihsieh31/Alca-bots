package messaging

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const selectRoomColumns = `id, owner_id, kind, title, lead_bot_id, workspace_version, last_seq`

type roomRequestHashInput struct {
	Title            string `json:"title"`
	WorkspaceVersion string `json:"workspace_version"`
}

func scanRoom(scanner interface{ Scan(...any) error }) (protocol.Room, error) {
	var room protocol.Room
	err := scanner.Scan(
		&room.ID,
		&room.OwnerID,
		&room.Kind,
		&room.Title,
		&room.LeadBotID,
		&room.WorkspaceVersion,
		&room.LastSeq,
	)
	return room, err
}

func roomByID(ctx context.Context, q rowQuerier, ownerID, roomID string) (protocol.Room, error) {
	return scanRoom(q.QueryRowContext(ctx,
		`SELECT `+selectRoomColumns+` FROM messaging_rooms WHERE owner_id = ? AND id = ? AND archived_at IS NULL`,
		ownerID, roomID,
	))
}

func roomByClientID(ctx context.Context, q rowQuerier, ownerID, clientID string) (protocol.Room, string, error) {
	var room protocol.Room
	var requestHash string
	err := q.QueryRowContext(ctx,
		`SELECT `+selectRoomColumns+`, request_hash FROM messaging_rooms WHERE owner_id = ? AND client_id = ?`,
		ownerID, clientID,
	).Scan(
		&room.ID,
		&room.OwnerID,
		&room.Kind,
		&room.Title,
		&room.LeadBotID,
		&room.WorkspaceVersion,
		&room.LastSeq,
		&requestHash,
	)
	return room, requestHash, err
}

// CreateRoom 建立自己的 dm 房間（本人＋主 bot）；同 client_id 重送回原房間。
func (s *Service) CreateRoom(ctx context.Context, p protocol.Principal, clientID, title, workspaceVersion string) (protocol.Room, error) {
	if strings.TrimSpace(p.UserID) == "" || strings.TrimSpace(clientID) == "" {
		return protocol.Room{}, fmt.Errorf("%w: 缺少擁有者或請求鍵", ErrInvalidRequest)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return protocol.Room{}, fmt.Errorf("%w: 房間標題不可為空", ErrInvalidRequest)
	}
	requestHash, err := sha256JSON(roomRequestHashInput{Title: title, WorkspaceVersion: workspaceVersion})
	if err != nil {
		return protocol.Room{}, err
	}

	// 先查重送：同鍵同內容直接回原房間，不重新解析目前工作區版本。
	existing, existingHash, err := roomByClientID(ctx, s.db.Read(ctx), p.UserID, clientID)
	if err == nil {
		if existingHash != requestHash {
			return protocol.Room{}, fmt.Errorf("%w: 相同請求鍵帶有不同內容", ErrConflict)
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return protocol.Room{}, fmt.Errorf("messaging: 查詢房間: %w", err)
	}

	resolvedVersion, err := s.resolveRoomWorkspaceVersion(ctx, p, workspaceVersion)
	if err != nil {
		return protocol.Room{}, err
	}
	if s.bots == nil {
		return protocol.Room{}, fmt.Errorf("%w: 主 bot 不可用", ErrNotFound)
	}
	bot, err := s.bots.Main(ctx, p.UserID)
	if err != nil {
		return protocol.Room{}, fmt.Errorf("messaging: 查詢主 bot: %w", err)
	}
	if bot.ID == "" || (bot.OwnerID != "" && bot.OwnerID != p.UserID) {
		return protocol.Room{}, fmt.Errorf("%w: 主 bot 不可用", ErrNotFound)
	}

	roomID, err := protocol.NewID("room")
	if err != nil {
		return protocol.Room{}, fmt.Errorf("messaging: 產生房間識別碼: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)

	var room protocol.Room
	var created bool
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		existing, existingHash, err := roomByClientID(ctx, tx, p.UserID, clientID)
		if err == nil {
			if existingHash != requestHash {
				return fmt.Errorf("%w: 相同請求鍵帶有不同內容", ErrConflict)
			}
			room = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("messaging: 查詢房間: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messaging_rooms(id, owner_id, kind, title, lead_bot_id, parent_room_id, task_id, workspace_version, last_seq, created_at, archived_at, client_id, request_hash)
			VALUES(?, ?, 'dm', ?, ?, NULL, NULL, ?, 0, ?, NULL, ?, ?)`,
			roomID, p.UserID, title, bot.ID, resolvedVersion, now, clientID, requestHash,
		); err != nil {
			return fmt.Errorf("messaging: 寫入房間: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messaging_room_members(owner_user_id, room_id, member_kind, member_id, joined_at)
			VALUES(?, ?, 'user', ?, ?)`,
			p.UserID, roomID, p.UserID, now,
		); err != nil {
			return fmt.Errorf("messaging: 寫入房間成員: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messaging_room_members(owner_user_id, room_id, member_kind, member_id, joined_at)
			VALUES(?, ?, 'bot', ?, ?)`,
			p.UserID, roomID, bot.ID, now,
		); err != nil {
			return fmt.Errorf("messaging: 寫入房間成員: %w", err)
		}
		room = protocol.Room{
			ID:               roomID,
			OwnerID:          p.UserID,
			Kind:             "dm",
			Title:            title,
			LeadBotID:        bot.ID,
			WorkspaceVersion: resolvedVersion,
			LastSeq:          0,
		}
		created = true
		return nil
	})
	if err != nil {
		return protocol.Room{}, err
	}
	if created {
		if err := s.publishRoomCreated(ctx, p.UserID, room.ID); err != nil {
			return protocol.Room{}, err
		}
	}
	return room, nil
}

// ListRooms 只列出本人未封存的房間。
func (s *Service) ListRooms(ctx context.Context, p protocol.Principal) ([]protocol.Room, error) {
	if strings.TrimSpace(p.UserID) == "" {
		return []protocol.Room{}, nil
	}
	rows, err := s.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectRoomColumns+` FROM messaging_rooms WHERE owner_id = ? AND archived_at IS NULL ORDER BY created_at ASC, id ASC`,
		p.UserID,
	)
	if err != nil {
		return nil, fmt.Errorf("messaging: 列出房間: %w", err)
	}
	defer rows.Close()

	rooms := make([]protocol.Room, 0)
	for rows.Next() {
		room, err := scanRoom(rows)
		if err != nil {
			return nil, fmt.Errorf("messaging: 讀取房間: %w", err)
		}
		rooms = append(rooms, room)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("messaging: 讀取房間: %w", err)
	}
	return rooms, nil
}

// GetRoom 回傳呼叫者自己的房間；其他人的房間（含管理員）一律回 not_found。
func (s *Service) GetRoom(ctx context.Context, p protocol.Principal, roomID string) (protocol.Room, error) {
	if strings.TrimSpace(p.UserID) == "" || strings.TrimSpace(roomID) == "" {
		return protocol.Room{}, ErrNotFound
	}
	room, err := roomByID(ctx, s.db.Read(ctx), p.UserID, roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Room{}, ErrNotFound
	}
	if err != nil {
		return protocol.Room{}, fmt.Errorf("messaging: 查詢房間: %w", err)
	}
	return room, nil
}

// LastMessages 一次查詢回傳指定房間最後一則訊息摘要；沒有訊息的房間不出現在結果中。
// roomIDs 只來自呼叫者已授權的房間，且以擁有者條件再度限制，不能跨擁有者讀取。
func (s *Service) LastMessages(ctx context.Context, ownerID string, roomIDs []string) (map[string]protocol.RoomLastMessage, error) {
	result := map[string]protocol.RoomLastMessage{}
	if strings.TrimSpace(ownerID) == "" || len(roomIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(roomIDs)+1)
	args = append(args, ownerID)
	placeholders := make([]string, 0, len(roomIDs))
	for _, roomID := range roomIDs {
		if strings.TrimSpace(roomID) == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, roomID)
	}
	if len(placeholders) == 0 {
		return result, nil
	}
	query := `SELECT m.room_id, m.id, m.author_kind, m.body_json, m.created_at
		FROM messaging_messages m
		JOIN (
			SELECT room_id, MAX(seq) AS last_seq
			FROM messaging_messages
			WHERE owner_user_id = ? AND room_id IN (` + strings.Join(placeholders, ",") + `)
			GROUP BY room_id
		) latest ON latest.room_id = m.room_id AND latest.last_seq = m.seq
		WHERE m.owner_user_id = ?`
	args = append(args, ownerID)
	rows, err := s.db.Read(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("messaging: 批次查詢最後訊息: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var roomID, messageID, authorKind, bodyJSON, createdAt string
		if err := rows.Scan(&roomID, &messageID, &authorKind, &bodyJSON, &createdAt); err != nil {
			return nil, fmt.Errorf("messaging: 讀取最後訊息: %w", err)
		}
		var body messageBody
		if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
			return nil, fmt.Errorf("messaging: 解析最後訊息 %s: %w", messageID, err)
		}
		parsed, err := time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return nil, fmt.Errorf("messaging: 解析最後訊息時間 %s: %w", messageID, err)
		}
		result[roomID] = protocol.RoomLastMessage{
			ID:         messageID,
			AuthorKind: authorKind,
			Preview:    messagePreview(body.Text),
			CreatedAt:  parsed.UTC(),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("messaging: 讀取最後訊息: %w", err)
	}
	return result, nil
}

func (s *Service) resolveRoomWorkspaceVersion(ctx context.Context, p protocol.Principal, workspaceVersion string) (string, error) {
	if workspaceVersion != "" {
		return s.workspaceVersion(ctx, p.UserID, workspaceVersion)
	}
	freezer, ok := s.workspaces.(workspaceFreezer)
	if !ok {
		return "", fmt.Errorf("%w: 缺少預設空工作區版本", ErrInvalidRequest)
	}
	workspace, err := freezer.FreezeWorkspace(ctx, p, defaultEmptyWorkspace)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var protoErr *protocol.Error
		if errors.As(err, &protoErr) {
			return "", err
		}
		return "", fmt.Errorf("%w: 無法取得空工作區版本", ErrNotFound)
	}
	if workspace.Version == "" || (workspace.OwnerUserID != "" && workspace.OwnerUserID != p.UserID) {
		return "", fmt.Errorf("%w: 空工作區版本不可用", ErrNotFound)
	}
	return workspace.Version, nil
}

func (s *Service) publishRoomCreated(ctx context.Context, ownerID, roomID string) error {
	if s.events == nil {
		return nil
	}
	payload, err := bus.MarshalPayload(bus.RoomCreatedEvent{RoomID: roomID})
	if err != nil {
		return fmt.Errorf("messaging: 序列化 room.created: %w", err)
	}
	event, err := bus.NewEvent(bus.RoomCreated, []string{ownerID}, payload)
	if err != nil {
		return fmt.Errorf("messaging: 建立 room.created: %w", err)
	}
	if err := s.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("messaging: 發出 room.created: %w", err)
	}
	return nil
}

func (s *Service) publishRoomUpdated(ctx context.Context, ownerID, roomID string) error {
	if s.events == nil {
		return nil
	}
	payload, err := bus.MarshalPayload(bus.RoomUpdatedEvent{RoomID: roomID})
	if err != nil {
		return fmt.Errorf("messaging: 序列化 room.updated: %w", err)
	}
	event, err := bus.NewEvent(bus.RoomUpdated, []string{ownerID}, payload)
	if err != nil {
		return fmt.Errorf("messaging: 建立 room.updated: %w", err)
	}
	if err := s.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("messaging: 發出 room.updated: %w", err)
	}
	return nil
}
