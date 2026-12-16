package governance_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestUsageReceiptDeduplicates(t *testing.T) {
	svc, _, db := newTestService(t)
	ctx := context.Background()

	record := protocol.UsageRecord{
		ReceiptID:  "rcp_usage_1",
		UserID:     "usr_1",
		BotID:      "bot_1",
		Source:     "own_claude_sub",
		Model:      "claude-sonnet-4",
		Purpose:    "normal",
		Runs:       1,
		RunSeconds: 120,
		TokensIn:   100,
		TokensOut:  50,
	}
	for range 3 {
		if err := svc.RecordUsage(ctx, record); err != nil {
			t.Fatalf("RecordUsage: %v", err)
		}
	}

	receipts, err := svc.Receipts(ctx, "", 10)
	if err != nil {
		t.Fatalf("Receipts: %v", err)
	}
	if len(receipts) != 1 || receipts[0].ID != record.ReceiptID {
		t.Fatalf("收據 = %+v，期望只有一筆 %s", receipts, record.ReceiptID)
	}
	var stored protocol.UsageRecord
	if err := json.Unmarshal(receipts[0].DetailJSON, &stored); err != nil {
		t.Fatalf("解析收據 payload: %v", err)
	}
	if stored.Runs != 1 || stored.RunSeconds != 120 || stored.TokensIn != 100 || stored.TokensOut != 50 {
		t.Fatalf("收據 payload = %+v", stored)
	}

	updated := record
	updated.ReceiptID = "rcp_usage_2"
	updated.Runs = 2
	updated.RunSeconds = 60
	updated.TokensIn = 25
	updated.TokensOut = 10
	if err := svc.RecordUsage(ctx, updated); err != nil {
		t.Fatalf("RecordUsage 第二筆: %v", err)
	}
	receipts, err = svc.Receipts(ctx, record.ReceiptID, 10)
	if err != nil {
		t.Fatalf("Receipts after: %v", err)
	}
	if len(receipts) != 1 || receipts[0].ID != updated.ReceiptID {
		t.Fatalf("after 分頁 = %+v", receipts)
	}

	var runs, seconds, tokensIn, tokensOut int
	counts := []*int{&runs, &seconds, &tokensIn, &tokensOut}
	rows, err := db.Read(ctx).QueryContext(ctx,
		`SELECT runs, run_seconds, tokens_in, tokens_out FROM governance_usage
		 WHERE user_id = ? AND bot_id = ? AND credential_source = ? AND model = ? AND purpose = ?`,
		record.UserID, record.BotID, record.Source, record.Model, record.Purpose)
	if err != nil {
		t.Fatalf("查詢用量: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("沒有累加用量列")
	}
	if err := rows.Scan(counts[0], counts[1], counts[2], counts[3]); err != nil {
		t.Fatalf("掃描用量: %v", err)
	}
	if runs != 3 || seconds != 180 || tokensIn != 125 || tokensOut != 60 {
		t.Fatalf("累加結果 = runs:%d seconds:%d in:%d out:%d，期望 3/180/125/60", runs, seconds, tokensIn, tokensOut)
	}
}
