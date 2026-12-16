package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchcheckAssemblyUsesProductionChecks(t *testing.T) {
	root := contractRepo(t)
	command := exec.Command("go", "-C", filepath.Join(root, "spikes"), "run",
		"github.com/ihsieh31/alca-bots/server/tools/archcheck",
		"-root", root, "-stage", "M1", "-checks", "all",
		"-base", "stage/M0", "-mode", "local")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("archcheck 應乾淨通過，得到 %v\n%s", err, output)
	}
	text := string(output)
	if strings.Contains(text, "FAIL") {
		t.Fatalf("archcheck 輸出含失敗訊息:\n%s", text)
	}
}

func TestArchcheckDetectsRegisterRoute(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server/internal/edge/gateway")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	routes := []routeContract{{Method: "GET", Path: "/me"}}
	if findings := checkRouteCapabilities(root, routes); len(findings) == 0 {
		t.Fatal("尚未註冊路由時應有 finding")
	}
	source := `package gateway
func register(g *Gateway) {
	g.Register("GET", "/api/v1/me", "", nil)
}
`
	if err := os.WriteFile(filepath.Join(dir, "routes.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if findings := checkRouteCapabilities(root, routes); len(findings) != 0 {
		t.Fatalf("Register 函式註冊的路由應被偵測，得到 %+v", findings)
	}
}
