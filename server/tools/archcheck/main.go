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
	checks := flag.String("checks", "all", "要執行的檢查，逗號分隔或 all")
	base := flag.String("base", "stage/M0", "相容性比對的上一個階段標籤")
	labelsFile := flag.String("labels-file", "", "PR labels JSON 本機檔")
	prBodyFile := flag.String("pr-body-file", "", "PR 說明本機檔")
	mode := flag.String("mode", "local", "執行模式：local 或 ci")
	flag.Parse()

	rootPath, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析 root: %v\n", err)
		os.Exit(2)
	}
	ctx := context.Background()
	var findings []Finding
	selected := splitChecks(*checks)
	if contains(selected, "all") {
		selected = []string{"imports", "events", "fakes", "compatibility", "contracts"}
	}
	if *mode == "ci" && (*labelsFile == "" || *prBodyFile == "") {
		findings = append(findings, Finding{Code: "PR_METADATA", File: "PR", Message: "CI 模式需要 labels-file 與 pr-body-file"})
	}
	if *prBodyFile != "" {
		if _, err := os.Stat(*prBodyFile); err != nil {
			findings = append(findings, Finding{Code: "PR_METADATA", File: *prBodyFile, Message: err.Error()})
		}
	}
	for _, check := range selected {
		switch check {
		case "imports":
			findings = append(findings, CheckImports(ctx, rootPath)...)
		case "events":
			findings = append(findings, CheckEvents(rootPath, *stage)...)
		case "fakes":
			findings = append(findings, CheckFakes(ctx, rootPath)...)
		case "compatibility":
			findings = append(findings, CheckCompatibility(ctx, rootPath, *base, *labelsFile)...)
		case "contracts":
			findings = append(findings, CheckContracts(rootPath, *stage)...)
		default:
			fmt.Fprintf(os.Stderr, "未知檢查 %q（可用：all、imports、events、fakes、compatibility、contracts）\n", check)
			os.Exit(2)
		}
	}
	if contains(selected, "compatibility") && *mode == "local" {
		fmt.Fprintln(os.Stdout, "INFO LOCAL: label 與 codeowner 核准尚未檢查，local 模式只列待外部 metadata")
	}
	if contains(selected, "contracts") {
		fmt.Fprintln(os.Stdout, "INFO CONTRACTS: SQL/JSON 語意與真錄製正確性須由 codeowner 人工確認")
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
