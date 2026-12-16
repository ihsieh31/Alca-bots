package contextpack

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const historyBatchSize = 512

// Build 回傳固定完整內容的 Snapshot；M1 僅支援 normal 模式。
func (b *Builder) Build(ctx context.Context, in BuildInput) (protocol.Snapshot, error) {
	if !isNormalMode(in) {
		return protocol.Snapshot{}, ErrNotAvailable
	}
	if in.OwnerUserID == "" || in.RunID == "" || in.BotID == "" || in.RoomID == "" ||
		in.TriggerMessageID == "" || in.WorkspaceVersion == "" || in.TriggerSeq <= 0 {
		return protocol.Snapshot{}, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_request"}
	}

	bot, err := b.bots.Get(ctx, in.OwnerUserID, in.BotID)
	if err != nil {
		return protocol.Snapshot{}, fmt.Errorf("contextpack: 查詢 bot: %w", err)
	}
	persona, err := b.bots.ReadPersona(ctx, in.OwnerUserID, in.BotID)
	if err != nil {
		return protocol.Snapshot{}, fmt.Errorf("contextpack: 讀取 persona: %w", err)
	}
	if _, err := b.policies.Effective(ctx, in.OwnerUserID); err != nil {
		return protocol.Snapshot{}, fmt.Errorf("contextpack: 查詢政策: %w", err)
	}
	workspace, err := b.library.Workspace(ctx, in.OwnerUserID, in.WorkspaceVersion)
	if err != nil {
		return protocol.Snapshot{}, fmt.Errorf("contextpack: 查詢工作區: %w", err)
	}

	trigger, history, err := b.triggerHistory(ctx, in)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	if EstimateTokens(trigger.Text) > historyTokenBudget {
		return protocol.Snapshot{}, ErrInputTooLarge
	}

	memoryText, err := b.readMemory(ctx, in)
	if err != nil {
		return protocol.Snapshot{}, err
	}
	userText, err := b.readFile(ctx, in, "library/private/USER.md")
	if err != nil {
		return protocol.Snapshot{}, err
	}
	teamText, err := b.readFile(ctx, in, "library/team/TEAM.md")
	if err != nil {
		return protocol.Snapshot{}, err
	}
	if strings.TrimSpace(teamText) == "" {
		teamText = b.teamText
	}

	rules, err := templatesFS.ReadFile("templates/normal.md")
	if err != nil {
		return protocol.Snapshot{}, fmt.Errorf("contextpack: 讀取平台規則: %w", err)
	}
	catalogText, err := b.catalog.Catalog(ctx, in.OwnerUserID, in.BotID)
	if err != nil {
		return protocol.Snapshot{}, fmt.Errorf("contextpack: 讀取工具目錄: %w", err)
	}
	sections := []section{
		{name: "平台規則", text: string(rules)},
		{name: "工具目錄", text: catalogText},
	}
	fixed := fixedTotals(sections)
	if fixed.Total > 2400 {
		slog.Warn("contextpack: 平台固定內容超過上限",
			"module", "contextpack", "user_id", in.OwnerUserID, "run_id", in.RunID,
			"code", "fixed_token_budget_exceeded",
			"rules", fixed.Rules, "catalog", fixed.Catalog,
			"tools", fixed.Tools, "skills", fixed.Skills, "total", fixed.Total)
	}

	instruction := renderInstruction(bot, persona, userText, teamText, memoryText, sections)
	return protocol.Snapshot{
		OwnerUserID:        in.OwnerUserID,
		RunID:              in.RunID,
		TriggerMessageID:   in.TriggerMessageID,
		WorkspaceVersion:   workspace.Version,
		BotVersion:         bot.InstructionVersion,
		InstructionVersion: "m1",
		FromSeq:            history[0].Seq,
		ToSeq:              in.TriggerSeq,
		Bundle: protocol.Bundle{
			InstructionFiles: map[string][]byte{claudeInstruction: []byte(instruction)},
			AppendPrompt:     "",
			Input:            buildInputParts(history, trigger),
			SkillDirs:        []string{},
			FixedTokens:      fixed,
		},
	}, nil
}

func isNormalMode(in BuildInput) bool {
	return strings.TrimSpace(in.WorkspaceVersion) != "" && !strings.Contains(in.WorkspaceVersion, ":")
}

type section struct {
	name string
	text string
}

func fixedTotals(sections []section) protocol.FixedTokens {
	var fixed protocol.FixedTokens
	for _, s := range sections {
		tokens := EstimateTokens(s.text)
		switch s.name {
		case "平台規則":
			fixed.Rules = tokens
		case "工具目錄":
			fixed.Catalog = tokens
		case "平台 MCP 工具定義":
			fixed.Tools = tokens
		case "平台 skills 描述":
			fixed.Skills = tokens
		}
	}
	fixed.Total = fixed.Rules + fixed.Catalog + fixed.Tools + fixed.Skills
	return fixed
}

func renderInstruction(bot protocol.Bot, persona, userText, teamText, memoryText string, sections []section) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "# 身分\nbot: %s\n擁有者: %s\n\n", bot.Name, bot.OwnerID)
	builder.WriteString("# persona\n")
	builder.WriteString(persona)
	builder.WriteString("\n\n# USER\n")
	builder.WriteString(userText)
	builder.WriteString("\n\n# TEAM\n")
	builder.WriteString(teamText)
	builder.WriteString("\n\n# memory\n")
	builder.WriteString(memoryText)
	builder.WriteString("\n\n# 房間資訊\n本次執行為一對一對話。\n")
	for _, s := range sections {
		if s.text == "" {
			continue
		}
		fmt.Fprintf(&builder, "\n# %s\n%s\n", s.name, s.text)
	}
	return builder.String()
}

func (b *Builder) triggerHistory(ctx context.Context, in BuildInput) (protocol.Message, []protocol.Message, error) {
	messages, err := b.messages.HistoryThrough(ctx, in.OwnerUserID, in.RoomID, in.TriggerSeq, historyBatchSize)
	if err != nil {
		return protocol.Message{}, nil, fmt.Errorf("contextpack: 查詢歷史: %w", err)
	}
	trigger, ok := findTrigger(messages, in.TriggerMessageID, in.TriggerSeq)
	if !ok {
		more, err := b.messages.HistoryThrough(ctx, in.OwnerUserID, in.RoomID, in.TriggerSeq, len(messages)+historyBatchSize)
		if err != nil {
			return protocol.Message{}, nil, fmt.Errorf("contextpack: 補查歷史: %w", err)
		}
		messages = more
		trigger, ok = findTrigger(messages, in.TriggerMessageID, in.TriggerSeq)
	}
	if !ok {
		return protocol.Message{}, nil, ErrNotFound
	}

	sort.SliceStable(messages, func(i, j int) bool { return messages[i].Seq < messages[j].Seq })
	selected := []protocol.Message{}
	used := 0
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if message.Seq > in.TriggerSeq || message.ID == in.TriggerMessageID {
			continue
		}
		tokens := EstimateTokens(message.Text)
		if used+tokens > historyTokenBudget {
			break
		}
		selected = append([]protocol.Message{message}, selected...)
		used += tokens
	}
	return trigger, append(selected, trigger), nil
}

func findTrigger(messages []protocol.Message, id string, seq int64) (protocol.Message, bool) {
	for _, message := range messages {
		if message.ID == id && message.Seq == seq {
			return message, true
		}
	}
	return protocol.Message{}, false
}

func buildInputParts(history []protocol.Message, trigger protocol.Message) []protocol.InputPart {
	var builder strings.Builder
	for _, message := range history {
		fmt.Fprintf(&builder, "[%d] %s: %s\n", message.Seq, message.AuthorID, message.Text)
	}
	return []protocol.InputPart{
		{Kind: "history", Text: builder.String()},
		{Kind: "trigger", Text: trigger.Text},
	}
}

func (b *Builder) readMemory(ctx context.Context, in BuildInput) (string, error) {
	data, err := b.library.ReadBotFile(ctx, in.OwnerUserID, in.BotID, "memory.md")
	if isMissing(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("contextpack: 讀取記憶: %w", err)
	}
	if len(data) <= memoryByteLimit {
		return string(data), nil
	}
	limit := memoryByteLimit
	for limit > 0 && !utf8.RuneStart(data[limit]) {
		limit--
	}
	return string(data[:limit]) + "\n記憶已達上限，請整理。", nil
}

func (b *Builder) readFile(ctx context.Context, in BuildInput, logical string) (string, error) {
	reader, err := b.library.Open(ctx, b.principal, in.OwnerUserID, logical)
	if isMissing(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("contextpack: 讀取 %s: %w", logical, err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("contextpack: 讀取 %s: %w", logical, err)
	}
	return string(data), nil
}
