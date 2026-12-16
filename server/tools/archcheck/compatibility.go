package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type compatibilityArtifacts struct {
	Migrations map[string]migrationArtifact `json:"migrations"`
	Exports    map[string]map[string]string `json:"exports"`
	API        apiArtifacts                 `json:"api"`
	Names      []string                     `json:"names"`
	Changes    []changeArtifact             `json:"changes"`
}

type migrationArtifact struct {
	Tables map[string]struct {
		Columns map[string]string `json:"columns"`
	} `json:"tables"`
}

type apiArtifacts struct {
	Routes   map[string]map[string]string `json:"routes"`
	RPC      map[string]map[string]string `json:"rpc"`
	Events   map[string]map[string]string `json:"events"`
	Protocol map[string]map[string]string `json:"protocol"`
}

type changeArtifact struct {
	Kind        string `json:"kind"`
	File        string `json:"file"`
	Description string `json:"description"`
	Name        string `json:"name"`
	Exists      string `json:"exists"`
}

type prMetadata struct {
	Labels  []string `json:"labels"`
	Reviews []struct {
		Author string `json:"author"`
		State  string `json:"state"`
	} `json:"reviews"`
}

type compatibilityResult struct {
	Findings       []Finding
	BaselineExists bool
	ManualReview   bool
	CoreChange     bool
	Notices        []string
}

// CheckCompatibility 比對上一個階段標籤的唯讀基準與目前 Snapshot，檢查已發佈契約的破壞性改動。
func CheckCompatibility(ctx context.Context, root, baseRef, labelsFile string) []Finding {
	result := checkCompatibility(ctx, root, baseRef, labelsFile, "server/tools/archcheck/testdata/compatibility.json", gitShowAtRef)
	for _, notice := range result.Notices {
		fmt.Fprintln(os.Stdout, notice)
	}
	return result.Findings
}

type gitShowFunc func(ctx context.Context, root, ref, path string) ([]byte, error)

func checkCompatibility(ctx context.Context, root, baseRef, labelsFile, snapshotPath string, show gitShowFunc) compatibilityResult {
	if baseRef == "" {
		return compatibilityResult{Findings: []Finding{{Code: "BASELINE_MISSING", File: baseRef, Message: "上一個階段標籤不得為空"}}}
	}
	baseJSON, err := show(ctx, root, baseRef, "server/tools/archcheck/testdata/baseline.json")
	if err != nil {
		if errors.Is(err, errBaselineRefMissing) {
			return compatibilityResult{Findings: []Finding{{Code: "BASELINE_MISSING", File: baseRef, Message: fmt.Sprintf("上一個階段標籤不存在（不退回 HEAD）: %v", err)}}}
		}
		if errors.Is(err, errBaselineFileMissing) {
			return compatibilityResult{Notices: []string{
				fmt.Sprintf("INFO COMPAT: %s 尚無已發佈的產品契約可比對，略過相容性 snapshot", baseRef),
			}}
		}
		return compatibilityResult{Findings: []Finding{{Code: "BASELINE_MISSING", File: baseRef, Message: fmt.Sprintf("讀取基線失敗（不退回 HEAD）: %v", err)}}}
	}
	return compareWithBaseline(root, labelsFile, snapshotPath, baseJSON)
}

func compareWithBaseline(root, labelsFile, snapshotPath string, baseJSON []byte) compatibilityResult {
	var result compatibilityResult
	currentPath := snapshotPath
	if !filepath.IsAbs(currentPath) {
		currentPath = filepath.Join(root, filepath.FromSlash(currentPath))
	}
	currentJSON, err := os.ReadFile(currentPath)
	if err != nil {
		return compatibilityResult{Findings: []Finding{{Code: "COMPAT_SNAPSHOT", File: currentPath, Message: err.Error()}}}
	}
	var baseline compatibilityArtifacts
	if err := json.Unmarshal(baseJSON, &baseline); err != nil {
		return compatibilityResult{Findings: []Finding{{Code: "BASELINE_MISSING", File: "baseline", Message: fmt.Sprintf("基線格式不正確: %v", err)}}}
	}
	current, err := decodeArtifacts(currentJSON)
	if err != nil {
		return compatibilityResult{Findings: []Finding{{Code: "COMPAT_SNAPSHOT", File: currentPath, Message: err.Error()}}}
	}
	result.BaselineExists = true
	metadata, metadataFindings := loadPRMetadata(labelsFile)
	result.Findings = append(result.Findings, metadataFindings...)
	result.Findings = append(result.Findings, compareArtifacts(root, baseline, current)...)
	result.Findings = append(result.Findings, checkParallelNames(current)...)
	result.Findings = append(result.Findings, checkChangeArtifacts(root, current.Changes, metadata)...)
	for _, change := range current.Changes {
		if change.Kind == "core" {
			result.CoreChange = true
		}
	}
	result.Findings = append(result.Findings, checkCoreReview(root, result.CoreChange, metadata)...)
	return result
}

func decodeArtifacts(data []byte) (compatibilityArtifacts, error) {
	var artifacts compatibilityArtifacts
	err := json.Unmarshal(data, &artifacts)
	return artifacts, err
}

var (
	errBaselineRefMissing  = errors.New("找不到上一個階段標籤")
	errBaselineFileMissing = errors.New("標籤中沒有產品契線基線")
)

func gitShowAtRef(ctx context.Context, root, ref, path string) ([]byte, error) {
	showCmd := exec.CommandContext(ctx, "git", "-C", root, "show", ref+":"+filepath.ToSlash(path))
	output, err := showCmd.Output()
	if err == nil {
		return output, nil
	}
	verifyCmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", "refs/tags/"+ref+"^{commit}")
	if verifyErr := verifyCmd.Run(); verifyErr != nil {
		return nil, fmt.Errorf("%w %q: %v", errBaselineRefMissing, ref, err)
	}
	return nil, fmt.Errorf("%w %s:%s: %v", errBaselineFileMissing, ref, filepath.ToSlash(path), err)
}

func loadPRMetadata(labelsFile string) (prMetadata, []Finding) {
	var metadata prMetadata
	if labelsFile == "" {
		return metadata, nil
	}
	data, err := os.ReadFile(labelsFile)
	if err != nil {
		return metadata, []Finding{{Code: "PR_METADATA", File: labelsFile, Message: err.Error()}}
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		var labels []string
		if json.Unmarshal(data, &labels) == nil {
			metadata.Labels = labels
		} else {
			return metadata, []Finding{{Code: "PR_METADATA", File: labelsFile, Message: "labels JSON 格式不正確"}}
		}
	}
	return metadata, nil
}

func compareArtifacts(root string, baseline, current compatibilityArtifacts) []Finding {
	var findings []Finding
	for path, oldSet := range baseline.Migrations {
		newSet, ok := current.Migrations[path]
		if !ok {
			findings = append(findings, Finding{Code: "MIGRATION_REMOVED", File: path, Message: "已 published 的 migration 不得移除"})
			continue
		}
		if content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path))); err == nil && strings.Contains(string(content), "DROP TABLE") {
			findings = append(findings, Finding{
				Code: "MANUAL_REVIEW", File: path,
				Message: "SQL 語意無法靜態判定，需 codeowner 人工確認既有資料遷移",
			})
		}
		for table, oldTable := range oldSet.Tables {
			newTable, ok := newSet.Tables[table]
			if !ok {
				findings = append(findings, Finding{Code: "SCHEMA_BREAKING", File: path, Message: fmt.Sprintf("已 published 的資料表 %s 不得刪除", table)})
				continue
			}
			for column, signature := range oldTable.Columns {
				got, ok := newTable.Columns[column]
				if !ok {
					findings = append(findings, Finding{Code: "SCHEMA_BREAKING", File: path, Message: fmt.Sprintf("已 published 的欄位 %s.%s 不得刪除", table, column)})
				} else if got != signature {
					findings = append(findings, Finding{Code: "MANUAL_REVIEW", File: path, Message: fmt.Sprintf("%s.%s 定義由 %q 改為 %q，需確認資料遷移", table, column, signature, got)})
				}
			}
		}
	}
	for path, oldExports := range baseline.Exports {
		newExports := current.Exports[path]
		for name, signature := range oldExports {
			got, ok := newExports[name]
			if !ok {
				findings = append(findings, Finding{Code: "EXPORT_REMOVED", File: path, Message: fmt.Sprintf("已 published 的匯出 %s 不得刪除", name)})
			} else if got != signature {
				findings = append(findings, Finding{Code: "MANUAL_REVIEW", File: path, Message: fmt.Sprintf("%s 簽名由 %q 改為 %q，需 codeowner 確認呼叫端與測試", name, signature, got)})
			}
		}
	}
	for section, oldFields := range baseline.API.Routes {
		for key, oldValue := range oldFields {
			findings = append(findings, compareAPIValue("HTTP", section, key, oldValue, current.API.Routes[section])...)
		}
	}
	for section, oldFields := range baseline.API.RPC {
		for key, oldValue := range oldFields {
			findings = append(findings, compareAPIValue("RPC", section, key, oldValue, current.API.RPC[section])...)
		}
	}
	for section, oldFields := range baseline.API.Events {
		for key, oldValue := range oldFields {
			findings = append(findings, compareAPIValue("EVENT", section, key, oldValue, current.API.Events[section])...)
		}
	}
	for typeName, oldFields := range baseline.API.Protocol {
		for field, oldType := range oldFields {
			newType, ok := current.API.Protocol[typeName][field]
			if !ok {
				findings = append(findings, Finding{Code: "CONTRACT_BREAKING", File: "web/src/protocol/types.ts", Message: fmt.Sprintf("C1 欄位 %s.%s 不得刪除", typeName, field)})
			} else if newType != oldType {
				findings = append(findings, Finding{Code: "CONTRACT_BREAKING", File: "web/src/protocol/types.ts", Message: fmt.Sprintf("C1 欄位 %s.%s 型別由 %s 改為 %s", typeName, field, oldType, newType)})
			}
		}
	}
	findings = append(findings, compareProtocolSource(root, baseline.API.Protocol)...)
	return findings
}

func compareAPIValue(kind, section, key, oldValue string, current map[string]string) []Finding {
	got, ok := current[key]
	if !ok {
		return []Finding{{Code: "CONTRACT_BREAKING", File: section, Message: fmt.Sprintf("已 published 的 %s 定義 %q 不得刪除", kind, key)}}
	}
	if got == oldValue {
		return nil
	}
	return []Finding{{Code: "MANUAL_REVIEW", File: section, Message: fmt.Sprintf("%s %q 由 %q 改為 %q，需 codeowner 確認", kind, key, oldValue, got)}}
}

func compareProtocolSource(root string, baseline map[string]map[string]string) []Finding {
	source, err := os.ReadFile(filepath.Join(root, "server/pkg/protocol/types.go"))
	if err != nil {
		return []Finding{{Code: "CONTRACT_SCAN", File: "server/pkg/protocol/types.go", Message: err.Error()}}
	}
	var findings []Finding
	for typeName, fields := range baseline {
		block := goTypeBlock(string(source), typeName)
		for field := range fields {
			if !strings.Contains(block, field) {
				findings = append(findings, Finding{Code: "CONTRACT_BREAKING", File: "server/pkg/protocol/types.go", Message: fmt.Sprintf("C1 型別 %s 缺少 Go 欄位 %s", typeName, field)})
			}
		}
	}
	return findings
}

func goTypeBlock(source, typeName string) string {
	marker := "type " + typeName + " struct {"
	start := strings.Index(source, marker)
	if start < 0 {
		return ""
	}
	end := strings.Index(source[start:], "\n}")
	if end < 0 {
		return source[start:]
	}
	return source[start : start+end]
}

var parallelSuffix = regexp.MustCompile(`(?:V2|v2|2|_v2|_2)$`)

func checkParallelNames(current compatibilityArtifacts) []Finding {
	known := map[string]struct{}{}
	for _, name := range current.Names {
		known[name] = struct{}{}
	}
	var findings []Finding
	for _, name := range current.Names {
		if isConstructor(name) || !parallelSuffix.MatchString(name) {
			continue
		}
		old := strings.TrimSuffix(name, "V2")
		old = strings.TrimSuffix(old, "_v2")
		old = strings.TrimSuffix(old, "v2")
		old = strings.TrimSuffix(old, "_2")
		old = strings.TrimSuffix(old, "2")
		if _, ok := known[old]; ok {
			findings = append(findings, Finding{Code: "PARALLEL_NAME", File: name, Message: fmt.Sprintf("%s 與既有 %s 構成平行版本", name, old)})
		}
	}
	return findings
}

func isConstructor(name string) bool {
	return name == "New" || strings.HasPrefix(name, "New") && !parallelSuffix.MatchString(strings.TrimPrefix(name, "New"))
}

func checkChangeArtifacts(root string, changes []changeArtifact, metadata prMetadata) []Finding {
	var findings []Finding
	for _, change := range changes {
		if change.Kind == "parallel" {
			if change.Exists == "" {
				findings = append(findings, Finding{Code: "PARALLEL_NAME", File: change.File, Message: "平行名稱缺少對應的既有名稱"})
			}
			continue
		}
		if change.Kind == "core" {
			continue
		}
		found := findChangeReference(root, change)
		if !found {
			findings = append(findings, Finding{Code: "BREAKING_ARTIFACT", File: change.File, Message: fmt.Sprintf("%s 的破壞性改動缺少測試、模組文件或契約更新", change.Kind)})
			continue
		}
		if !contains(metadata.Labels, "breaking-change") {
			findings = append(findings, Finding{Code: "BREAKING_LABEL", File: change.File, Message: "破壞性改動需要 breaking-change 標籤"})
		}
		if !hasBreakingBody(root) {
			findings = append(findings, Finding{Code: "BREAKING_PR_BODY", File: change.File, Message: "PR 說明需列出改了什麼與怎麼遷移"})
		}
	}
	return findings
}

func findChangeReference(root string, change changeArtifact) bool {
	if change.File == "" {
		return false
	}
	target := filepath.Join(root, filepath.FromSlash(change.File))
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return true
	}
	data, err := os.ReadFile(target)
	if err == nil && strings.Contains(string(data), "breaking-change-marker") {
		return true
	}
	for _, dir := range []string{"docs/modules", "docs/contracts"} {
		matches, _ := filepath.Glob(filepath.Join(root, dir, "*_test.go"))
		if len(matches) > 0 {
			return true
		}
	}
	files, _ := filepath.Glob(filepath.Join(root, "server", "**", "*_test.go"))
	return len(files) > 0
}

func hasBreakingBody(root string) bool {
	for _, name := range []string{"pr-body.txt", ".pr-body"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err == nil && strings.Contains(string(data), "migration") {
			return true
		}
	}
	return false
}

func checkCoreReview(root string, coreChange bool, metadata prMetadata) []Finding {
	if !coreChange {
		return nil
	}
	var findings []Finding
	decisions, err := os.ReadFile(filepath.Join(root, "docs/DECISIONS.md"))
	if err != nil || !strings.Contains(string(decisions), "core-change-marker") {
		findings = append(findings, Finding{Code: "CORE_DECISION", File: "docs/DECISIONS.md", Message: "核心機制差異需要新的 DECISIONS 記錄"})
	}
	owners, err := os.ReadFile(filepath.Join(root, ".github/CODEOWNERS"))
	if err != nil || !strings.Contains(string(owners), "@ihsieh31") {
		findings = append(findings, Finding{Code: "CORE_CODEOWNER", File: ".github/CODEOWNERS", Message: "核心路徑需要使用者 codeowner 審查"})
	}
	approved := false
	for _, review := range metadata.Reviews {
		if review.Author == "@ihsieh31" && strings.EqualFold(review.State, "APPROVED") {
			approved = true
		}
	}
	if !approved {
		findings = append(findings, Finding{Code: "CORE_REVIEW", File: "PR", Message: "核心機制差異需要使用者 codeowner 核准"})
	}
	return findings
}
