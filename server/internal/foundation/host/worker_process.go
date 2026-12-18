package host

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	defaultWorkerPath = "/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	workerTermGrace   = 5 * time.Second
	workerKillGrace   = 2 * time.Second
)

var errWorkerStopUnconfirmed = errors.New("host: 無法確認程序組已停止")

type processSpec struct {
	Path  string
	Args  []string
	Env   []string
	Dir   string
	Stdin []byte
}

type processHandle interface {
	Output() <-chan json.RawMessage
	Wait() (int, error)
	Stop() error
}

type processRunner interface {
	Start(context.Context, processSpec) (processHandle, error)
}

type osProcessRunner struct{}

func (osProcessRunner) Start(ctx context.Context, spec processSpec) (processHandle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec.Path == "" {
		return nil, errors.New("host: 缺少引擎執行檔")
	}

	cmd := exec.Command(spec.Path, spec.Args...)
	env := make([]string, len(spec.Env))
	copy(env, spec.Env)
	cmd.Env = env
	cmd.Dir = spec.Dir
	cmd.Stdin = bytes.NewReader(spec.Stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("host: 建立引擎 stdout: %w", err)
	}
	cmd.Stdout = stdoutW
	if err := cmd.Start(); err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("host: 啟動引擎程序: %w", err)
	}
	_ = stdoutW.Close()
	cmd.Env = nil

	p := &osProcess{
		cmd:        cmd,
		pgid:       cmd.Process.Pid,
		out:        make(chan json.RawMessage, 1024),
		readerDone: make(chan struct{}),
		reaped:     make(chan struct{}),
		cancelCh:   make(chan struct{}),
	}
	p.started, _ = processStartIdentity(p.pgid)
	go p.readLoop(stdoutR)
	go p.reap()
	return p, nil
}

type osProcess struct {
	cmd        *exec.Cmd
	pgid       int
	started    string
	out        chan json.RawMessage
	readerDone chan struct{}
	reaped     chan struct{}
	cancelCh   chan struct{}
	cancelOnce sync.Once
	stopMu     sync.Mutex
	exitCode   int
	waitErr    error
}

func (p *osProcess) identity() (int, string, error) {
	if p.started == "" {
		return p.pgid, "", errWorkerStopUnconfirmed
	}
	return p.pgid, p.started, nil
}

func (p *osProcess) Output() <-chan json.RawMessage { return p.out }

func (p *osProcess) readLoop(r io.Reader) {
	defer close(p.readerDone)
	defer close(p.out)
	if closer, ok := r.(io.Closer); ok {
		defer closer.Close()
	}
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && len(trimmed) <= maxFrameSize && json.Valid(trimmed) {
				msg := append(json.RawMessage(nil), trimmed...)
				select {
				case p.out <- msg:
				case <-p.cancelCh:
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *osProcess) reap() {
	p.waitErr = p.cmd.Wait()
	p.cmd.Stdin = nil
	p.cmd.Stdout = nil
	p.exitCode = exitCodeFromState(p.cmd.ProcessState)
	close(p.reaped)
}

func (p *osProcess) Wait() (int, error) {
	<-p.reaped
	<-p.readerDone
	return p.exitCode, p.waitErr
}

func exitCodeFromState(state *os.ProcessState) int {
	if state == nil {
		return 1
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); ok {
		if ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ws.ExitStatus()
	}
	code := state.ExitCode()
	if code < 0 {
		return 1
	}
	return code
}

func (p *osProcess) Stop() error {
	return p.stopWithGrace(workerTermGrace, workerKillGrace)
}

// Status-only probes use a shorter shutdown budget than engine turns.
func (p *osProcess) stopWithGrace(termGrace, killGrace time.Duration) error {
	p.stopMu.Lock()
	defer p.stopMu.Unlock()
	p.cancelOnce.Do(func() { close(p.cancelCh) })

	if waitProcessGroupGone(p.pgid, time.Now()) {
		return nil
	}
	if !p.canSignalGroup() {
		return errWorkerStopUnconfirmed
	}
	_ = syscall.Kill(-p.pgid, syscall.SIGTERM)
	termDeadline := time.Now().Add(termGrace)
	if waitClosed(p.reaped, termDeadline) && waitProcessGroupGone(p.pgid, termDeadline) {
		return nil
	}

	if !p.canSignalGroup() {
		return errWorkerStopUnconfirmed
	}
	_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
	killDeadline := time.Now().Add(killGrace)
	if waitClosed(p.reaped, killDeadline) && waitProcessGroupGone(p.pgid, killDeadline) {
		return nil
	}
	return errWorkerStopUnconfirmed
}

func waitClosed(done <-chan struct{}, deadline time.Time) bool {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func waitProcessGroupGone(pgid int, deadline time.Time) bool {
	if pgid <= 0 {
		return true
	}
	for {
		err := syscall.Kill(-pgid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func buildClaudeEnv(self WorkerIdentity, token []byte) []string {
	env := []string{
		"PATH=" + defaultWorkerPath,
		"HOME=" + self.Home,
		"CLAUDE_CONFIG_DIR=" + filepath.Join(self.Home, ".claude"),
	}
	if len(token) > 0 {
		env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+string(token))
	}
	return env
}

func buildInstructionPrompt(bundle protocol.Bundle) string {
	var instruction string
	if content, ok := bundle.InstructionFiles["CLAUDE.md"]; ok {
		instruction = string(content)
	} else if content, ok := bundle.InstructionFiles["AGENTS.md"]; ok {
		instruction = string(content)
	} else {
		names := make([]string, 0, len(bundle.InstructionFiles))
		for name := range bundle.InstructionFiles {
			names = append(names, name)
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, name := range names {
			if len(bundle.InstructionFiles[name]) > 0 {
				parts = append(parts, string(bundle.InstructionFiles[name]))
			}
		}
		instruction = strings.Join(parts, "\n\n")
	}
	appendPrompt := strings.TrimSpace(bundle.AppendPrompt)
	switch {
	case strings.TrimSpace(instruction) == "":
		return appendPrompt
	case appendPrompt == "":
		return instruction
	default:
		return strings.TrimRight(instruction, "\n") + "\n\n" + appendPrompt
	}
}

func buildClaudeArgs(p workerStartParams) []string {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--model", p.Model,
	}
	if p.ResumeRef != "" {
		args = append(args, "--resume", p.ResumeRef)
	}
	args = append(args,
		"--permission-mode", "dontAsk",
		"--allowedTools", "Read,Grep,Glob",
		"--restricted",
		"--strict-mcp-config",
	)
	if prompt := buildInstructionPrompt(p.Bundle); prompt != "" {
		args = append(args, "--append-system-prompt", prompt)
	}
	return args
}

type claudeUserMessage struct {
	Type    string `json:"type"`
	Message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

func buildClaudeInput(bundle protocol.Bundle) ([]byte, error) {
	texts := make([]string, 0, len(bundle.Input))
	for _, part := range bundle.Input {
		if part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	var msg claudeUserMessage
	msg.Type = "user"
	msg.Message.Role = "user"
	msg.Message.Content = strings.Join(texts, "\n\n")
	encoded, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("host: 序列化引擎輸入: %w", err)
	}
	return append(encoded, '\n'), nil
}

type workspaceManifest struct {
	path    string
	exists  bool
	sha256  string
	files   map[string]protocol.FileHash
	version string
}

func resolveFrozenWorkspace(workspaceRoot, home, version string) (string, workspaceManifest, error) {
	if !safePathComponent(version) {
		return "", workspaceManifest{}, invalidRequest("errors.invalid_workspace_version")
	}
	roots := make([]string, 0, 3)
	if workspaceRoot != "" {
		roots = append(roots, workspaceRoot)
	}
	if home != "" {
		roots = append(roots, filepath.Join(home, ".alca", "workspaces"), home)
	}
	if len(roots) == 0 {
		return "", workspaceManifest{}, invalidRequest("errors.invalid_request")
	}

	candidates := []string{
		version,
		filepath.Join("workspaces", version),
		filepath.Join(".alca", "workspaces", version),
	}
	seen := make(map[string]struct{}, len(roots))
	for _, rootPath := range roots {
		rootPath = filepath.Clean(rootPath)
		if rootPath == "." || rootPath == string(filepath.Separator) {
			continue
		}
		if _, ok := seen[rootPath]; ok {
			continue
		}
		seen[rootPath] = struct{}{}
		root, err := os.OpenRoot(rootPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", workspaceManifest{}, fmt.Errorf("host: 開啟工作區根目錄: %w", err)
		}
		dir, manifest, found, findErr := findFrozenWorkspaceInRoot(root, rootPath, candidates)
		_ = root.Close()
		if findErr != nil {
			return "", workspaceManifest{}, findErr
		}
		if found {
			return dir, manifest, nil
		}
	}
	return "", workspaceManifest{}, notFound("errors.workspace_not_found")
}

func findFrozenWorkspaceInRoot(root *os.Root, rootPath string, candidates []string) (string, workspaceManifest, bool, error) {
	for _, candidate := range candidates {
		ok, err := rootPathIsDir(root, candidate)
		if err != nil {
			return "", workspaceManifest{}, false, err
		}
		if !ok {
			continue
		}
		manifestRel := filepath.Join(candidate, "manifest.json")
		manifest := workspaceManifest{path: filepath.Join(rootPath, manifestRel)}
		info, err := root.Lstat(manifestRel)
		switch {
		case err == nil:
			if info.Mode()&os.ModeSymlink != 0 {
				return "", workspaceManifest{}, false, fmt.Errorf("%w: %s", errSymlink, manifestRel)
			}
			if !info.Mode().IsRegular() {
				return "", workspaceManifest{}, false, fmt.Errorf("host: frozen manifest 不是普通檔案: %s", manifestRel)
			}
			file, err := root.Open(manifestRel)
			if err != nil {
				return "", workspaceManifest{}, false, fmt.Errorf("host: 開啟 frozen manifest: %w", err)
			}
			data, readErr := io.ReadAll(io.LimitReader(file, maxFrameSize+1))
			closeErr := file.Close()
			if readErr != nil {
				return "", workspaceManifest{}, false, fmt.Errorf("host: 讀取 frozen manifest: %w", readErr)
			}
			if closeErr != nil {
				return "", workspaceManifest{}, false, fmt.Errorf("host: 關閉 frozen manifest: %w", closeErr)
			}
			if len(data) > maxFrameSize {
				return "", workspaceManifest{}, false, fmt.Errorf("host: frozen manifest 超過大小上限")
			}
			if err := loadWorkspaceManifest(&manifest, data); err != nil {
				return "", workspaceManifest{}, false, err
			}
		case errors.Is(err, os.ErrNotExist):
			continue
		default:
			return "", workspaceManifest{}, false, fmt.Errorf("host: 檢查 frozen manifest: %w", err)
		}
		return filepath.Join(rootPath, candidate), manifest, true, nil
	}
	return "", workspaceManifest{}, false, nil
}

func verifyWorkspaceManifest(workspaceDir string, manifest workspaceManifest) error {
	if !manifest.exists {
		return fmt.Errorf("host: 缺少 frozen manifest")
	}
	info, err := os.Lstat(manifest.path)
	if err != nil {
		return fmt.Errorf("host: 檢查 frozen manifest: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("host: frozen manifest 已失效")
	}
	data, err := os.ReadFile(manifest.path)
	if err != nil {
		return fmt.Errorf("host: 讀取 frozen manifest: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != manifest.sha256 {
		return fmt.Errorf("host: frozen manifest 在執行期間變動")
	}
	var decoded struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("host: 解析 frozen manifest: %w", err)
	}
	if decoded.Version != manifest.version {
		return fmt.Errorf("host: frozen manifest 版本在執行期間變動")
	}
	if err := verifyTreeFiles(workspaceDir, manifest.files); err != nil {
		return err
	}
	return nil
}

func loadWorkspaceManifest(manifest *workspaceManifest, data []byte) error {
	var decoded struct {
		Version string              `json:"version"`
		Files   []protocol.FileHash `json:"files"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("host: 解析 frozen manifest: %w", err)
	}
	if decoded.Files == nil {
		return fmt.Errorf("host: frozen manifest 缺少檔案清單")
	}
	files := make(map[string]protocol.FileHash, len(decoded.Files))
	for _, entry := range decoded.Files {
		name := filepath.FromSlash(entry.Name)
		if name == "" || name == "." || name == "manifest.json" || !safeRelativePath(name) || filepath.Clean(name) != name || filepath.IsAbs(name) {
			return fmt.Errorf("host: frozen manifest 含無效路徑 %q", entry.Name)
		}
		if name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("host: frozen manifest 含跳出路徑 %q", entry.Name)
		}
		if _, exists := files[name]; exists {
			return fmt.Errorf("host: frozen manifest 含重複路徑 %q", entry.Name)
		}
		if entry.Size < 0 || !validSHA256(entry.SHA256) {
			return fmt.Errorf("host: frozen manifest 檔案 %q 的 hash 或大小無效", entry.Name)
		}
		files[name] = entry
	}
	sum := sha256.Sum256(data)
	manifest.exists = true
	manifest.sha256 = hex.EncodeToString(sum[:])
	manifest.files = files
	manifest.version = decoded.Version
	return nil
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, char := range value {
		if !strings.ContainsRune("0123456789abcdef", unicode.ToLower(char)) {
			return false
		}
	}
	return true
}

func verifyTreeFiles(root string, want map[string]protocol.FileHash) error {
	seen := make(map[string]struct{}, len(want))
	err := filepath.WalkDir(root, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("host: frozen workspace 含 symlink: %s", name)
		}
		if entry.IsDir() {
			if name != root {
				rel, err := filepath.Rel(root, name)
				if err != nil {
					return err
				}
				if _, ok := want[rel]; ok {
					return fmt.Errorf("host: frozen workspace 目錄與檔案清單衝突: %s", rel)
				}
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("host: frozen workspace 含特殊檔案: %s", name)
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if rel == "manifest.json" {
			return nil
		}
		expected, ok := want[rel]
		if !ok {
			return fmt.Errorf("host: frozen workspace 含多餘檔案: %s", rel)
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("host: 讀取 frozen 檔案 %q: %w", rel, err)
		}
		if info.Size() != expected.Size {
			return fmt.Errorf("host: frozen 檔案 %q 大小不符", rel)
		}
		hash, _, err := hashRegularFile(name)
		if err != nil {
			return fmt.Errorf("host: 計算 frozen 檔案 %q: %w", rel, err)
		}
		if hash != expected.SHA256 {
			return fmt.Errorf("host: frozen 檔案 %q hash 不符", rel)
		}
		seen[rel] = struct{}{}
		return nil
	})
	if err != nil {
		return err
	}
	for name := range want {
		if _, ok := seen[name]; !ok {
			return fmt.Errorf("host: frozen workspace 缺少檔案: %s", name)
		}
	}
	return nil
}

func hashRegularFile(name string) (string, int64, error) {
	file, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	hasher := sha256.New()
	size, err := io.Copy(hasher, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, nil
}

func rootPathIsDir(root *os.Root, rel string) (bool, error) {
	if rel == "" || rel == "." {
		return true, nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	current := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if current == "" {
			current = part
		} else {
			current = filepath.Join(current, part)
		}
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("host: 檢查工作區路徑: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("%w: %s", errSymlink, current)
		}
		if !info.IsDir() {
			if current == rel {
				return false, nil
			}
			return false, fmt.Errorf("host: 工作區路徑不是目錄: %s", current)
		}
	}
	return true, nil
}

func writeBundle(home, runID, attemptID string, bundle protocol.Bundle) (string, error) {
	if !safePathComponent(runID) || !safePathComponent(attemptID) {
		return "", invalidRequest("errors.invalid_attempt_reference")
	}
	homeRoot, err := os.OpenRoot(home)
	if err != nil {
		return "", fmt.Errorf("host: 開啟成員家目錄: %w", err)
	}
	defer homeRoot.Close()

	rel := ""
	for _, part := range []string{".alca", "runs", runID, attemptID} {
		if rel == "" {
			rel = part
		} else {
			rel = filepath.Join(rel, part)
		}
		info, err := homeRoot.Lstat(rel)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := homeRoot.Mkdir(rel, 0o700); err != nil {
				return "", fmt.Errorf("host: 建立嘗試目錄: %w", err)
			}
		case err != nil:
			return "", fmt.Errorf("host: 檢查嘗試目錄: %w", err)
		default:
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("%w: %s", errSymlink, rel)
			}
			if !info.IsDir() {
				return "", fmt.Errorf("host: 嘗試目錄不是目錄: %s", rel)
			}
		}
	}

	attemptRoot, err := homeRoot.OpenRoot(rel)
	if err != nil {
		return "", fmt.Errorf("host: 開啟嘗試目錄: %w", err)
	}
	defer attemptRoot.Close()

	names := make([]string, 0, len(bundle.InstructionFiles))
	for name := range bundle.InstructionFiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !safeRelativePath(name) {
			return "", invalidRequest("errors.invalid_instruction_file")
		}
		if dir := filepath.Dir(name); dir != "." {
			if err := ensureRootDirs(attemptRoot, dir); err != nil {
				return "", err
			}
		}
		file, err := attemptRoot.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return "", fmt.Errorf("host: 寫入指令檔: %w", err)
		}
		_, writeErr := file.Write(bundle.InstructionFiles[name])
		closeErr := file.Close()
		if writeErr != nil {
			return "", fmt.Errorf("host: 寫入指令檔: %w", writeErr)
		}
		if closeErr != nil {
			return "", fmt.Errorf("host: 關閉指令檔: %w", closeErr)
		}
		if err := attemptRoot.Chmod(name, 0o600); err != nil {
			return "", fmt.Errorf("host: 設定指令檔權限: %w", err)
		}
	}
	return filepath.Join(home, rel), nil
}

func ensureRootDirs(root *os.Root, rel string) error {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	current := ""
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if current == "" {
			current = part
		} else {
			current = filepath.Join(current, part)
		}
		info, err := root.Lstat(current)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := root.Mkdir(current, 0o700); err != nil {
				return fmt.Errorf("host: 建立指令檔目錄: %w", err)
			}
		case err != nil:
			return fmt.Errorf("host: 檢查指令檔目錄: %w", err)
		default:
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %s", errSymlink, current)
			}
			if !info.IsDir() {
				return fmt.Errorf("host: 指令檔路徑不是目錄: %s", current)
			}
		}
	}
	return nil
}

type workerTimer interface {
	Stop() bool
}

type workerClock interface {
	Now() time.Time
	AfterFunc(time.Duration, func()) workerTimer
}

type realWorkerClock struct{}

func (realWorkerClock) Now() time.Time { return time.Now() }

func (realWorkerClock) AfterFunc(d time.Duration, f func()) workerTimer {
	return time.AfterFunc(d, f)
}

// VerifyFrozenWorkspace 核對 files 產出的版本與 coordinator 保存的可信 manifest 雜湊。
// worker 的啟動與收尾共用相同的完整樹驗證。
func VerifyFrozenWorkspace(dir, version, manifestSHA256 string) error {
	if !safePathComponent(version) || !validSHA256(manifestSHA256) {
		return invalidRequest("errors.invalid_workspace_version")
	}
	file, err := os.Open(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxFrameSize+1))
	if err != nil {
		return err
	}
	if len(raw) > maxFrameSize {
		return workerUnavailable("errors.workspace_integrity")
	}
	manifest := workspaceManifest{path: filepath.Join(dir, "manifest.json")}
	if err := loadWorkspaceManifest(&manifest, raw); err != nil {
		return err
	}
	if manifest.version != version || manifest.sha256 != manifestSHA256 {
		return workerUnavailable("errors.workspace_integrity")
	}
	return verifyWorkspaceManifest(dir, manifest)
}

func (p *osProcess) canSignalGroup() bool {
	current, err := processStartIdentity(p.pgid)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		// 本 worker 已回收主程序時，仍可收回它留下的原程序組。
		select {
		case <-p.reaped:
			return true
		default:
			return false
		}
	}
	return err == nil && p.started != "" && current == p.started
}
