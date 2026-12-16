package main

import (
	"context"
	"fmt"
	"strings"
)

// CheckFakes 擋下产品与 host build 依赖测试替身的套件。
func CheckFakes(ctx context.Context, root string) []Finding {
	packages, err := listPackages(ctx, root, false)
	if err != nil {
		return []Finding{{Code: "FAKE_LIST", File: "server", Message: err.Error()}}
	}
	hostPackages, err := listPackages(ctx, root, true)
	if err != nil {
		return []Finding{{Code: "FAKE_LIST", File: "server/hosttests", Message: err.Error()}}
	}
	packages = append(packages, hostPackages...)
	var findings []Finding
	seen := map[string]bool{}
	for _, pkg := range packages {
		if seen[pkg.ImportPath] {
			continue
		}
		seen[pkg.ImportPath] = true
		if !isProductPackage(pkg.ImportPath) {
			continue
		}
		for _, dep := range pkg.Deps {
			if reason := fakeReason(dep); reason != "" {
				findings = append(findings, Finding{
					Code:    "FAKE_DEPENDENCY",
					File:    packageFile(pkg.ImportPath),
					Message: fmt.Sprintf("%s 不得依賴%s", pkg.ImportPath, reason),
				})
			}
		}
	}
	return findings
}

func isProductPackage(importPath string) bool {
	if !strings.HasPrefix(importPath, serverModule+"/") {
		return false
	}
	return !strings.HasSuffix(importPath, "_test") &&
		!strings.Contains(importPath, "/test") &&
		!strings.Contains(importPath, "testutil")
}

func fakeReason(importPath string) string {
	if strings.Contains(importPath, "/internal/fakes") {
		return fmt.Sprintf("internal/fakes（%s）", importPath)
	}
	if strings.HasSuffix(importPath, "_test") {
		return fmt.Sprintf("測試套件（%s）", importPath)
	}
	return ""
}
