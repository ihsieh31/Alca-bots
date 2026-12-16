package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func loadImportFixture(t *testing.T) []listedPackage {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", "imports.json"))
	if err != nil {
		t.Fatalf("讀取 imports 測資: %v", err)
	}
	var fixture struct {
		Packages []listedPackage `json:"packages"`
	}
	if err := json.Unmarshal(content, &fixture); err != nil {
		t.Fatalf("解析 imports 測資: %v", err)
	}
	return fixture.Packages
}

func TestImportDirectionRejectsUpwardAndSibling(t *testing.T) {
	var upward, sibling, foundation, hostFake bool
	for _, pkg := range loadImportFixture(t) {
		for _, dep := range pkg.Deps {
			finding := checkDependency(pkg.ImportPath, dep)
			if finding == nil {
				continue
			}
			switch finding.Code {
			case "DOMAIN_LAYER":
				if pkg.ImportPath == serverModule+"/internal/domain/files" {
					upward = true
				}
				if pkg.ImportPath == serverModule+"/internal/domain/bots" && dep == serverModule+"/internal/domain/messaging" {
					sibling = true
				}
			case "FOUNDATION_IMPORT":
				foundation = true
			case "FAKE_DEPENDENCY":
				hostFake = true
			}
		}
	}
	if !upward {
		t.Error("應擋下 files 匯入上一層 orchestrator")
	}
	if !sibling {
		t.Error("應擋下 bots 匯入上一層 messaging")
	}
	if !foundation {
		t.Error("應擋下 foundation 互相匯入")
	}
	if hostFake {
		t.Error("foundation 檢查不應處理 hosttests 的假程式")
	}
}

func TestOrchestratorAllowlist(t *testing.T) {
	forbidden := serverModule + "/internal/domain/sharing"
	finding := checkDependency(serverModule+"/internal/domain/orchestrator", forbidden)
	if finding == nil || finding.Code != "ORCHESTRATOR_ALLOWLIST" {
		t.Fatalf("orchestrator 匯入 sharing 應被 allowlist 擋下，得到 %+v", finding)
	}
	allowed := serverModule + "/internal/domain/governance"
	if finding := checkDependency(serverModule+"/internal/domain/orchestrator", allowed); finding != nil {
		t.Fatalf("orchestrator 匯入 governance 應通過，得到 %+v", finding)
	}
	if finding := checkDependency(serverModule+"/internal/domain/orchestrator", serverModule+"/internal/domain/bots/schema"); finding != nil {
		t.Fatalf("同模組子套件不應被 allowlist 擋下，得到 %+v", finding)
	}
}

func TestHostDependencyRejectsFake(t *testing.T) {
	packages := []listedPackage{{
		ImportPath: serverModule + "/hosttests",
		Deps:       []string{serverModule + "/internal/fakes/engine"},
	}}
	var findings []Finding
	seen := map[string]bool{}
	for _, pkg := range packages {
		seen[pkg.ImportPath] = true
		for _, dep := range pkg.Deps {
			if reason := fakeReason(dep); reason != "" {
				findings = append(findings, Finding{Code: "FAKE_DEPENDENCY", File: pkg.ImportPath, Message: reason})
			}
		}
	}
	if len(findings) != 1 {
		t.Fatalf("hosttests 依賴 fakes 應產生一筆 Finding，得到 %+v", findings)
	}
	if !isProductPackage(serverModule + "/hosttests") {
		t.Error("hosttests 應視為產品套件接受檢查")
	}
	if _, err := os.Stat(filepath.Join("testdata", "events.md")); err != nil {
		t.Fatalf("事件測資不存在: %v", err)
	}
}
