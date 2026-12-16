package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestContractTablesByHeadingAndColumn(t *testing.T) {
	tables, err := parseContractTables(filepath.Join("testdata", "contracts.md"))
	if err != nil {
		t.Fatalf("解析契約測資: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("契約測資沒有表格")
	}
	routes, findings := parseRoutes(tables)
	if len(findings) != 0 {
		t.Fatalf("測資路由表應可解析，得到 %+v", findings)
	}
	if len(routes) != 1 || routes[0].Path != "/api/v1/rooms" || routes[0].Capability != "room.read" {
		t.Fatalf("路由解析不正確：%+v", routes)
	}
}

func TestContractHTTPCapabilityAndProtocolAgreement(t *testing.T) {
	root := contractRepo(t)
	routes := []routeContract{{Method: "GET", Path: "/api/v1/rooms", Capability: "room.read"}}
	findings := checkRouteCapabilities(root, routes)
	if len(findings) != 0 {
		t.Fatalf("已宣告路由與能力應通過，得到 %+v", findings)
	}
	if findings := checkProtocolAgreement(root); len(findings) != 0 {
		t.Fatalf("Go 與 TS C1 型別應一致，得到 %+v", findings)
	}
}

func TestContractRouteAllowsAPIPrefixAndQueryString(t *testing.T) {
	root := t.TempDir()
	gatewayDir := filepath.Join(root, "server/internal/edge/gateway")
	if err := os.MkdirAll(gatewayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := `package gateway
func register() {
	Register("GET", "/api/v1/runs", "room.read", nil)
	RegisterPublic("GET", "/api/v1/deliveries/{id}", nil)
}
`
	if err := os.WriteFile(filepath.Join(gatewayDir, "routes.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	routes := []routeContract{
		{Method: "GET", Path: "/runs?room_id=", Capability: "room.read"},
		{Method: "GET", Path: "/deliveries/{id}?name="},
	}
	if findings := checkRouteCapabilities(root, routes); len(findings) != 0 {
		t.Fatalf("相對路徑應可用完整 API 路徑註冊，得到 %+v", findings)
	}
}

func TestRecordingsRequireMetadata(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server/internal/domain/engine/adapters/claude/testdata/recorded")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sample.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"assistant\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	findings := checkRecordings(root)
	if len(findings) == 0 || findings[0].Code != "RECORDING_METADATA" {
		t.Fatalf("缺少 metadata 應列 finding，得到 %+v", findings)
	}
}

func TestRecordingsRejectSecrets(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server/internal/domain/engine/adapters/claude/testdata/recorded")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sample.jsonl")
	content := "{\"version\":\"1\",\"tool\":\"claude\",\"date\":\"2026-12-17\",\"os\":\"darwin\"}\n" +
		"{\"text\":\"token sk-abcdefghijklmnop\"}\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	findings := checkRecordings(root)
	if !contractHasCode(findings, "RECORDING_SECRET") {
		t.Fatalf("錄製檔含私密資料應擋下，得到 %+v", findings)
	}
}

func TestHostCasesNeedTagAndRealProgram(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server/hosttests")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/TESTING.md"), []byte("| R1 | M1 |\n| P1 | M1 |\n| H1 | M1 |\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fake_test.go")
	if err := os.WriteFile(path, []byte("//go:build host\npackage hosttests\nimport _ \"github.com/ihsieh31/alca-bots/server/internal/fakes/engine\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	findings := checkStageCases(root, "M1")
	if !contractHasCode(findings, "HOST_FAKE") {
		t.Fatalf("host 案例使用假引擎應擋下，得到 %+v", findings)
	}
}

func contractRepo(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

func contractHasCode(findings []contractFinding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}
