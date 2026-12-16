package contextpack_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/contextpack"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type fakeBots struct {
	bot      protocol.Bot
	persona  string
	getOwner string
}

func (f *fakeBots) Get(_ context.Context, ownerID, botID string) (protocol.Bot, error) {
	f.getOwner = ownerID
	bot := f.bot
	bot.ID = botID
	bot.OwnerID = ownerID
	return bot, nil
}

func (f *fakeBots) ReadPersona(_ context.Context, _, _ string) (string, error) {
	return f.persona, nil
}

type fakeMessages struct {
	messages []protocol.Message
}

func (f *fakeMessages) HistoryThrough(_ context.Context, _, roomID string, through int64, limit int) ([]protocol.Message, error) {
	selected := []protocol.Message{}
	for _, message := range f.messages {
		if message.RoomID != roomID {
			continue
		}
		if message.Seq <= through {
			selected = append(selected, message)
		}
		if len(selected) >= limit {
			break
		}
	}
	return selected, nil
}

type fakeLibrary struct {
	workspaces   map[string]protocol.Workspace
	botFiles     map[string][]byte
	files        map[string]string
	workspaceKey string
}

func newFakeLibrary() *fakeLibrary {
	return &fakeLibrary{
		workspaces: map[string]protocol.Workspace{},
		botFiles:   map[string][]byte{},
		files:      map[string]string{},
	}
}

func (f *fakeLibrary) Workspace(_ context.Context, ownerID, version string) (protocol.Workspace, error) {
	f.workspaceKey = ownerID + ":" + version
	workspace, ok := f.workspaces[version]
	if !ok {
		return protocol.Workspace{}, errors.New("workspace not found")
	}
	return workspace, nil
}

func (f *fakeLibrary) ReadBotFile(_ context.Context, _, _, name string) ([]byte, error) {
	data, ok := f.botFiles[name]
	if !ok {
		return nil, &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	return data, nil
}

func (f *fakeLibrary) Open(_ context.Context, _ protocol.Principal, _, logical string) (io.ReadCloser, error) {
	text, ok := f.files[logical]
	if !ok {
		return nil, &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

type fakePolicies struct{}

func (fakePolicies) Effective(_ context.Context, _ string) (protocol.Policy, error) {
	return protocol.Policy{}, nil
}

type fakeCatalog struct {
	text string
}

func (f *fakeCatalog) Catalog(_ context.Context, _, _ string) (string, error) {
	return f.text, nil
}

func newBuilder() (*contextpack.Builder, *fakeBots, *fakeMessages, *fakeLibrary) {
	bots := &fakeBots{bot: protocol.Bot{Name: "測試 bot", InstructionVersion: "m1-1"}, persona: "你是測試 bot。"}
	messages := &fakeMessages{}
	library := newFakeLibrary()
	library.workspaces["ver-1"] = protocol.Workspace{Version: "ver-1", OwnerUserID: "u-A"}
	catalog := &fakeCatalog{text: "alca.files,alca.rooms"}
	return contextpack.New(bots, messages, library, fakePolicies{}, catalog, "團隊共通資訊"), bots, messages, library
}

func input() contextpack.BuildInput {
	return contextpack.BuildInput{
		OwnerUserID:      "u-A",
		RunID:            "run-1",
		BotID:            "bot-A",
		RoomID:           "room-A",
		TriggerMessageID: "msg-2",
		WorkspaceVersion: "ver-1",
		TriggerSeq:       2,
	}
}

func instructionText(t *testing.T, snapshot protocol.Snapshot) string {
	t.Helper()
	data, ok := snapshot.Bundle.InstructionFiles["CLAUDE.md"]
	if !ok {
		t.Fatal("缺少 CLAUDE.md")
	}
	return string(data)
}

func TestSnapshotAExcludesB(t *testing.T) {
	builder, _, messages, _ := newBuilder()
	messages.messages = []protocol.Message{
		{ID: "msg-1", OwnerUserID: "u-A", RoomID: "room-A", Text: "A 的資料", Seq: 1},
		{ID: "msg-2", OwnerUserID: "u-A", RoomID: "room-A", Text: "B 尚未送出", Seq: 2},
	}
	in := BuildInput()
	in.RoomID = "room-A"
	in.TriggerMessageID = "msg-1"
	in.TriggerSeq = 1
	snapshot, err := builder.Build(context.Background(), in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	text := snapshot.Bundle.Input[0].Text + snapshot.Bundle.Input[1].Text
	if strings.Contains(text, "B 尚未送出") {
		t.Fatal("A 的快照不可包含較晚的 B 訊息")
	}
}

func BuildInput() contextpack.BuildInput {
	in := input()
	in.RoomID = "room-B"
	return in
}

func TestSnapshotUsesMessageWorkspaceVersion(t *testing.T) {
	builder, _, messages, library := newBuilder()
	messages.messages = []protocol.Message{
		{ID: "msg-2", OwnerUserID: "u-A", RoomID: "room-A", Text: "觸發", Seq: 2, WorkspaceVersion: "ver-1"},
	}
	library.workspaces["ver-from-message"] = protocol.Workspace{Version: "ver-from-message", OwnerUserID: "u-A"}
	in := input()
	in.WorkspaceVersion = "ver-from-message"

	snapshot, err := builder.Build(context.Background(), in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if snapshot.WorkspaceVersion != "ver-from-message" || library.workspaceKey != "u-A:ver-from-message" {
		t.Fatalf("R2: 未使用訊息帶的 workspace version: %+v, %s", snapshot, library.workspaceKey)
	}
}

func TestTriggerNotTruncatedAtHistoryBudget(t *testing.T) {
	builder, _, messages, _ := newBuilder()
	longTrigger := strings.Repeat("觸", 8*1024+1)
	messages.messages = []protocol.Message{
		{ID: "msg-2", OwnerUserID: "u-A", RoomID: "room-A", Text: longTrigger, Seq: 2},
	}

	_, err := builder.Build(context.Background(), input())
	if !errors.Is(err, contextpack.ErrInputTooLarge) {
		t.Fatalf("超大 trigger 應回 input_too_large，得到 %v", err)
	}

	acceptable := strings.Repeat("a", 8*1024)
	messages.messages[0].Text = acceptable
	snapshot, err := builder.Build(context.Background(), input())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if snapshot.Bundle.Input[1].Text != acceptable {
		t.Fatal("trigger 遭截斷")
	}
}

func TestMemoryUTF8Limit(t *testing.T) {
	builder, _, messages, library := newBuilder()
	messages.messages = []protocol.Message{{ID: "msg-2", OwnerUserID: "u-A", RoomID: "room-A", Text: "觸發", Seq: 2}}
	memory := strings.Repeat("記", 8*1024) + "尾"
	library.botFiles["memory.md"] = []byte(memory)

	snapshot, err := builder.Build(context.Background(), input())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	text := instructionText(t, snapshot)
	if !strings.Contains(text, "記憶已達上限") {
		t.Fatal("超過上限的記憶應附整理提示")
	}
	if strings.Contains(text, "尾") {
		t.Fatal("超出 8KiB 的記憶內容不得留下")
	}
}

func TestFixedBudgetAndNoDuplicatePrompt(t *testing.T) {
	builder, bots, messages, _ := newBuilder()
	bots.persona = "persona-secret"
	messages.messages = []protocol.Message{{ID: "msg-2", OwnerUserID: "u-A", RoomID: "room-A", Text: "觸發", Seq: 2}}

	snapshot, err := builder.Build(context.Background(), input())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	text := instructionText(t, snapshot)
	if strings.Count(text, "persona-secret") != 1 {
		t.Fatal("persona 只能出現一次")
	}
	if strings.Count(text, "你是 Alca 平台上的 bot") != 1 {
		t.Fatal("平台規則只能出現一次")
	}
	if snapshot.Bundle.AppendPrompt != "" {
		t.Fatal("固定內容不得重複放進 AppendPrompt")
	}
	fixed := snapshot.Bundle.FixedTokens
	if fixed.Total != fixed.Rules+fixed.Catalog+fixed.Tools+fixed.Skills {
		t.Fatalf("固定 token 合計不正確: %+v", fixed)
	}
	if fixed.Rules > 600 || fixed.Catalog > 800 || fixed.Tools > 600 || fixed.Skills > 400 || fixed.Total > 2400 {
		t.Fatalf("固定內容超過上限: %+v", fixed)
	}
	t.Logf("FixedTokens rules=%d catalog=%d tools=%d skills=%d total=%d", fixed.Rules, fixed.Catalog, fixed.Tools, fixed.Skills, fixed.Total)
}

func TestUnsupportedModeNotAvailable(t *testing.T) {
	builder, _, _, _ := newBuilder()
	in := BuildInput()
	in.WorkspaceVersion = "ver-1:guest"
	_, err := builder.Build(context.Background(), in)
	if !errors.Is(err, contextpack.ErrNotAvailable) {
		t.Fatalf("guest 模式應回 not_available，實際 %v", err)
	}
}
