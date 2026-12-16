package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const defaultPathEnv = "/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"

func parseTurns(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("no turns provided")
	}
	parts := strings.Split(raw, "||")
	turns := make([]string, 0, len(parts))
	for _, part := range parts {
		turn := strings.TrimSpace(part)
		if turn == "" {
			return nil, errors.New("empty turn in -turns")
		}
		turns = append(turns, turn)
	}
	return turns, nil
}

func parseEnv(raw string) (map[string]string, error) {
	env := make(map[string]string)
	if strings.TrimSpace(raw) == "" {
		return env, nil
	}
	for _, item := range strings.Split(raw, ";") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		idx := strings.Index(item, "=")
		if idx <= 0 {
			return nil, fmt.Errorf("invalid -env entry %q (want K=V)", item)
		}
		key := strings.TrimSpace(item[:idx])
		if key == "" {
			return nil, fmt.Errorf("invalid -env entry %q (empty key)", item)
		}
		env[key] = item[idx+1:]
	}
	return env, nil
}

func buildEnv(pathEnv, home, configDir string, extra map[string]string) []string {
	if pathEnv == "" {
		pathEnv = defaultPathEnv
	}
	values := map[string]string{
		"PATH": pathEnv,
		"HOME": home,
	}
	if configDir != "" {
		values["CLAUDE_CONFIG_DIR"] = configDir
	}
	for k, v := range extra {
		values[k] = v
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, k := range keys {
		env = append(env, k+"="+values[k])
	}
	return env
}

func splitExtraArgs(raw string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inSingle, inDouble, escaped := false, false, false
	hasToken := false
	for _, r := range raw {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}
		if inSingle {
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
			hasToken = true
			continue
		}
		if inDouble {
			switch r {
			case '\\':
				escaped = true
			case '"':
				inDouble = false
			default:
				cur.WriteRune(r)
			}
			hasToken = true
			continue
		}
		switch r {
		case '\\':
			escaped = true
			hasToken = true
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case ' ', '\t', '\n', '\r':
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	if escaped || inSingle || inDouble {
		return nil, errors.New("unterminated quote or escape in -extra")
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args, nil
}

func buildClaudeArgs(resume string, extra []string) []string {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
	if resume != "" {
		args = append(args, "--resume", resume)
	}
	args = append(args, extra...)
	return args
}

type launchSpec struct {
	name     string
	args     []string
	env      []string
	childEnv []string
}

func buildLaunch(claudePath, asUser, home, configDir, pathEnv string, extraEnv map[string]string, claudeArgs []string) launchSpec {
	childEnv := buildEnv(pathEnv, home, configDir, extraEnv)
	if asUser == "" {
		return launchSpec{name: claudePath, args: claudeArgs, env: childEnv, childEnv: childEnv}
	}
	args := []string{"-u", asUser, "-H", "env", "-i"}
	args = append(args, childEnv...)
	args = append(args, claudePath)
	args = append(args, claudeArgs...)
	sudoPath := pathEnv
	if sudoPath == "" {
		sudoPath = defaultPathEnv
	}
	return launchSpec{name: "sudo", args: args, env: []string{"PATH=" + sudoPath}, childEnv: childEnv}
}

type eventInfo struct {
	Type      string
	Subtype   string
	SessionID string
	Result    string
	IsError   bool
	HasResult bool
}

func parseEvent(line []byte) (eventInfo, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return eventInfo{}, false
	}
	var info eventInfo
	if v, ok := raw["type"]; ok {
		_ = json.Unmarshal(v, &info.Type)
	}
	if v, ok := raw["subtype"]; ok {
		_ = json.Unmarshal(v, &info.Subtype)
	}
	if v, ok := raw["session_id"]; ok {
		_ = json.Unmarshal(v, &info.SessionID)
	}
	if v, ok := raw["is_error"]; ok {
		_ = json.Unmarshal(v, &info.IsError)
	}
	if v, ok := raw["result"]; ok {
		info.HasResult = true
		if err := json.Unmarshal(v, &info.Result); err != nil {
			info.Result = string(v)
		}
	}
	return info, true
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]+`),
	regexp.MustCompile(`sk-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/\-]+=*`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`),
}

func collectSecrets(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var secrets []string
	for _, k := range keys {
		upper := strings.ToUpper(k)
		if strings.Contains(upper, "TOKEN") ||
			strings.Contains(upper, "SECRET") ||
			strings.Contains(upper, "KEY") ||
			strings.Contains(upper, "PASSWORD") ||
			strings.Contains(upper, "AUTH") {
			secrets = append(secrets, env[k])
		}
	}
	return secrets
}

func redact(s string, secrets []string) string {
	seen := make(map[string]struct{})
	var list []string
	for _, secret := range secrets {
		if len(secret) < 8 {
			continue
		}
		if _, ok := seen[secret]; ok {
			continue
		}
		seen[secret] = struct{}{}
		list = append(list, secret)
	}
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	for _, secret := range list {
		s = strings.ReplaceAll(s, secret, "<redacted>")
	}
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, "<redacted>")
	}
	return s
}

type redactWriter struct {
	w       io.Writer
	secrets []string
}

func (rw redactWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(rw.w, redact(string(p), rw.secrets)); err != nil {
		return 0, err
	}
	return len(p), nil
}

type cancelPhase int

const (
	cancelNone cancelPhase = iota
	cancelTerm
	cancelKill
	cancelGiveUp
)

type cancelPlan struct {
	sentAt   time.Time
	termAt   time.Time
	killAt   time.Time
	giveUpAt time.Time
}

func newCancelPlan(sentAt time.Time, delay, grace, killWait time.Duration) cancelPlan {
	termAt := sentAt.Add(delay)
	killAt := termAt.Add(grace)
	return cancelPlan{
		sentAt:   sentAt,
		termAt:   termAt,
		killAt:   killAt,
		giveUpAt: killAt.Add(killWait),
	}
}

func (p cancelPlan) phase(now time.Time) cancelPhase {
	switch {
	case now.Before(p.termAt):
		return cancelNone
	case now.Before(p.killAt):
		return cancelTerm
	case now.Before(p.giveUpAt):
		return cancelKill
	default:
		return cancelGiveUp
	}
}

func (p cancelPlan) exitedInTime(exitAt time.Time) bool {
	return !exitAt.IsZero() && !exitAt.After(p.giveUpAt)
}

func signalName(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGTERM:
		return "TERM"
	case syscall.SIGKILL:
		return "KILL"
	default:
		return strconv.Itoa(int(sig))
	}
}

func buildSudoKillCommands(asUser string, pgid int, sig syscall.Signal) [][]string {
	if pgid <= 0 {
		return nil
	}
	sigArg := "-" + signalName(sig)
	pgidArg := "-" + strconv.Itoa(pgid)
	commands := make([][]string, 0, 2)
	if asUser != "" {
		commands = append(commands, []string{"sudo", "-n", "-u", asUser, "/bin/kill", sigArg, pgidArg})
	}
	commands = append(commands, []string{"sudo", "-n", "/bin/kill", sigArg, pgidArg})
	return commands
}

func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

type userMessage struct {
	Type    string `json:"type"`
	Message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

func buildUserLine(content string) ([]byte, error) {
	var msg userMessage
	msg.Type = "user"
	msg.Message.Role = "user"
	msg.Message.Content = content
	return marshalJSON(msg)
}

func transcriptLine(dir, raw string) string {
	raw = strings.TrimRight(raw, "\r\n")
	if json.Valid([]byte(raw)) {
		return fmt.Sprintf(`{"dir":%q,"message":%s}`, dir, raw)
	}
	encoded, _ := marshalJSON(raw)
	return fmt.Sprintf(`{"dir":%q,"message":%s}`, dir, encoded)
}

func oneLine(s string) string {
	replacer := strings.NewReplacer("\r", " ", "\n", " ", "\t", " ")
	return replacer.Replace(s)
}
