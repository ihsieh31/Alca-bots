package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
)

type eventRow struct {
	Type        bus.EventType
	Publisher   string
	Subscribers []string
	Fields      []string
}

type moduleEvents struct {
	publishes map[bus.EventType]bool
	receives  map[bus.EventType]bool
}

// CheckEvents 驗證 Registry、events.md、模組文件與程式中的事件身分。
func CheckEvents(root, stage string) []Finding {
	rows, err := parseEventContract(filepath.Join(root, "docs", "contracts", "events.md"))
	if err != nil {
		return []Finding{{Code: "EVENT_CONTRACT", File: "docs/contracts/events.md", Message: err.Error()}}
	}
	var findings []Finding
	findings = append(findings, checkRegistry(rows)...)
	findings = append(findings, checkModuleDocs(root, rows)...)
	findings = append(findings, checkStage(stage)...)
	findings = append(findings, checkEventCalls(root)...)
	return findings
}

func checkRegistry(rows []eventRow) []Finding {
	var findings []Finding
	for _, row := range rows {
		reg, ok := bus.Registry[row.Type]
		if !ok {
			findings = append(findings, Finding{Code: "EVENT_REGISTRY", File: "registry.go", Message: fmt.Sprintf("Registry 缺少 %s", row.Type)})
			continue
		}
		if reg.Publisher != row.Publisher {
			findings = append(findings, Finding{Code: "EVENT_PUBLISHER", File: "registry.go", Message: fmt.Sprintf("%s 發出者為 %s，契約為 %s", row.Type, reg.Publisher, row.Publisher)})
		}
		if !reflect.DeepEqual(reg.Subscribers, row.Subscribers) {
			findings = append(findings, Finding{Code: "EVENT_SUBSCRIBERS", File: "registry.go", Message: fmt.Sprintf("%s 訂閱者為 %v，契約為 %v", row.Type, reg.Subscribers, row.Subscribers)})
		}
		if !reflect.DeepEqual(reg.Fields, row.Fields) {
			findings = append(findings, Finding{Code: "EVENT_FIELDS", File: "registry.go", Message: fmt.Sprintf("%s 欄位為 %v，契約為 %v", row.Type, reg.Fields, row.Fields)})
		}
	}
	for eventType := range bus.Registry {
		found := false
		for _, row := range rows {
			if row.Type == eventType {
				found = true
				break
			}
		}
		if !found {
			findings = append(findings, Finding{Code: "EVENT_EXTRA", File: "registry.go", Message: fmt.Sprintf("Registry 有契約未登記的事件 %s", eventType)})
		}
	}
	return findings
}

func checkStage(stage string) []Finding {
	active := bus.ActiveSubscriptions(stage)
	if len(active) == 0 {
		return []Finding{{Code: "EVENT_STAGE", File: stage, Message: "階段沒有啟用的訂閱配對"}}
	}
	for _, sub := range active {
		reg, ok := bus.Registry[sub.Type]
		if !ok {
			continue
		}
		found := false
		for _, subscriber := range reg.Subscribers {
			if subscriber == sub.Module {
				found = true
				break
			}
		}
		if !found {
			return []Finding{{Code: "EVENT_STAGE", File: stage, Message: fmt.Sprintf("%s 不在 %s 的完整訂閱者中", sub.Module, sub.Type)}}
		}
	}
	return nil
}

func checkModuleDocs(root string, rows []eventRow) []Finding {
	want := map[string]moduleEvents{}
	for _, row := range rows {
		entry := want[row.Publisher]
		if entry.publishes == nil {
			entry.publishes = map[bus.EventType]bool{}
		}
		entry.publishes[row.Type] = true
		want[row.Publisher] = entry
		for _, subscriber := range row.Subscribers {
			entry := want[subscriber]
			if entry.receives == nil {
				entry.receives = map[bus.EventType]bool{}
			}
			entry.receives[row.Type] = true
			want[subscriber] = entry
		}
	}
	var findings []Finding
	for module, expected := range want {
		if module == "gateway" {
			continue
		}
		file := filepath.Join("docs", "modules", module+".md")
		got, err := parseModuleEvents(filepath.Join(root, file))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			findings = append(findings, Finding{Code: "EVENT_MODULE_DOC", File: file, Message: err.Error()})
			continue
		}
		for eventType := range expected.publishes {
			if !got.publishes[eventType] {
				findings = append(findings, Finding{Code: "EVENT_MODULE_DOC", File: file, Message: fmt.Sprintf("事件段落缺少發出 %s", eventType)})
			}
		}
		for eventType := range expected.receives {
			if !got.receives[eventType] {
				findings = append(findings, Finding{Code: "EVENT_MODULE_DOC", File: file, Message: fmt.Sprintf("事件段落缺少訂閱 %s", eventType)})
			}
		}
	}
	return findings
}

func parseModuleEvents(path string) (moduleEvents, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return moduleEvents{}, err
	}
	result := moduleEvents{
		publishes: map[bus.EventType]bool{},
		receives:  map[bus.EventType]bool{},
	}
	inSection := false
	for _, line := range strings.Split(string(content), "\n") {
		if strings.HasPrefix(line, "## ") {
			inSection = strings.TrimSpace(strings.TrimPrefix(line, "## ")) == "事件"
			continue
		}
		if !inSection {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "-") {
			continue
		}
		if strings.Contains(trimmed, "發出") {
			addEventTypes(result.publishes, trimmed)
		}
		if strings.Contains(trimmed, "訂閱") {
			addEventTypes(result.receives, trimmed)
		}
	}
	return result, nil
}

func addEventTypes(target map[bus.EventType]bool, line string) {
	for _, match := range eventPattern.FindAllString(line, -1) {
		candidate := bus.EventType(strings.Trim(match, "`"))
		if strings.HasSuffix(string(candidate), ".*") || candidate == "approval.*" {
			prefix := string(candidate[:strings.LastIndex(string(candidate), ".")+1])
			for eventType := range bus.Registry {
				if strings.HasPrefix(string(eventType), prefix) {
					target[eventType] = true
				}
			}
			continue
		}
		if _, ok := bus.Registry[candidate]; ok {
			target[candidate] = true
		}
	}
}

var eventPattern = regexp.MustCompile(`[a-z][a-z0-9_]*\.[a-z0-9_.*]+`)

func parseEventContract(path string) ([]eventRow, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []eventRow
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		parts := strings.Split(line, " | ")
		if len(parts) < 4 {
			continue
		}
		name := strings.Trim(parts[0], "| ` ")
		fieldsPart := strings.ReplaceAll(strings.TrimSpace(parts[2]), `\|`, "|")
		var fields []string
		for _, field := range strings.Split(fieldsPart, ",") {
			field = strings.TrimSuffix(strings.TrimSpace(field), "?")
			if bracket := strings.IndexByte(field, '['); bracket >= 0 {
				field = field[:bracket]
			}
			fields = append(fields, field)
		}
		var subscribers []string
		for _, item := range strings.Split(strings.TrimSuffix(strings.TrimSpace(parts[3]), "|"), "、") {
			subscribers = append(subscribers, strings.TrimSpace(item))
		}
		rows = append(rows, eventRow{
			Type:        bus.EventType(name),
			Publisher:   strings.TrimSpace(parts[1]),
			Subscribers: subscribers,
			Fields:      fields,
		})
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("事件契約沒有可解析的事件列")
	}
	return rows, nil
}

type callSite struct {
	File      string
	Line      int
	Method    string
	Module    string
	EventType bus.EventType
	Payload   string
}

func checkEventCalls(root string) []Finding {
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return []Finding{{Code: "EVENT_SCAN", File: root, Message: err.Error()}}
	}
	files, err := goFiles(filepath.Join(rootPath, "server"))
	if err != nil {
		return []Finding{{Code: "EVENT_SCAN", File: "server", Message: err.Error()}}
	}
	var findings []Finding
	for _, file := range files {
		if strings.HasPrefix(relative(rootPath, file), "server/cmd/") {
			continue
		}
		fileSet := token.NewFileSet()
		parsed, err := parser.ParseFile(fileSet, file, nil, 0)
		if err != nil {
			findings = append(findings, Finding{Code: "EVENT_PARSE", File: relative(root, file), Message: err.Error()})
			continue
		}
		module := eventModule(filepath.Dir(file))
		for _, call := range collectCalls(parsed, fileSet) {
			location := fmt.Sprintf("%s:%d", relative(rootPath, file), call.Line)
			if call.Method != "Publish" && call.Method != "Subscribe" {
				findings = append(findings, Finding{Code: "EVENT_UNRESOLVED", File: location, Message: "無法判斷事件身分的呼叫"})
				continue
			}
			if call.EventType == "" {
				findings = append(findings, Finding{Code: "EVENT_UNRESOLVED", File: location, Message: "無法追蹤事件常數"})
				continue
			}
			reg, ok := bus.Registry[call.EventType]
			if !ok {
				findings = append(findings, Finding{Code: "EVENT_UNKNOWN", File: location, Message: fmt.Sprintf("未知事件 %s", call.EventType)})
				continue
			}
			if call.Method == "Publish" {
				if module == "" || module != reg.Publisher {
					findings = append(findings, Finding{Code: "EVENT_PUBLISHER", File: location, Message: fmt.Sprintf("模組 %q 不得發出 %s", module, call.EventType)})
				}
				if call.Payload != "" && call.Payload != "event" && !payloadMatches(call.Payload, reg.Payload) {
					findings = append(findings, Finding{Code: "EVENT_PAYLOAD", File: location, Message: fmt.Sprintf("%s 的 payload 應為 %T， Actual %s", call.EventType, reg.Payload, call.Payload)})
				}
				continue
			}
			if !contains(reg.Subscribers, module) {
				findings = append(findings, Finding{Code: "EVENT_SUBSCRIBER", File: location, Message: fmt.Sprintf("模組 %q 不得訂閱 %s", module, call.EventType)})
			}
		}
	}
	return findings
}

func collectCalls(file *ast.File, fileSet *token.FileSet) []callSite {
	var calls []callSite
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		method := selector.Sel.Name
		if method != "Publish" && method != "Subscribe" {
			return true
		}
		site := callSite{Method: method, Line: fileSet.Position(call.Pos()).Line}
		if method == "Publish" {
			for _, arg := range call.Args {
				if event := findEventInCall(file, arg); event != "" {
					site.EventType = event
					break
				}
			}
			for _, arg := range call.Args {
				if event := eventTypeFromExpr(arg); event != "" && site.EventType == "" {
					site.EventType = event
					break
				}
			}
			// Publish 的 payload 需從相同事件型別的 bus.NewEvent 指派追出。
			site.Payload = payloadFromEvent(file, site.EventType)
		} else if list, ok := call.Args[0].(*ast.CompositeLit); ok {
			for _, element := range list.Elts {
				if event := eventTypeFromExpr(element); event != "" {
					site.EventType = event
					break
				}
			}
			if site.EventType == "" {
				site.EventType = eventTypeFromExpr(call.Args[0])
			}
		}
		calls = append(calls, site)
		return true
	})
	return calls
}

func findEventInCall(file *ast.File, arg ast.Expr) bus.EventType {
	ident, ok := arg.(*ast.Ident)
	if !ok {
		return ""
	}
	assignments := map[string]bus.EventType{}
	ast.Inspect(file, func(node ast.Node) bool {
		statement, ok := node.(*ast.AssignStmt)
		if !ok || len(statement.Lhs) == 0 || len(statement.Rhs) == 0 {
			return true
		}
		for index, lhs := range statement.Lhs {
			target, ok := lhs.(*ast.Ident)
			if !ok || index >= len(statement.Rhs) {
				continue
			}
			call, ok := statement.Rhs[index].(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				continue
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "NewEvent" {
				assignments[target.Name] = eventTypeFromExpr(call.Args[0])
			}
		}
		return true
	})
	return assignments[ident.Name]
}

func eventTypeFromExpr(expr ast.Expr) bus.EventType {
	switch value := expr.(type) {
	case *ast.UnaryExpr:
		return eventTypeFromExpr(value.X)
	case *ast.Ident:
		return registeredEventType(bus.EventType(value.Name))
	case *ast.SelectorExpr:
		return registeredEventType(bus.EventType(value.Sel.Name))
	case *ast.CompositeLit:
		for _, element := range value.Elts {
			if keyValue, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := keyValue.Key.(*ast.Ident); !ok || key.Name != "Type" {
					continue
				}
				if event := eventTypeFromExpr(keyValue.Value); event != "" {
					return event
				}
			}
		}
	}
	return ""
}

func registeredEventType(candidate bus.EventType) bus.EventType {
	if _, ok := bus.Registry[candidate]; ok {
		return candidate
	}
	for name, value := range eventConstants {
		if name == string(candidate) {
			return value
		}
	}
	return ""
}

var eventConstants = map[string]bus.EventType{
	"UserCreated": bus.UserCreated, "UserDisabled": bus.UserDisabled,
	"DevicePaired": bus.DevicePaired, "DeviceRevoked": bus.DeviceRevoked,
	"BotCreated": bus.BotCreated, "BotUpdated": bus.BotUpdated,
	"BotArchived": bus.BotArchived, "RoomCreated": bus.RoomCreated,
	"RoomUpdated": bus.RoomUpdated, "MessageCreated": bus.MessageCreated,
	"MessageUpdated": bus.MessageUpdated, "RunStateChanged": bus.RunStateChanged,
	"RunEvent": bus.RunEvent, "TaskCreated": bus.TaskCreated,
	"TaskCompleted": bus.TaskCompleted, "ChainHalted": bus.ChainHalted,
	"ApprovalRequested": bus.ApprovalRequested, "ApprovalResolved": bus.ApprovalResolved,
	"ApprovalExpired": bus.ApprovalExpired, "AccessRequested": bus.AccessRequested,
	"AccessResolved": bus.AccessResolved, "GrantRevoked": bus.GrantRevoked,
	"GuestAnswered": bus.GuestAnswered, "FileDelivered": bus.FileDelivered,
	"FileVisibilityChanged": bus.FileVisibilityChanged,
	"CredentialAdded":       bus.CredentialAdded, "CredentialRemoved": bus.CredentialRemoved,
	"CredentialStatusChanged": bus.CredentialStatusChanged,
	"BrowserInstanceStarted":  bus.BrowserInstanceStarted,
	"BrowserInstanceStopped":  bus.BrowserInstanceStopped,
	"BrowserHandoffNeeded":    bus.BrowserHandoffNeeded,
	"BrowserHandoffDone":      bus.BrowserHandoffDone,
	"PolicyChanged":           bus.PolicyChanged, "BudgetThreshold": bus.BudgetThreshold,
	"ConnectorChanged": bus.ConnectorChanged, "SandboxOpened": bus.SandboxOpened,
	"SandboxApplied": bus.SandboxApplied, "SandboxClosed": bus.SandboxClosed,
	"ScheduleFired": bus.ScheduleFired, "ScheduleCreated": bus.ScheduleCreated,
	"AuditAppended": bus.AuditAppended,
}

func expressionName(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.SelectorExpr:
		return value.Sel.Name
	case *ast.CompositeLit:
		if ident, ok := value.Type.(*ast.Ident); ok {
			return ident.Name
		}
		if selector, ok := value.Type.(*ast.SelectorExpr); ok {
			return selector.Sel.Name
		}
	}
	return ""
}

func selectorOnExpr(expr ast.Expr) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return ""
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	return selector.Sel.Name
}

func payloadArgumentName(expr ast.Expr) string {
	if call, ok := expr.(*ast.CallExpr); ok && selectorOnExpr(expr) == "MarshalPayload" && len(call.Args) > 0 {
		return expressionName(call.Args[0])
	}
	return expressionName(expr)
}

// payloadFromEvent 從同一函式內的 event := bus.NewEvent(..., payload) 追出 payload 的型別。
func payloadFromEvent(file *ast.File, eventType bus.EventType) string {
	type payloadAssign struct {
		variable string
		kind     string
		position token.Pos
	}
	var payloadAssigns []payloadAssign
	ast.Inspect(file, func(node ast.Node) bool {
		statement, ok := node.(*ast.AssignStmt)
		if !ok || len(statement.Lhs) == 0 || len(statement.Rhs) == 0 {
			return true
		}
		for index, lhs := range statement.Lhs {
			target, ok := lhs.(*ast.Ident)
			if !ok || index >= len(statement.Rhs) || target.Name == "_" {
				continue
			}
			if call, ok := statement.Rhs[index].(*ast.CallExpr); ok && selectorOnExpr(call) == "MarshalPayload" && len(call.Args) > 0 {
				if value := expressionName(call.Args[0]); value != "" {
					payloadAssigns = append(payloadAssigns, payloadAssign{variable: target.Name, kind: value, position: statement.Pos()})
				}
			}
		}
		return true
	})
	result := ""
	ast.Inspect(file, func(node ast.Node) bool {
		statement, ok := node.(*ast.AssignStmt)
		if !ok || len(statement.Lhs) == 0 || len(statement.Rhs) == 0 {
			return true
		}
		for _, rhs := range statement.Rhs {
			call, ok := rhs.(*ast.CallExpr)
			if !ok || selectorOnExpr(call) != "NewEvent" || len(call.Args) < 3 {
				continue
			}
			if eventTypeFromExpr(call.Args[0]) != eventType {
				continue
			}
			if payload, ok := call.Args[2].(*ast.Ident); ok {
				var best token.Pos
				for _, assign := range payloadAssigns {
					if assign.variable == payload.Name && assign.position < call.Pos() && assign.position > best {
						result = assign.kind
						best = assign.position
					}
				}
				if best == 0 {
					continue
				}
			} else if value := payloadArgumentName(call.Args[2]); value != "" {
				result = value
			}
		}
		if result != "" {
			return false
		}
		return true
	})
	return result
}

func eventModule(dir string) string {
	parts := strings.Split(filepath.ToSlash(dir), "/")
	for index, part := range parts {
		if part == "domain" && index+1 < len(parts) {
			return parts[index+1]
		}
		if part == "edge" && index+1 < len(parts) {
			return parts[index+1]
		}
		if part == "foundation" && index+1 < len(parts) {
			return parts[index+1]
		}
		if part == "cmd" && index+1 < len(parts) {
			// cmd 層的 audit 轉發器是 audit 事件唯一的publish 入口；其他 cmd 事件仍視為未授權。
			if parts[index+1] == "alcad" {
				return "audit"
			}
			return parts[index+1]
		}
	}
	return ""
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func payloadMatches(name string, payload any) bool {
	expected := reflect.TypeOf(payload)
	if expected.Kind() == reflect.Pointer {
		expected = expected.Elem()
	}
	return name == expected.Name()
}

func goFiles(root string) ([]string, error) {
	var files []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files = append(files, path)
		return nil
	})
	sort.Strings(files)
	return files, err
}

func relative(root, path string) string {
	relativePath, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(relativePath)
}
