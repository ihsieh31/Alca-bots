// Command archcheck 驗證 M1 的匯入方向、事件身分與測試替身限制。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Finding 是一筆架構檢查結果。
type Finding struct {
	Code    string
	File    string
	Message string
}

func main() {
	root := flag.String("root", "..", "repo 根目錄")
	stage := flag.String("stage", "M1", "要檢查的階段")
	checks := flag.String("checks", "imports,events,fakes", "要執行的檢查，逗號分隔")
	flag.Parse()

	rootPath, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析 root: %v\n", err)
		os.Exit(2)
	}
	ctx := context.Background()
	var findings []Finding
	for _, check := range splitChecks(*checks) {
		switch check {
		case "imports":
			findings = append(findings, CheckImports(ctx, rootPath)...)
		case "events":
			findings = append(findings, CheckEvents(rootPath, *stage)...)
		case "fakes":
			findings = append(findings, CheckFakes(ctx, rootPath)...)
		default:
			fmt.Fprintf(os.Stderr, "未知檢查 %q（可用：imports、events、fakes）\n", check)
			os.Exit(2)
		}
	}
	for _, finding := range findings {
		fmt.Fprintf(os.Stdout, "%s %s: %s\n", finding.Code, finding.File, finding.Message)
	}
	if len(findings) > 0 {
		os.Exit(1)
	}
}

func splitChecks(value string) []string {
	seen := map[string]bool{}
	var checks []string
	for _, item := range strings.Split(value, ",") {
		check := strings.TrimSpace(item)
		if check == "" || seen[check] {
			continue
		}
		seen[check] = true
		checks = append(checks, check)
	}
	return checks
}
