package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const serverModule = "github.com/ihsieh31/alca-bots/server"

var foundationPackages = []string{
	"store", "bus", "audit", "vault", "host",
}

var domainLayers = map[string]int{
	"identity": 1, "governance": 1, "scheduler": 1,
	"files": 2, "credentials": 2, "notify": 2, "browser": 2,
	"bots": 3, "connectors": 3, "sandbox": 3, "policy": 3,
	"messaging": 4, "sharing": 4,
	"contextpack": 5, "engine": 5,
	"orchestrator": 6,
}

var orchestratorAllowlist = map[string]bool{
	"identity": true, "bots": true, "messaging": true,
	"contextpack": true, "engine": true, "governance": true,
}

type listedPackage struct {
	ImportPath string   `json:"ImportPath"`
	Deps       []string `json:"Deps"`
	Error      *struct {
		Err string `json:"Err"`
	} `json:"Error"`
}

// CheckImports 用 go list -deps 驗證分層、foundation 隔離與 orchestrator allowlist。
func CheckImports(ctx context.Context, root string) []Finding {
	packages, err := listPackages(ctx, root, false)
	if err != nil {
		return []Finding{{Code: "IMPORT_LIST", File: "server", Message: err.Error()}}
	}
	hostPackages, err := listPackages(ctx, root, true)
	if err != nil {
		return []Finding{{Code: "IMPORT_LIST", File: "server/hosttests", Message: err.Error()}}
	}
	packages = append(packages, hostPackages...)
	sort.Slice(packages, func(i, j int) bool { return packages[i].ImportPath < packages[j].ImportPath })

	var findings []Finding
	seen := map[string]bool{}
	for _, pkg := range packages {
		if seen[pkg.ImportPath] {
			continue
		}
		seen[pkg.ImportPath] = true
		if pkg.Error != nil && pkg.Error.Err != "" {
			findings = append(findings, Finding{Code: "IMPORT_LIST", File: pkg.ImportPath, Message: pkg.Error.Err})
		}
		source := packageFile(pkg.ImportPath)
		for _, dep := range pkg.Deps {
			found := checkDependency(pkg.ImportPath, dep)
			if found != nil {
				found.File = source
				findings = append(findings, *found)
			}
		}
	}
	return findings
}

func checkDependency(from, to string) *Finding {
	fromFoundation, fromFoundationName := internalPackage(from, "foundation")
	toFoundation, toFoundationName := internalPackage(to, "foundation")
	if fromFoundation && toFoundation && from != to {
		return &Finding{
			Code:    "FOUNDATION_IMPORT",
			Message: fmt.Sprintf("foundation/%s 不得匯入 foundation/%s", fromFoundationName, toFoundationName),
		}
	}
	fromDomainOk, fromDomain := internalPackage(from, "domain")
	toDomainOk, toDomain := internalPackage(to, "domain")
	if !fromDomainOk || !toDomainOk || from == to {
		return nil
	}
	fromLayer, fromKnown := domainLayers[fromDomain]
	toLayer, toKnown := domainLayers[toDomain]
	if !fromKnown || !toKnown {
		return &Finding{Code: "UNKNOWN_MODULE", Message: fmt.Sprintf("未登记的领域模组 %q", toDomain)}
	}
	if toLayer > fromLayer || (toLayer == fromLayer && fromDomain != toDomain) {
		return &Finding{
			Code:    "DOMAIN_LAYER",
			Message: fmt.Sprintf("%s（層 %d）不得匯入 %s（層 %d）", fromDomain, fromLayer, toDomain, toLayer),
		}
	}
	if fromDomain == "orchestrator" && !orchestratorAllowlist[toDomain] {
		return &Finding{
			Code:    "ORCHESTRATOR_ALLOWLIST",
			Message: fmt.Sprintf("orchestrator 不得匯入 %s", toDomain),
		}
	}
	return nil
}

func listPackages(ctx context.Context, root string, host bool) ([]listedPackage, error) {
	repoRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("解析 root: %w", err)
	}
	args := []string{"-C", filepath.Join(repoRoot, "spikes"), "list", "-deps", "-json"}
	if host {
		args = append(args, "-tags", "host")
	}
	args = append(args, serverModule+"/...")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = repoRoot
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	var packages []listedPackage
	decoder := json.NewDecoder(strings.NewReader(string(output)))
	for decoder.More() {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); err != nil {
			return nil, fmt.Errorf("解析 go list 輸出: %w", err)
		}
		packages = append(packages, pkg)
	}
	return packages, nil
}

func internalPackage(importPath, kind string) (bool, string) {
	prefix := serverModule + "/internal/" + kind + "/"
	if !strings.HasPrefix(importPath, prefix) {
		return false, ""
	}
	name := strings.TrimPrefix(importPath, prefix)
	if index := strings.IndexByte(name, '/'); index >= 0 {
		name = name[:index]
	}
	return name != "", name
}

func packageFile(importPath string) string {
	relative := strings.TrimPrefix(importPath, serverModule+"/")
	return filepath.Join("server", filepath.FromSlash(relative))
}
