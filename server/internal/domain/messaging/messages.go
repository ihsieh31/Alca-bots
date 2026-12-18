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

const selectMessageColumns = `id, owner_user_id, room_id, seq, client_id, author_kind, author_id, kind, body_json, mentions_json, run_id, workspace_version, request_hash, created_at`

// messagePreview 把訊息轉成單行純文字摘要，最多 140 個 rune。
func messagePreview(text string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		default:
			return r
		}
	}, strings.TrimSpace(text))
	runes := []rune(cleaned)
	if len(runes) > 140 {
		return string(runes[:140])
	}
	return cleaned
}

type messageBody struct {
	Text string `json:"text"`
}

type messageRequestHashInput struct {
	Text             string `json:"text"`
	WorkspaceVersion string `json:"workspace_version"`
}

type finalRequestHashInput struct {
	BotID string `json:"bot_id"`
	Text  string `json:"text"`
}

type messageRecord struct {
	ID               string
	OwnerUserID      string
	RoomID           string
	ClientID         string
	AuthorKind       string
	AuthorID         string
	Kind             string
	Text             string
	Mentions         []string
	RunID            string
	WorkspaceVersion string
	Seq              int64
	RequestHash      string
	CreatedAt        time.Time
}

func (record messageRecord) message() protocol.Message {
	return protocol.Message{
		ID:               record.ID,
		OwnerUserID:      record.OwnerUserID,
		RoomID:           record.RoomID,
		ClientID:         record.ClientID,
		AuthorKind:       record.AuthorKind,
		AuthorID:         record.AuthorID,
		Kind:             record.Kind,
		Text:             record.Text,
		RunID:            record.RunID,
		WorkspaceVersion: record.WorkspaceVersion,
		Seq:              record.Seq,
		CreatedAt:        record.CreatedAt,
	}
}

func scanMessage(scanner interface{ Scan(...any) error }) (messageRecord, error) {
	var record messageRecord
	var bodyJSON, mentionsJSON, createdAt string
	var runID sql.NullString
	if err := scanner.Scan(
		&record.ID,
		&record.OwnerUserID,
		&record.RoomID,
		&record.Seq,
		&record.ClientID,
		&record.AuthorKind,
		&record.AuthorID,
		&record.Kind,
		&bodyJSON,
		&mentionsJSON,
		&runID,
		&record.WorkspaceVersion,
		&record.RequestHash,
		&createdAt,
	); err != nil {
		return messageRecord{}, err
	}
	var body messageBody
	if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
		return messageRecord{}, fmt.Errorf("messaging: 解析訊息內容 %s: %w", record.ID, err)
	}
	record.Text = body.Text
	if err := json.Unmarshal([]byte(mentionsJSON), &record.Mentions); err != nil {
		return messageRecord{}, fmt.Errorf("messaging: 解析訊息 mentions %s: %w", record.ID, err)
	}
	if record.Mentions == nil {
		record.Mentions = []string{}
	}
	if runID.Valid {
		record.RunID = runID.String
	}
	parsed, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return messageRecord{}, fmt.Errorf("messaging: 解析訊息時間 %s: %w", record.ID, err)
	}
	record.CreatedAt = parsed.UTC()
	return record, nil
}

func messageByClientID(ctx context.Context, q rowQuerier, ownerID, roomID, clientID string) (messageRecord, error) {
	return scanMessage(q.QueryRowContext(ctx,
		`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND client_id = ?`,
		ownerID, roomID, clientID,
	))
}

func messageByID(ctx context.Context, q rowQuerier, ownerID, roomID, messageID string) (messageRecord, error) {
	return scanMessage(q.QueryRowContext(ctx,
		`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND id = ?`,
		ownerID, roomID, messageID,
	))
}

// mentionResolver is installed by the M2 group entry point only.
type mentionResolver func(context.Context, *sql.Tx, protocol.Room, string, string) ([]string, error)

// Post 寫入使用者訊息；同 client_id 重送比對原始 text 與可選 workspace_version。
func (s *Service) Post(ctx context.Context, p protocol.Principal, roomID string, msg protocol.NewMessage) (protocol.Message, error) {
	return s.post(ctx, p, roomID, msg, nil)
}

func (s *Service) post(ctx context.Context, p protocol.Principal, roomID string, msg protocol.NewMessage, resolve mentionResolver) (protocol.Message, error) {
	if strings.TrimSpace(p.UserID) == "" || strings.TrimSpace(roomID) == "" {
		return protocol.Message{}, fmt.Errorf("%w: 缺少使用者或房間", ErrInvalidRequest)
	}
	if strings.TrimSpace(msg.ClientID) == "" {
		return protocol.Message{}, fmt.Errorf("%w: 缺少請求鍵", ErrInvalidRequest)
	}
	if strings.TrimSpace(msg.Text) == "" {
		return protocol.Message{}, fmt.Errorf("%w: 訊息內容不可為空", ErrInvalidRequest)
	}
	requestHash, err := sha256JSON(messageRequestHashInput{Text: msg.Text, WorkspaceVersion: msg.WorkspaceVersion})
	if err != nil {
		return protocol.Message{}, err
	}

	// 先查重送，再驗新 version；房間版本變動不影響原訊息的重送。
	if existing, err := messageByClientID(ctx, s.db.Read(ctx), p.UserID, roomID, msg.ClientID); err == nil {
		if existing.RequestHash != requestHash {
			return protocol.Message{}, fmt.Errorf("%w: 相同請求鍵帶有不同內容", ErrConflict)
		}
		return existing.message(), nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return protocol.Message{}, fmt.Errorf("messaging: 查詢訊息: %w", err)
	}

	if room, err := roomByID(ctx, s.db.Read(ctx), p.UserID, roomID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return protocol.Message{}, ErrNotFound
		}
		return protocol.Message{}, fmt.Errorf("messaging: 查詢房間: %w", err)
	} else if room.Kind == "group" && resolve == nil {
		return protocol.Message{}, ErrNotFound
	}

	resolvedVersion := ""
	if msg.WorkspaceVersion != "" {
		resolvedVersion, err = s.workspaceVersion(ctx, p.UserID, msg.WorkspaceVersion)
		if err != nil {
			return protocol.Message{}, err
		}
	}
	var mentions []string
	if resolve == nil {
		mentions = s.mentionsForText(ctx, p.UserID, msg.Text)
	}
	bodyJSON, err := json.Marshal(messageBody{Text: msg.Text})
	if err != nil {
		return protocol.Message{}, fmt.Errorf("messaging: 序列化訊息內容: %w", err)
	}
	messageID, err := protocol.NewID("msg")
	if err != nil {
		return protocol.Message{}, fmt.Errorf("messaging: 產生訊息識別碼: %w", err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	var record messageRecord
	var created, roomUpdated bool
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		if existing, err := messageByClientID(ctx, tx, p.UserID, roomID, msg.ClientID); err == nil {
			if existing.RequestHash != requestHash {
				return fmt.Errorf("%w: 相同請求鍵帶有不同內容", ErrConflict)
			}
			record = existing
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("messaging: 查詢訊息: %w", err)
		}
		room, err := roomByID(ctx, tx, p.UserID, roomID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("messaging: 查詢房間: %w", err)
		}
		if resolve != nil {
			mentions, err = resolve(ctx, tx, room, "", msg.Text)
			if err != nil {
				return err
			}
		}
		if mentions == nil {
			mentions = []string{}
		}
		mentionsJSON, err := json.Marshal(mentions)
		if err != nil {
			return fmt.Errorf("messaging: 序列化 mentions: %w", err)
		}
		targetVersion := room.WorkspaceVersion
		if msg.WorkspaceVersion != "" {
			targetVersion = resolvedVersion
		}
		seq := room.LastSeq + 1
		if msg.WorkspaceVersion != "" && targetVersion != room.WorkspaceVersion {
			if _, err := tx.ExecContext(ctx,
				`UPDATE messaging_rooms SET last_seq = ?, workspace_version = ? WHERE owner_id = ? AND id = ? AND archived_at IS NULL`,
				seq, targetVersion, p.UserID, roomID,
			); err != nil {
				return fmt.Errorf("messaging: 更新房間序號: %w", err)
			}
			roomUpdated = true
		} else {
			if _, err := tx.ExecContext(ctx,
				`UPDATE messaging_rooms SET last_seq = ? WHERE owner_id = ? AND id = ? AND archived_at IS NULL`,
				seq, p.UserID, roomID,
			); err != nil {
				return fmt.Errorf("messaging: 更新房間序號: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messaging_messages(id, owner_user_id, room_id, seq, client_id, author_kind, author_id, kind, body_json, mentions_json, run_id, chain_id, workspace_version, request_hash, created_at, edited_at)
			VALUES(?, ?, ?, ?, ?, 'user', ?, 'text', ?, ?, NULL, NULL, ?, ?, ?, NULL)`,
			messageID, p.UserID, roomID, seq, msg.ClientID, p.UserID, string(bodyJSON), string(mentionsJSON), targetVersion, requestHash, now.Format(time.RFC3339),
		); err != nil {
			return fmt.Errorf("messaging: 寫入訊息: %w", err)
		}
		record = messageRecord{
			ID:               messageID,
			OwnerUserID:      p.UserID,
			RoomID:           roomID,
			ClientID:         msg.ClientID,
			AuthorKind:       "user",
			AuthorID:         p.UserID,
			Kind:             "text",
			Text:             msg.Text,
			Mentions:         mentions,
			WorkspaceVersion: targetVersion,
			Seq:              seq,
			RequestHash:      requestHash,
			CreatedAt:        now,
		}
		created = true
		return nil
	})
	if err != nil {
		return protocol.Message{}, err
	}
	if created {
		// 同一交易的多個事件由同一個 goroutine 依固定順序同步發佈；bus 不保證跨事件類型的訂閱端順序。
		if roomUpdated {
			if err := s.publishRoomUpdated(ctx, p.UserID, roomID); err != nil {
				return protocol.Message{}, err
			}
		}
		if err := s.publishMessageCreated(ctx, p.UserID, record); err != nil {
			return protocol.Message{}, err
		}
	}
	return record.message(), nil
}

// History 回傳呼叫者房間中 before 之前的最近 limit 則訊息，依 seq 遞增排序。
func (s *Service) History(ctx context.Context, p protocol.Principal, roomID string, before int64, limit int) ([]protocol.Message, error) {
	if strings.TrimSpace(p.UserID) == "" || strings.TrimSpace(roomID) == "" {
		return nil, ErrNotFound
	}
	if _, err := roomByID(ctx, s.db.Read(ctx), p.UserID, roomID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("messaging: 查詢房間: %w", err)
	}
	limit = normalizeLimit(limit, defaultHistoryLimit)
	var (
		rows *sql.Rows
		err  error
	)
	if before > 0 {
		rows, err = s.db.Read(ctx).QueryContext(ctx,
			`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND seq < ? ORDER BY seq DESC LIMIT ?`,
			p.UserID, roomID, before, limit,
		)
	} else {
		rows, err = s.db.Read(ctx).QueryContext(ctx,
			`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? ORDER BY seq DESC LIMIT ?`,
			p.UserID, roomID, limit,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("messaging: 查詢訊息: %w", err)
	}
	defer rows.Close()
	return collectMessages(rows, true)
}

// Since 回傳 after 之後的訊息，依 seq 遞增排序；供 orchestrator 增量補查。
func (s *Service) Since(ctx context.Context, ownerID, roomID string, after int64, limit int) ([]protocol.Message, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" {
		return []protocol.Message{}, nil
	}
	limit = normalizeLimit(limit, defaultInternalLimit)
	rows, err := s.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?`,
		ownerID, roomID, after, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("messaging: 查詢訊息: %w", err)
	}
	defer rows.Close()
	return collectMessages(rows, false)
}

// HistoryThrough 回傳 seq 不超過 through 的最近 limit 則訊息，含 through，依 seq 遞增排序。
func (s *Service) HistoryThrough(ctx context.Context, ownerID, roomID string, through int64, limit int) ([]protocol.Message, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" || through <= 0 {
		return []protocol.Message{}, nil
	}
	limit = normalizeLimit(limit, defaultInternalLimit)
	rows, err := s.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND seq <= ? ORDER BY seq DESC LIMIT ?`,
		ownerID, roomID, through, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("messaging: 查詢訊息: %w", err)
	}
	defer rows.Close()
	return collectMessages(rows, true)
}

// Responders 決定這則訊息該由哪些 bot 回應；M1 只有 dm，bot/system 訊息不觸發回覆。
func (s *Service) Responders(ctx context.Context, ownerID, roomID, messageID string) ([]string, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" || strings.TrimSpace(messageID) == "" {
		return nil, ErrNotFound
	}
	message, err := messageByID(ctx, s.db.Read(ctx), ownerID, roomID, messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("messaging: 查詢訊息: %w", err)
	}
	room, err := roomByID(ctx, s.db.Read(ctx), ownerID, roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("messaging: 查詢房間: %w", err)
	}
	if message.AuthorKind != "user" {
		return []string{}, nil
	}
	switch room.Kind {
	case "dm":
		if room.LeadBotID == "" {
			return []string{}, nil
		}
		return []string{room.LeadBotID}, nil
	default:
		return []string{}, nil
	}
}

// PostFinal 以固定鍵 run:<id>:final 寫入 bot 最終回覆；同鍵同內容重送回原訊息。
func (s *Service) PostFinal(ctx context.Context, ownerID, roomID, runID, botID, text string) (protocol.Message, error) {
	return s.postFinal(ctx, ownerID, roomID, runID, botID, text, nil, "")
}

func (s *Service) postFinal(ctx context.Context, ownerID, roomID, runID, botID, text string, resolve mentionResolver, triggerID string) (protocol.Message, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" || strings.TrimSpace(runID) == "" || strings.TrimSpace(botID) == "" {
		return protocol.Message{}, fmt.Errorf("%w: 缺少最終回覆必要欄位", ErrInvalidRequest)
	}
	clientID := "run:" + runID + ":final"
	requestHash, err := sha256JSON(finalRequestHashInput{BotID: botID, Text: text})
	if err != nil {
		return protocol.Message{}, err
	}
	if existing, err := messageByClientID(ctx, s.db.Read(ctx), ownerID, roomID, clientID); err == nil {
		if existing.RequestHash != requestHash {
			return protocol.Message{}, fmt.Errorf("%w: 相同最終回覆鍵帶有不同內容", ErrConflict)
		}
		return existing.message(), nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return protocol.Message{}, fmt.Errorf("messaging: 查詢最終回覆: %w", err)
	}

	bodyJSON, err := json.Marshal(messageBody{Text: text})
	if err != nil {
		return protocol.Message{}, fmt.Errorf("messaging: 序列化訊息內容: %w", err)
	}
	messageID, err := protocol.NewID("msg")
	if err != nil {
		return protocol.Message{}, fmt.Errorf("messaging: 產生訊息識別碼: %w", err)
	}
	now := time.Now().UTC().Truncate(time.Second)

	var record messageRecord
	var created bool
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		if existing, err := messageByClientID(ctx, tx, ownerID, roomID, clientID); err == nil {
			if existing.RequestHash != requestHash {
				return fmt.Errorf("%w: 相同最終回覆鍵帶有不同內容", ErrConflict)
			}
			record = existing
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("messaging: 查詢最終回覆: %w", err)
		}
		room, err := roomByID(ctx, tx, ownerID, roomID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("messaging: 查詢房間: %w", err)
		}
		if room.Kind == "group" && resolve == nil {
			return ErrNotFound
		}
		version := room.WorkspaceVersion
		if triggerID != "" {
			trigger, err := messageByID(ctx, tx, ownerID, roomID, triggerID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if trigger.WorkspaceVersion == "" {
				return ErrNotFound
			}
			version = trigger.WorkspaceVersion
		}
		mentions := []string{}
		if resolve != nil {
			mentions, err = resolve(ctx, tx, room, botID, text)
			if err != nil {
				return err
			}
		}
		if mentions == nil {
			mentions = []string{}
		}
		mentionsJSON, err := json.Marshal(mentions)
		if err != nil {
			return fmt.Errorf("messaging: 序列化 mentions: %w", err)
		}
		seq := room.LastSeq + 1
		if _, err := tx.ExecContext(ctx,
			`UPDATE messaging_rooms SET last_seq = ? WHERE owner_id = ? AND id = ? AND archived_at IS NULL`,
			seq, ownerID, roomID,
		); err != nil {
			return fmt.Errorf("messaging: 更新房間序號: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messaging_messages(id, owner_user_id, room_id, seq, client_id, author_kind, author_id, kind, body_json, mentions_json, run_id, chain_id, workspace_version, request_hash, created_at, edited_at)
			VALUES(?, ?, ?, ?, ?, 'bot', ?, 'text', ?, ?, ?, NULL, ?, ?, ?, NULL)`,
			messageID, ownerID, roomID, seq, clientID, botID, string(bodyJSON), string(mentionsJSON), runID, version, requestHash, now.Format(time.RFC3339),
		); err != nil {
			return fmt.Errorf("messaging: 寫入最終回覆: %w", err)
		}
		record = messageRecord{
			ID:               messageID,
			OwnerUserID:      ownerID,
			RoomID:           roomID,
			ClientID:         clientID,
			AuthorKind:       "bot",
			AuthorID:         botID,
			Kind:             "text",
			Text:             text,
			Mentions:         mentions,
			RunID:            runID,
			WorkspaceVersion: version,
			Seq:              seq,
			RequestHash:      requestHash,
			CreatedAt:        now,
		}
		created = true
		return nil
	})
	if err != nil {
		return protocol.Message{}, err
	}
	if created {
		if err := s.publishMessageCreated(ctx, ownerID, record); err != nil {
			return protocol.Message{}, err
		}
	}
	return record.message(), nil
}

// FinalByRun 以固定鍵查回指定 run 的最終回覆，供恢復流程補齊狀態。
func (s *Service) FinalByRun(ctx context.Context, ownerID, roomID, runID string) (protocol.Message, error) {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(roomID) == "" || strings.TrimSpace(runID) == "" {
		return protocol.Message{}, ErrNotFound
	}
	clientID := "run:" + runID + ":final"
	record, err := scanMessage(s.db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+selectMessageColumns+` FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND client_id = ? AND author_kind = 'bot' AND run_id = ?`,
		ownerID, roomID, clientID, runID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Message{}, ErrNotFound
	}
	if err != nil {
		return protocol.Message{}, fmt.Errorf("messaging: 查詢最終回覆: %w", err)
	}
	return record.message(), nil
}

func collectMessages(rows *sql.Rows, reverse bool) ([]protocol.Message, error) {
	messages := make([]protocol.Message, 0)
	for rows.Next() {
		record, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, record.message())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("messaging: 讀取訊息: %w", err)
	}
	if reverse {
		for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
			messages[i], messages[j] = messages[j], messages[i]
		}
	}
	return messages, nil
}

func (s *Service) mentionsForText(ctx context.Context, ownerID, text string) []string {
	if s.bots == nil || !strings.Contains(text, "@") {
		return []string{}
	}
	bot, err := s.bots.Main(ctx, ownerID)
	if err != nil || bot.ID == "" || bot.Name == "" {
		return []string{}
	}
	if strings.Contains(text, "@"+bot.Name) {
		return []string{bot.ID}
	}
	return []string{}
}

func (s *Service) publishMessageCreated(ctx context.Context, ownerID string, record messageRecord) error {
	if s.events == nil {
		return nil
	}
	mentions := record.Mentions
	if mentions == nil {
		mentions = []string{}
	}
	payload, err := bus.MarshalPayload(bus.MessageCreatedEvent{
		RoomID:    record.RoomID,
		MessageID: record.ID,
		Author:    record.AuthorID,
		Mentions:  mentions,
		ChainID:   "",
	})
	if err != nil {
		return fmt.Errorf("messaging: 序列化 message.created: %w", err)
	}
	event, err := bus.NewEvent(bus.MessageCreated, []string{ownerID}, payload)
	if err != nil {
		return fmt.Errorf("messaging: 建立 message.created: %w", err)
	}
	if err := s.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("messaging: 發出 message.created: %w", err)
	}
	return nil
}
