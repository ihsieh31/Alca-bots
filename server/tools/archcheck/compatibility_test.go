package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishedMigrationChangedFails(t *testing.T) {
	root := compatRepo(t, true)
	result := compareWithTestBaseline(t, root, "", "testdata/compatibility-breaking.json")
	if !hasCode(result.Findings, "SCHEMA_BREAKING") {
		t.Fatalf("新增 published 欄位應擋下，得到 %+v", result.Findings)
	}
	if !hasCode(result.Findings, "MANUAL_REVIEW") {
		t.Fatalf("欄位定義語意變化應列 manual_review，得到 %+v", result.Findings)
	}
}

func TestBreakingContractRequiresAllArtifacts(t *testing.T) {
	root := compatRepo(t, true)
	result := compareWithTestBaseline(t, root, "", "testdata/compatibility-breaking.json")
	for _, code := range []string{"CONTRACT_BREAKING", "BREAKING_LABEL", "BREAKING_PR_BODY"} {
		if !hasCode(result.Findings, code) {
			t.Errorf("缺少 %s，得到 %+v", code, result.Findings)
		}
	}
}

func TestBreakingContractArtifactsPassWithMetadata(t *testing.T) {
	root := compatRepo(t, true)
	labels := testDataPath(t, "labels.json")
	body := filepath.Join(root, "pr-body.txt")
	if err := os.WriteFile(body, []byte("migration: 新增 tenant_id 並 Backfill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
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
	root := compatRepo(t, true)
	result := compareWithTestBaseline(t, root, "", "testdata/core-change.json")
	for _, code := range []string{"CORE_DECISION", "CORE_CODEOWNER", "CORE_REVIEW"} {
		if !hasCode(result.Findings, code) {
			t.Errorf("核心機制差異缺少 %s，得到 %+v", code, result.Findings)
		}
	}
	labels := testDataPath(t, "labels.json")
	result = compareWithTestBaseline(t, root, labels, "testdata/core-change.json")
	if hasCode(result.Findings, "CORE_REVIEW") {
		t.Fatalf("使用者核准後不應再報缺少審查，得到 %+v", result.Findings)
	}
}

func TestMissingBaselineDoesNotPass(t *testing.T) {
	root := compatRepo(t, true)
	show := isolatedGitShow(t, root)
	result := checkCompatibility(context.Background(), root, "stage/does-not-exist", "", "testdata/compatibility.json", show)
	if !hasCode(result.Findings, "BASELINE_MISSING") {
		t.Fatalf("標籤不存在必須回 baseline_missing，不能退回 HEAD，得到 %+v", result.Findings)
	}
	result = checkCompatibility(context.Background(), root, "", "", "testdata/compatibility.json", show)
	if !hasCode(result.Findings, "BASELINE_MISSING") {
		t.Fatalf("空標籤不得靜默通過，得到 %+v", result.Findings)
	}
}

func TestM0EmptyProductBaseline(t *testing.T) {
	root := compatRepo(t, false)
	show := isolatedGitShow(t, root)
	result := checkCompatibility(context.Background(), root, "stage/M0", "", "testdata/compatibility.json", show)
	if len(result.Findings) != 0 {
		t.Fatalf("M0 無產品契約時應通過，得到 %+v", result.Findings)
	}
	if len(result.Notices) != 1 || !strings.Contains(result.Notices[0], "尚無已發佈的產品契約") {
		t.Fatalf("M0 無產品契約時應輸出說明，得到 %+v", result.Notices)
	}
}

func TestM1BaselineStillChecksCompatibility(t *testing.T) {
	root := compatRepo(t, true)
	show := isolatedGitShow(t, root)
	result := checkCompatibility(context.Background(), root, "stage/M1", "", testDataPath(t, "compatibility-breaking.json"), show)
	if !hasCode(result.Findings, "SCHEMA_BREAKING") || !hasCode(result.Findings, "CONTRACT_BREAKING") {
		t.Fatalf("M1 有產品契約時仍須比對，得到 %+v", result.Findings)
	}
}

func compatRepo(t *testing.T, withProductContracts bool) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	runGit(t, root, "config", "user.name", "archcheck test")
	runGit(t, root, "config", "user.email", "archcheck@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# archcheck fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if withProductContracts {
		baseline := testDataPath(t, "baseline.json")
		target := filepath.Join(root, "server/tools/archcheck/testdata/baseline.json")
		writeTestFile(t, target, baseline)
		runGit(t, root, "add", "README.md", "server/tools/archcheck/testdata/baseline.json")
	} else {
		runGit(t, root, "add", "README.md")
	}
	runGit(t, root, "commit", "-qm", "fixture")
	tag := "stage/M0"
	if withProductContracts {
		tag = "stage/M1"
	}
	runGit(t, root, "tag", tag)
	return root
}

func isolatedGitShow(t *testing.T, root string) gitShowFunc {
	t.Helper()
	return func(ctx context.Context, gitRoot, ref, path string) ([]byte, error) {
		if gitRoot != root {
			return nil, fmt.Errorf("非預期的 git root %q", gitRoot)
		}
		return gitShowAtRef(ctx, gitRoot, ref, path)
	}
}

func testDataPath(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestFile(t *testing.T, target, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
}

func hasCode(findings []Finding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}

func compareWithTestBaseline(t *testing.T, root, labelsFile, snapshot string) compatibilityResult {
	t.Helper()
	base, err := os.ReadFile(testDataPath(t, "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return compareWithBaseline(root, labelsFile, absolute, base)
}
