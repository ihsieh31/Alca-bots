package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishedMigrationChangedFails(t *testing.T) {
	root := compatRepo(t)
	result := compareWithTestBaseline(t, root, "", "testdata/compatibility-breaking.json")
	if !hasCode(result.Findings, "SCHEMA_BREAKING") {
		t.Fatalf("新增 published 欄位應擋下，得到 %+v", result.Findings)
	}
	if !hasCode(result.Findings, "MANUAL_REVIEW") {
		t.Fatalf("欄位定義語意變化應列 manual_review，得到 %+v", result.Findings)
	}
}

func TestBreakingContractRequiresAllArtifacts(t *testing.T) {
	root := compatRepo(t)
	result := compareWithTestBaseline(t, root, "", "testdata/compatibility-breaking.json")
	for _, code := range []string{"CONTRACT_BREAKING", "BREAKING_LABEL", "BREAKING_PR_BODY"} {
		if !hasCode(result.Findings, code) {
			t.Errorf("缺少 %s，得到 %+v", code, result.Findings)
		}
	}
}

func TestBreakingContractArtifactsPassWithMetadata(t *testing.T) {
	root := compatRepo(t)
	labels := filepath.Join("testdata", "labels.json")
	body := filepath.Join(root, "pr-body.txt")
	if err := os.WriteFile(body, []byte("migration: 新增 tenant_id 並 Backfill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(body) })
	result := compareWithTestBaseline(t, root, labels, "testdata/compatibility-breaking.json")
	if hasCode(result.Findings, "BREAKING_LABEL") || hasCode(result.Findings, "BREAKING_PR_BODY") {
		t.Fatalf("具備完整 metadata 不應再報缺少標籤或說明，得到 %+v", result.Findings)
	}
}

func TestParallelVersionNameRejected(t *testing.T) {
	current := compatibilityArtifacts{Names: []string{"UserService", "UserServiceV2", "newV2", "GET /api/v1/rooms_v2"}}
	findings := checkParallelNames(current)
	if len(findings) != 1 || findings[0].File != "UserServiceV2" {
		t.Fatalf("應擋下 UserServiceV2，得到 %+v", findings)
	}
	for _, finding := range findings {
		if finding.Code != "PARALLEL_NAME" {
			t.Errorf("非預期代碼 %s", finding.Code)
		}
	}
}

func TestNewConstructorAllowed(t *testing.T) {
	current := compatibilityArtifacts{Names: []string{"New", "NewClient", "NewStore", "UserService"}}
	if findings := checkParallelNames(current); len(findings) != 0 {
		t.Fatalf("建構子 New 不應被當成平行機制，得到 %+v", findings)
	}
}

func TestCoreChangeNeedsDecisionAndReview(t *testing.T) {
	root := compatRepo(t)
	result := compareWithTestBaseline(t, root, "", "testdata/core-change.json")
	for _, code := range []string{"CORE_DECISION", "CORE_CODEOWNER", "CORE_REVIEW"} {
		if !hasCode(result.Findings, code) {
			t.Errorf("核心機制差異缺少 %s，得到 %+v", code, result.Findings)
		}
	}
	labels := filepath.Join("testdata", "labels.json")
	result = compareWithTestBaseline(t, root, labels, "testdata/core-change.json")
	if hasCode(result.Findings, "CORE_REVIEW") {
		t.Fatalf("使用者核准後不應再報缺少審查，得到 %+v", result.Findings)
	}
}

func TestMissingBaselineDoesNotPass(t *testing.T) {
	root := compatRepo(t)
	if result := checkCompatibility(context.Background(), root, "stage/does-not-exist", "", "testdata/compatibility.json"); !hasCode(result.Findings, "BASELINE_MISSING") {
		t.Fatalf("標籤不存在必須回 baseline_missing，不能退回 HEAD，得到 %+v", result.Findings)
	}
	if result := checkCompatibility(context.Background(), root, "", "", "testdata/compatibility.json"); !hasCode(result.Findings, "BASELINE_MISSING") {
		t.Fatalf("空標籤不得靜默通過，得到 %+v", result.Findings)
	}
}

func TestM0EmptyProductBaseline(t *testing.T) {
	root := compatRepo(t)
	raw, err := os.ReadFile(filepath.Join(root, "server/tools/archcheck/testdata/baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var baseline compatibilityArtifacts
	if err := jsonUnmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "DROP TABLE") {
		t.Fatal("M0 基線不得含產品破壞性遷移")
	}
	result := compareWithTestBaseline(t, root, "", "testdata/compatibility.json")
	if hasCode(result.Findings, "SCHEMA_BREAKING") || hasCode(result.Findings, "BASELINE_MISSING") {
		t.Fatalf("M0 空產品基線不應誤報破壞，得到 %+v", result.Findings)
	}
}

func compatRepo(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

func hasCode(findings []Finding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func jsonUnmarshal(data []byte, target any) error {
	return json.Unmarshal(data, target)
}

func compareWithTestBaseline(t *testing.T, root, labelsFile, snapshot string) compatibilityResult {
	t.Helper()
	base, err := os.ReadFile(filepath.Join("testdata", "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return compareWithBaseline(root, labelsFile, absolute, base)
}
