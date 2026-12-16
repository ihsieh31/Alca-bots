package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type contractTable struct {
	Section string
	Header  []string
	Rows    [][]string
}

type routeContract struct {
	Method     string
	Path       string
	Capability string
}

type contractFinding struct {
	Code    string
	File    string
	Message string
}

var capabilityPattern = regexp.MustCompile(`[a-z]+\.[a-z_]+`)
var protocolStructPattern = regexp.MustCompile(`(?s)type (\w+) struct \{(.*?)\n\}`)
var tsInterfacePattern = regexp.MustCompile(`(?s)export interface (\w+) \{(.*?)\n\}`)
var secretPattern = regexp.MustCompile(`(?i)(bearer\s+[a-z0-9._-]{8,}|sk-[a-z0-9]{12,}|/Users/[^ \t"]+|/home/[^ \t"]+)`)

// CheckContracts 檢查 HTTP/RPC 能力宣告、C1 前後端一致性、錄製中繼資料與 R/P/H 對應。
func CheckContracts(root, stage string) []Finding {
	findings := checkContracts(root, stage)
	return findingsToFinding(findings)
}

func checkContracts(root, stage string) []contractFinding {
	var findings []contractFinding
	clientPath := filepath.Join(root, "docs/contracts/client-api.md")
	tables, err := parseContractTables(clientPath)
	if err != nil {
		return []contractFinding{{Code: "CONTRACT_PARSE", File: "docs/contracts/client-api.md", Message: err.Error()}}
	}
	routes, routeFindings := parseRoutes(tables)
	findings = append(findings, routeFindings...)
	findings = append(findings, checkRouteCapabilities(root, routes)...)
	findings = append(findings, checkProtocolAgreement(root)...)
	findings = append(findings, checkRecordings(root)...)
	findings = append(findings, checkStageCases(root, stage)...)
	return findings
}

func findingsToFinding(values []contractFinding) []Finding {
	result := make([]Finding, 0, len(values))
	for _, value := range values {
		result = append(result, Finding{Code: value.Code, File: value.File, Message: value.Message})
	}
	return result
}

func parseContractTables(path string) ([]contractTable, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tables []contractTable
	section := ""
	var current *contractTable
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			section = strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			current = nil
			continue
		}
		if !strings.HasPrefix(trimmed, "|") {
			if current != nil {
				tables = append(tables, *current)
				current = nil
			}
			continue
		}
		cells := splitTableRow(trimmed)
		if isSeparator(cells) {
			continue
		}
		if current == nil {
			current = &contractTable{Section: section, Header: cells}
			continue
		}
		if len(cells) != len(current.Header) {
			current.Rows = append(current.Rows, cells)
			continue
		}
		current.Rows = append(current.Rows, cells)
	}
	if current != nil {
		tables = append(tables, *current)
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("找不到以標題與欄名組成的契約表")
	}
	return tables, nil
}

func splitTableRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return parts
}

func isSeparator(cells []string) bool {
	if len(cells) == 0 {
		return true
	}
	for _, cell := range cells {
		if strings.Trim(cell, "-: ") != "" {
			return false
		}
	}
	return true
}

func columnIndex(header []string, name string) int {
	for index, value := range header {
		if value == name {
			return index
		}
	}
	return -1
}

func parseRoutes(tables []contractTable) ([]routeContract, []contractFinding) {
	var routes []routeContract
	var findings []contractFinding
	for _, table := range tables {
		methodIndex := columnIndex(table.Header, "方法")
		pathIndex := columnIndex(table.Header, "路徑")
		if pathIndex < 0 {
			pathIndex = columnIndex(table.Header, "路由")
		}
		verbIndex := columnIndex(table.Header, "HTTP 方法")
		if pathIndex < 0 || (methodIndex < 0 && verbIndex < 0) {
			continue
		}
		if methodIndex < 0 {
			methodIndex = verbIndex
		}
		capabilityIndex := columnIndex(table.Header, "能力")
		for _, row := range table.Rows {
			if len(row) <= pathIndex {
				continue
			}
			method := strings.ToUpper(row[methodIndex])
			path := row[pathIndex]
			if !strings.HasPrefix(path, "/") {
				continue
			}
			capability := ""
			if capabilityIndex >= 0 && len(row) > capabilityIndex {
				if match := capabilityPattern.FindString(row[capabilityIndex]); match != "" {
					capability = match
				}
			}
			routes = append(routes, routeContract{Method: method, Path: path, Capability: capability})
		}
	}
	if len(routes) == 0 {
		findings = append(findings, contractFinding{Code: "MANUAL_REVIEW", File: "docs/contracts/client-api.md", Message: "HTTP 路由表缺少固定的方法/路徑欄名，需 codeowner 人工核對"})
	}
	return routes, findings
}

func checkRouteCapabilities(root string, routes []routeContract) []contractFinding {
	sourceFiles, err := goFiles(filepath.Join(root, "server/internal/edge/gateway"))
	if err != nil {
		return []contractFinding{{Code: "HTTP_SCAN", File: "server/internal/edge/gateway", Message: err.Error()}}
	}
	allStrings := map[string]struct{}{}
	for _, file := range sourceFiles {
		fileSet := token.NewFileSet()
		parsed, err := parser.ParseFile(fileSet, file, nil, 0)
		if err != nil {
			return []contractFinding{{Code: "HTTP_SCAN", File: relative(root, file), Message: err.Error()}}
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				if value, err := strconv.Unquote(literal.Value); err == nil {
					allStrings[value] = struct{}{}
				}
			}
			return true
		})
	}
	var findings []contractFinding
	for _, route := range routes {
		entry := fmt.Sprintf("%s %q", route.Method, route.Path)
		// 契約表以 /api/v1 為基底寫相對路徑；gateway 註冊的是完整路徑。
		path := strings.SplitN(route.Path, "?", 2)[0]
		_, registered := allStrings[path]
		if !registered {
			_, registered = allStrings["/api/v1"+path]
		}
		if !registered {
			findings = append(findings, contractFinding{Code: "HTTP_ROUTE_MISSING", File: "server/internal/edge/gateway", Message: fmt.Sprintf("契約路由 %s 未在 gateway 註冊", entry)})
			continue
		}
		if route.Capability != "" {
			if _, ok := allStrings[route.Capability]; !ok {
				findings = append(findings, contractFinding{Code: "HTTP_CAPABILITY", File: "server/internal/edge/gateway", Message: fmt.Sprintf("路由 %s 缺少能力宣告 %s", entry, route.Capability)})
			}
		}
	}
	return findings
}

func strconvQuote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func checkProtocolAgreement(root string) []contractFinding {
	goSource, err := os.ReadFile(filepath.Join(root, "server/pkg/protocol/types.go"))
	if err != nil {
		return []contractFinding{{Code: "C1_SOURCE", File: "server/pkg/protocol/types.go", Message: err.Error()}}
	}
	tsSource, err := os.ReadFile(filepath.Join(root, "web/src/protocol/types.ts"))
	if err != nil {
		return []contractFinding{{Code: "C1_SOURCE", File: "web/src/protocol/types.ts", Message: err.Error()}}
	}
	goTypes := map[string]map[string]struct{}{}
	for _, match := range protocolStructPattern.FindAllStringSubmatch(string(goSource), -1) {
		fields := map[string]struct{}{}
		for _, tag := range regexp.MustCompile("json:\"([a-z][a-z0-9_]*)").FindAllStringSubmatch(match[2], -1) {
			fields[tag[1]] = struct{}{}
		}
		goTypes[match[1]] = fields
	}
	tsTypes := map[string]map[string]struct{}{}
	for _, match := range tsInterfacePattern.FindAllStringSubmatch(string(tsSource), -1) {
		fields := map[string]struct{}{}
		for _, line := range strings.Split(match[2], "\n") {
			line = strings.TrimSpace(line)
			if index := strings.Index(line, ":"); index > 0 {
				name := strings.Trim(strings.Fields(line[:index])[0], "?")
				fields[name] = struct{}{}
			}
		}
		tsTypes[match[1]] = fields
	}
	var findings []contractFinding
	for typeName, fields := range goTypes {
		tsFields, ok := tsTypes[typeName]
		if !ok {
			findings = append(findings, contractFinding{Code: "C1_MISSING_TYPE", File: "web/src/protocol/types.ts", Message: fmt.Sprintf("C1 型別 %s 缺少 TS 定義", typeName)})
			continue
		}
		for field := range fields {
			if _, ok := tsFields[field]; !ok {
				findings = append(findings, contractFinding{Code: "C1_MISMATCH", File: "web/src/protocol/types.ts", Message: fmt.Sprintf("%s.%s 的 Go JSON tag 與 TS 欄位不一致", typeName, field)})
			}
		}
	}
	return findings
}

func checkRecordings(root string) []contractFinding {
	pattern := filepath.Join(root, "server", "internal", "domain", "engine", "adapters", "claude", "testdata", "recorded", "*.jsonl")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return []contractFinding{{Code: "RECORDING_SCAN", File: "server/internal/domain/engine/adapters/claude/testdata/recorded", Message: err.Error()}}
	}
	if len(files) == 0 {
		return []contractFinding{{Code: "RECORDING_NEEDS_HOST", File: "server/internal/domain/engine/adapters/claude/testdata/recorded", Message: "尚無真錄製檔；host 案例未執行，不能視為通過"}}
	}
	var findings []contractFinding
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			findings = append(findings, contractFinding{Code: "RECORDING_READ", File: relative(root, file), Message: err.Error()})
			continue
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) == 0 || !strings.HasPrefix(lines[0], "{") {
			findings = append(findings, contractFinding{Code: "RECORDING_METADATA", File: relative(root, file), Message: "錄製檔第一行必須是 metadata JSON 物件"})
			continue
		}
		var metadata map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &metadata); err != nil {
			findings = append(findings, contractFinding{Code: "RECORDING_METADATA", File: relative(root, file), Message: "metadata 不是有效 JSON"})
			continue
		}
		for _, key := range []string{"version", "tool", "date", "os"} {
			if value, ok := metadata[key]; !ok || fmt.Sprint(value) == "" {
				findings = append(findings, contractFinding{Code: "RECORDING_METADATA", File: relative(root, file), Message: fmt.Sprintf("metadata 缺少 %s", key)})
			}
		}
		if secretPattern.Match(data) {
			findings = append(findings, contractFinding{Code: "RECORDING_SECRET", File: relative(root, file), Message: "錄製檔含疑似 token 或私人路徑"})
		}
	}
	return findings
}

func checkStageCases(root, stage string) []contractFinding {
	testingPath := filepath.Join(root, "docs/TESTING.md")
	data, err := os.ReadFile(testingPath)
	if err != nil {
		return []contractFinding{{Code: "STAGE_CASES", File: "docs/TESTING.md", Message: err.Error()}}
	}
	var findings []contractFinding
	relevant := map[string]string{
		"R": "CI 狀態案例 R/P1",
		"P": "CI 狀態案例 R/P1",
		"H": "真機案例 H",
	}
	for prefix, description := range relevant {
		if !strings.Contains(string(data), prefix+"1 ") {
			findings = append(findings, contractFinding{Code: "STAGE_CASE_MISSING", File: "docs/TESTING.md", Message: fmt.Sprintf("%s 缺少 %s1 案例", stage, description)})
		}
	}
	var hostFiles []string
	walkErr := filepath.WalkDir(filepath.Join(root, "server/hosttests"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), "_test.go") {
			hostFiles = append(hostFiles, path)
		}
		return nil
	})
	if walkErr != nil || len(hostFiles) == 0 {
		findings = append(findings, contractFinding{Code: "HOST_TAGS", File: "server/hosttests", Message: "找不到 host build tag 的案例程式"})
		return findings
	}
	for _, file := range hostFiles {
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if !strings.Contains(string(content), "//go:build host") {
			findings = append(findings, contractFinding{Code: "HOST_TAGS", File: relative(root, file), Message: "host 案例缺少 //go:build host"})
		}
		if strings.Contains(string(content), "internal/fakes") || strings.Contains(string(content), "fakeEngine") {
			findings = append(findings, contractFinding{Code: "HOST_FAKE", File: relative(root, file), Message: "host 案例不得使用假引擎或測試替身取代真程式"})
		}
	}
	return findings
}
