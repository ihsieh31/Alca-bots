package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func fakeClaudePath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", "fake-claude.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("fake claude missing: %v", err)
	}
	return p
}

func baseRunConfig(t *testing.T) runConfig {
	t.Helper()
	return runConfig{
		claudePath:  fakeClaudePath(t),
		extraEnv:    map[string]string{},
		cancelGrace: 200 * time.Millisecond,
		killWait:    500 * time.Millisecond,
		now:         time.Now,
		pathEnv:     os.Getenv("PATH"),
		home:        t.TempDir(),
	}
}

func parseCancelLine(out string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "CANCEL ") {
			continue
		}
		for _, tok := range strings.Fields(strings.TrimPrefix(line, "CANCEL ")) {
			if k, v, ok := strings.Cut(tok, "="); ok {
				fields[k] = v
			}
		}
	}
	return fields
}

func TestParseTurns(t *testing.T) {
	got, err := parseTurns("Remember 41 || What number?")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Remember 41", "What number?"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := parseTurns(""); err == nil {
		t.Fatal("expected error for empty turns")
	}
	if _, err := parseTurns("a||"); err == nil {
		t.Fatal("expected error for empty second turn")
	}
}

func TestParseEnv(t *testing.T) {
	got, err := parseEnv("CLAUDE_CODE_OAUTH_TOKEN=abc=def; FOO=bar ;")
	if err != nil {
		t.Fatal(err)
	}
	if got["CLAUDE_CODE_OAUTH_TOKEN"] != "abc=def" || got["FOO"] != "bar" {
		t.Fatalf("unexpected env: %v", got)
	}
	if _, err := parseEnv("NOEQUALS"); err == nil {
		t.Fatal("expected error for entry without =")
	}
}

func TestBuildEnvFromScratch(t *testing.T) {
	t.Setenv("SHOULD_NOT_LEAK", "secret-from-parent")
	got := buildEnv("/usr/bin:/bin", "/Users/alcaspike-a", "/Users/alcaspike-a/.claude", map[string]string{
		"CLAUDE_CODE_OAUTH_TOKEN": "tok",
	})
	want := []string{
		"CLAUDE_CODE_OAUTH_TOKEN=tok",
		"CLAUDE_CONFIG_DIR=/Users/alcaspike-a/.claude",
		"HOME=/Users/alcaspike-a",
		"PATH=/usr/bin:/bin",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, entry := range got {
		if strings.HasPrefix(entry, "SHOULD_NOT_LEAK=") {
			t.Fatalf("parent env leaked: %v", got)
		}
	}
}

func TestBuildLaunchAsUser(t *testing.T) {
	spec := buildLaunch(
		"/usr/local/bin/claude",
		"alcaspike-a",
		"/Users/alcaspike-a",
		"/Users/alcaspike-a/.claude",
		"/usr/bin:/bin",
		map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "tok"},
		[]string{"-p", "--input-format", "stream-json"},
	)
	if spec.name != "sudo" {
		t.Fatalf("name = %q, want sudo", spec.name)
	}
	wantPrefix := []string{"-u", "alcaspike-a", "-H", "env", "-i"}
	if !reflect.DeepEqual(spec.args[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("args prefix = %v, want %v", spec.args[:len(wantPrefix)], wantPrefix)
	}
	joined := strings.Join(spec.args, "\n")
	for _, want := range []string{
		"HOME=/Users/alcaspike-a",
		"CLAUDE_CONFIG_DIR=/Users/alcaspike-a/.claude",
		"PATH=/usr/bin:/bin",
		"CLAUDE_CODE_OAUTH_TOKEN=tok",
		"/usr/local/bin/claude\n-p\n--input-format\nstream-json",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("sudo args missing %q:\n%s", want, joined)
		}
	}
	if !reflect.DeepEqual(spec.env, []string{"PATH=/usr/bin:/bin"}) {
		t.Fatalf("sudo env = %v, want only PATH", spec.env)
	}
}

func TestBuildLaunchDirect(t *testing.T) {
	spec := buildLaunch(
		"/usr/local/bin/claude",
		"",
		"/tmp/home",
		"/tmp/home/.claude",
		"/usr/bin:/bin",
		map[string]string{"FOO": "bar"},
		[]string{"-p"},
	)
	if spec.name != "/usr/local/bin/claude" {
		t.Fatalf("name = %q", spec.name)
	}
	if !reflect.DeepEqual(spec.args, []string{"-p"}) {
		t.Fatalf("args = %v", spec.args)
	}
	if !reflect.DeepEqual(spec.env, spec.childEnv) {
		t.Fatalf("direct env and child env differ")
	}
	joined := strings.Join(spec.env, "\n")
	for _, want := range []string{"HOME=/tmp/home", "CLAUDE_CONFIG_DIR=/tmp/home/.claude", "PATH=/usr/bin:/bin", "FOO=bar"} {
		if !strings.Contains(joined, want) {
			t.Errorf("env missing %q: %v", want, spec.env)
		}
	}
}

func TestBuildClaudeArgs(t *testing.T) {
	got := buildClaudeArgs("sid-1", []string{"--permission-mode", "dontAsk"})
	want := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--resume", "sid-1", "--permission-mode", "dontAsk",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSplitExtraArgs(t *testing.T) {
	got, err := splitExtraArgs(`--permission-mode dontAsk --allowedTools "Read,Grep,Glob" --label 'a b'`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--permission-mode", "dontAsk", "--allowedTools", "Read,Grep,Glob", "--label", "a b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := splitExtraArgs(`--x "unterminated`); err == nil {
		t.Fatal("expected error for unterminated quote")
	}
}

func TestParseEvent(t *testing.T) {
	line := []byte(`{"type":"result","subtype":"success","is_error":false,"session_id":"abc-123","result":"OK","usage":{"input_tokens":10,"output_tokens":5}}`)
	info, ok := parseEvent(line)
	if !ok {
		t.Fatal("expected valid event")
	}
	if info.Type != "result" || info.Subtype != "success" || info.SessionID != "abc-123" || info.Result != "OK" || info.IsError || !info.HasResult {
		t.Fatalf("unexpected event info: %+v", info)
	}
	if _, ok := parseEvent([]byte("not json")); ok {
		t.Fatal("expected invalid JSON to be rejected")
	}
}

func TestRedact(t *testing.T) {
	secret := "sk-ant-oat01-SUPERSECRET1234567890"
	got := redact(`{"token":"`+secret+`","other":"sk-ant-api03-ABCDEF123456","auth":"Bearer abc.def.ghi"}`, []string{secret})
	if strings.Contains(got, "SUPERSECRET") || strings.Contains(got, "sk-ant-api03") || strings.Contains(got, "abc.def.ghi") {
		t.Fatalf("secret not redacted: %s", got)
	}
	if strings.Count(got, "<redacted>") < 3 {
		t.Fatalf("expected redaction markers: %s", got)
	}
	plain := "the magic word is PELICAN"
	if got := redact(plain, []string{secret}); got != plain {
		t.Fatalf("plain text changed: %q", got)
	}
}

func TestRedactWriter(t *testing.T) {
	secret := "sk-ant-oat01-STDERRSECRET1234567890"
	input := "auth failed for " + secret + "\n"
	var buf bytes.Buffer
	n, err := redactWriter{w: &buf, secrets: []string{secret}}.Write([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if n != len(input) {
		t.Fatalf("n = %d, want %d", n, len(input))
	}
	if strings.Contains(buf.String(), "STDERRSECRET") {
		t.Fatalf("stderr leaked secret: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "auth failed for <redacted>") {
		t.Fatalf("unexpected redacted stderr: %q", buf.String())
	}
}

func TestCancelPlan(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	p := newCancelPlan(t0, 3*time.Second, 5*time.Second, 2*time.Second)
	if !p.termAt.Equal(t0.Add(3*time.Second)) || !p.killAt.Equal(t0.Add(8*time.Second)) || !p.giveUpAt.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("unexpected plan: %+v", p)
	}
	cases := []struct {
		at   time.Duration
		want cancelPhase
	}{
		{2 * time.Second, cancelNone},
		{3 * time.Second, cancelTerm},
		{7 * time.Second, cancelTerm},
		{8 * time.Second, cancelKill},
		{9 * time.Second, cancelKill},
		{10 * time.Second, cancelGiveUp},
	}
	for _, tc := range cases {
		if got := p.phase(t0.Add(tc.at)); got != tc.want {
			t.Errorf("phase(%v) = %v, want %v", tc.at, got, tc.want)
		}
	}
	if !p.exitedInTime(t0.Add(9 * time.Second)) {
		t.Error("expected exit at 9s to be in time")
	}
	if p.exitedInTime(t0.Add(11 * time.Second)) {
		t.Error("expected exit at 11s to be too late")
	}
	if p.exitedInTime(time.Time{}) {
		t.Error("zero exit time must not count as in time")
	}
}

func TestBuildSudoKillCommands(t *testing.T) {
	got := buildSudoKillCommands("alcaspike-a", 1234, syscall.SIGTERM)
	want := [][]string{
		{"sudo", "-n", "-u", "alcaspike-a", "/bin/kill", "-TERM", "-1234"},
		{"sudo", "-n", "/bin/kill", "-TERM", "-1234"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got = buildSudoKillCommands("", 4321, syscall.SIGKILL)
	want = [][]string{{"sudo", "-n", "/bin/kill", "-KILL", "-4321"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := buildSudoKillCommands("alcaspike-a", 0, syscall.SIGTERM); got != nil {
		t.Fatalf("pgid 0 should return nil, got %v", got)
	}
}

func TestRunParsesConfigAndMultiTurn(t *testing.T) {
	secret := "sk-ant-oat01-RUNSECRET1234567890"
	cfg := config{
		claudePath:  fakeClaudePath(t),
		turnsRaw:    "Remember the number 41. Reply OK.||What number did I give you? Reply with digits only.",
		envRaw:      "CLAUDE_CODE_OAUTH_TOKEN=" + secret,
		extraRaw:    "--permission-mode dontAsk",
		cancelGrace: 200 * time.Millisecond,
		killWait:    500 * time.Millisecond,
	}
	var stdout, stderr bytes.Buffer
	if code := run(cfg, &stdout, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	out := stdout.String()
	for _, want := range []string{"SESSION fake-session-123", "TURN 1 OK", "TURN 2 41"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
}

func TestDriverMultiTurnAndTranscript(t *testing.T) {
	dir := t.TempDir()
	eventsPath := filepath.Join(dir, "events.jsonl")
	transcriptPath := filepath.Join(dir, "transcript.jsonl")
	secret := "sk-ant-oat01-SUPERSECRET1234567890"

	rc := baseRunConfig(t)
	rc.turns = []string{
		"Remember the number 41. Reply OK.",
		"What number did I give you? Reply with digits only.",
		"TOKEN_ECHO",
	}
	rc.extraEnv = map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": secret}
	rc.eventsPath = eventsPath
	rc.transcriptPath = transcriptPath

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"SESSION fake-session-123",
		"TURN 1 OK",
		"TURN 2 41",
		"MEASURE\tS3-M1\tfirst_event_s\t",
		"MEASURE\tS3-M1\tturn_s\t",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, secret) {
		t.Fatalf("stdout leaked secret:\n%s", out)
	}
	if !strings.Contains(out, "<redacted>") {
		t.Fatalf("stdout should show redacted token:\n%s", out)
	}

	events, err := os.ReadFile(eventsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(events), secret) {
		t.Fatalf("events leaked secret:\n%s", events)
	}
	if !strings.Contains(string(events), "<redacted>") || !strings.Contains(string(events), `"type":"result"`) {
		t.Fatalf("events missing expected content:\n%s", events)
	}

	transcript, err := os.ReadFile(transcriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(transcript), secret) {
		t.Fatalf("transcript leaked secret:\n%s", transcript)
	}
	lines := strings.Split(strings.TrimSpace(string(transcript)), "\n")
	if len(lines) < 5 {
		t.Fatalf("transcript too short:\n%s", transcript)
	}
	var header struct {
		Meta struct {
			Program  string `json:"program"`
			Version  string `json:"version"`
			Recorded string `json:"recorded"`
			Host     string `json:"host"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatalf("bad transcript header %q: %v", lines[0], err)
	}
	if header.Meta.Program != "claude-code" || header.Meta.Version != "fake-claude 0.1.0" || header.Meta.Host == "" {
		t.Fatalf("unexpected transcript meta: %+v", header.Meta)
	}
	if _, err := time.Parse(time.RFC3339, header.Meta.Recorded); err != nil {
		t.Fatalf("recorded not RFC3339: %q", header.Meta.Recorded)
	}
	hasIn, hasOut := false, false
	for _, line := range lines[1:] {
		var entry struct {
			Dir     string          `json:"dir"`
			Message json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("bad transcript line %q: %v", line, err)
		}
		if len(entry.Message) == 0 {
			t.Fatalf("transcript line missing message: %s", line)
		}
		if entry.Dir == "in" {
			hasIn = true
		}
		if entry.Dir == "out" {
			hasOut = true
		}
	}
	if !hasIn || !hasOut {
		t.Fatalf("transcript missing in/out directions: %s", transcript)
	}
}

func TestDriverResume(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"What number did I give you? Reply with digits only."}
	rc.resume = "fake-session-123"

	var stdout, stderr bytes.Buffer
	if code := runWithConfig(rc, &stdout, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "resumed fake-session-123: 41") {
		t.Fatalf("unexpected stdout:\n%s", stdout.String())
	}
}

func TestDriverCancelKillsProcessGroup(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"HANG"}
	rc.cancelAfter = 150 * time.Millisecond
	rc.cancelGrace = 300 * time.Millisecond
	rc.killWait = 400 * time.Millisecond

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	fields := parseCancelLine(stdout.String())
	if len(fields) == 0 {
		t.Fatalf("missing CANCEL line:\n%s", stdout.String())
	}
	if fields["exited"] != "true" || fields["within_limit"] != "true" || fields["sigkill"] != "false" {
		t.Fatalf("unexpected cancel fields: %v\n%s", fields, stdout.String())
	}
	pgid, err := strconv.Atoi(fields["pgid"])
	if err != nil {
		t.Fatalf("bad pgid: %v", fields)
	}
	if groupAlive(pgid) {
		t.Fatalf("process group %d still alive after driver returned", pgid)
	}
}

func TestDriverCancelEscalatesToSIGKILL(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"HANG_IGNORE_TERM"}
	rc.cancelAfter = 100 * time.Millisecond
	rc.cancelGrace = 150 * time.Millisecond
	rc.killWait = 500 * time.Millisecond

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	fields := parseCancelLine(stdout.String())
	if fields["sigkill"] != "true" || fields["exited"] != "true" || fields["within_limit"] != "true" {
		t.Fatalf("unexpected cancel fields: %v\n%s", fields, stdout.String())
	}
	pgid, err := strconv.Atoi(fields["pgid"])
	if err != nil {
		t.Fatalf("bad pgid: %v", fields)
	}
	if groupAlive(pgid) {
		t.Fatalf("process group %d still alive after SIGKILL", pgid)
	}
}

func TestDriverCancelUsesSignalGroup(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"HANG"}
	rc.cancelAfter = 100 * time.Millisecond
	rc.cancelGrace = 200 * time.Millisecond
	rc.killWait = 300 * time.Millisecond

	var mu sync.Mutex
	var got []syscall.Signal
	rc.signalGroup = func(asUser string, euid, pgid int, sig syscall.Signal) error {
		mu.Lock()
		got = append(got, sig)
		mu.Unlock()
		return syscall.Kill(-pgid, sig)
	}

	var stdout, stderr bytes.Buffer
	if code := runWithConfig(rc, &stdout, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 || got[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want SIGTERM first", got)
	}
}

func TestDriverEarlyExit(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"EXIT_NOW"}
	var stdout, stderr bytes.Buffer
	if code := runWithConfig(rc, &stdout, &stderr); code == 0 {
		t.Fatalf("expected non-zero exit, stdout=%s", stdout.String())
	}
}

func TestDriverCancelSignalFailure(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"HANG"}
	rc.cancelAfter = 80 * time.Millisecond
	rc.cancelGrace = 60 * time.Millisecond
	rc.killWait = 80 * time.Millisecond
	rc.signalGroup = func(asUser string, euid, pgid int, sig syscall.Signal) error {
		return errors.New("sudo: a password is required")
	}

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	fields := parseCancelLine(stdout.String())
	if code == 0 {
		t.Fatalf("expected non-zero exit when signal fails, stdout=%s stderr=%s", stdout.String(), stderr.String())
	}
	if fields["signal_ok"] != "false" {
		t.Fatalf("signal_ok = %q, want false; fields=%v", fields["signal_ok"], fields)
	}
	if fields["signal_error"] == "" || fields["signal_error"] == "none" {
		t.Fatalf("missing signal_error: %v", fields)
	}
	if !strings.Contains(stderr.String(), "send SIGTERM failed") {
		t.Fatalf("stderr missing signal failure: %s", stderr.String())
	}
	if pgid, err := strconv.Atoi(fields["pgid"]); err == nil {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

func TestDriverCancelTooShort(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"Hello"}
	rc.cancelAfter = 200 * time.Millisecond
	rc.cancelGrace = 100 * time.Millisecond
	rc.killWait = 100 * time.Millisecond

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit when turn finishes before cancel, stdout=%s", stdout.String())
	}
	fields := parseCancelLine(stdout.String())
	if fields["too_short"] != "true" {
		t.Fatalf("too_short = %q, want true; stdout=%s", fields["too_short"], stdout.String())
	}
	if termS, err := strconv.ParseFloat(fields["term_s"], 64); err != nil || termS < 0 {
		t.Fatalf("term_s = %q, want non-negative number", fields["term_s"])
	}
	if !strings.Contains(stderr.String(), "longer prompt") {
		t.Fatalf("stderr missing longer prompt hint: %s", stderr.String())
	}
}

func TestDriverCancelTooShortAfterResultHang(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"HANG_AFTER_RESULT"}
	rc.cancelAfter = 100 * time.Millisecond
	rc.cancelGrace = 100 * time.Millisecond
	rc.killWait = 100 * time.Millisecond

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit when result arrived before cancel, stdout=%s", stdout.String())
	}
	fields := parseCancelLine(stdout.String())
	if fields["too_short"] != "true" {
		t.Fatalf("too_short = %q, want true; stdout=%s", fields["too_short"], stdout.String())
	}
}

func TestDriverCancelResidualChildDetected(t *testing.T) {
	child := exec.Command("sleep", "10")
	if err := child.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	childPID := child.Process.Pid
	defer func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	}()

	rc := baseRunConfig(t)
	rc.turns = []string{"HANG"}
	rc.cancelAfter = 80 * time.Millisecond
	rc.cancelGrace = 100 * time.Millisecond
	rc.killWait = 100 * time.Millisecond
	rc.listProcs = func(rootPid int) []procInfo {
		return []procInfo{
			{PID: rootPid, PPID: 1, PGID: rootPid, User: "root", Comm: "sudo"},
			{PID: childPID, PPID: rootPid, PGID: rootPid, User: "alcaspike-a", Comm: "claude"},
		}
	}

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit with residual child, stdout=%s", stdout.String())
	}
	fields := parseCancelLine(stdout.String())
	if !strings.Contains(fields["residual"], strconv.Itoa(childPID)) {
		t.Fatalf("residual = %q, want pid %d; stdout=%s", fields["residual"], childPID, stdout.String())
	}
}

func TestDriverCancelResidualDetachedChildTracked(t *testing.T) {
	child := exec.Command("sleep", "10")
	if err := child.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	childPID := child.Process.Pid
	defer func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	}()

	calls := 0
	rc := baseRunConfig(t)
	rc.turns = []string{"HANG"}
	rc.cancelAfter = 80 * time.Millisecond
	rc.cancelGrace = 100 * time.Millisecond
	rc.killWait = 100 * time.Millisecond
	rc.listProcs = func(rootPid int) []procInfo {
		calls++
		if calls <= 2 {
			return []procInfo{
				{PID: rootPid, PPID: 1, PGID: rootPid, User: "root", Comm: "sudo"},
				{PID: childPID, PPID: rootPid, PGID: childPID, User: "alcaspike-a", Comm: "helper"},
			}
		}
		// 取消後子程序被 reparent 到 PID 1 且保有獨立程序組；只有先前追蹤過才抓得到。
		return []procInfo{
			{PID: childPID, PPID: 1, PGID: childPID, User: "alcaspike-a", Comm: "helper"},
		}
	}

	var stdout, stderr bytes.Buffer
	code := runWithConfig(rc, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit with detached residual child, stdout=%s", stdout.String())
	}
	fields := parseCancelLine(stdout.String())
	if !strings.Contains(fields["residual"], strconv.Itoa(childPID)) {
		t.Fatalf("residual = %q, want pid %d; stdout=%s", fields["residual"], childPID, stdout.String())
	}
	if !strings.Contains(fields["descendants"], strconv.Itoa(childPID)) {
		t.Fatalf("descendants = %q, want pid %d; stdout=%s", fields["descendants"], childPID, stdout.String())
	}
}

func TestDetectVersionNoDirectFallbackAsUser(t *testing.T) {
	dir := t.TempDir()
	sudo := filepath.Join(dir, "sudo")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := detectVersion(fakeClaudePath(t), "alcaspike-a", t.TempDir(), t.TempDir(), dir)
	if got != "unknown" {
		t.Fatalf("detectVersion = %q, want unknown when test-user execution fails", got)
	}
}

func TestDetectEnginePIDAndDescendants(t *testing.T) {
	procs := []procInfo{
		{PID: 100, PPID: 1, PGID: 100, User: "root", Comm: "sudo"},
		{PID: 101, PPID: 100, PGID: 100, User: "root", Comm: "env"},
		{PID: 102, PPID: 101, PGID: 100, User: "alcaspike-a", Comm: "/Users/Shared/AlcaSpike/bin/claude"},
		{PID: 103, PPID: 102, PGID: 100, User: "alcaspike-a", Comm: "node"},
	}
	pid, u := detectEnginePID(100, procs, "/Users/Shared/AlcaSpike/bin/claude", "alcaspike-a")
	if pid != 102 || u != "alcaspike-a" {
		t.Fatalf("detectEnginePID = (%d, %q), want (102, alcaspike-a)", pid, u)
	}
	desc := descendantPIDs(100, procs)
	want := []int{101, 102, 103}
	if !reflect.DeepEqual(desc, want) {
		t.Fatalf("descendantPIDs = %v, want %v", desc, want)
	}
	// comm 被截短時仍能以 basename 比對。
	procs[2].Comm = "claude"
	pid, _ = detectEnginePID(100, procs, "/Users/Shared/AlcaSpike/bin/claude", "alcaspike-a")
	if pid != 102 {
		t.Fatalf("detectEnginePID with short comm = %d, want 102", pid)
	}
	// sudo 直接 exec 引擎時，rootPid 本身就是測試帳號的 claude。
	direct := []procInfo{
		{PID: 200, PPID: 1, PGID: 200, User: "alcaspike-a", Comm: "/Users/Shared/AlcaSpike/bin/claude"},
	}
	pid, u = detectEnginePID(200, direct, "/Users/Shared/AlcaSpike/bin/claude", "alcaspike-a")
	if pid != 200 || u != "alcaspike-a" {
		t.Fatalf("detectEnginePID direct exec = (%d, %q), want (200, alcaspike-a)", pid, u)
	}
}

func TestDriverReportsEnginePID(t *testing.T) {
	rc := baseRunConfig(t)
	rc.turns = []string{"Hello"}
	rc.listProcs = func(rootPid int) []procInfo {
		return []procInfo{{PID: rootPid, PPID: 1, PGID: rootPid, User: "tester", Comm: "fake-claude.sh"}}
	}
	var stdout, stderr bytes.Buffer
	if code := runWithConfig(rc, &stdout, &stderr); code != 0 {
		t.Fatalf("code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "ENGINE ") {
		t.Fatalf("stdout missing ENGINE line:\n%s", stdout.String())
	}
}
