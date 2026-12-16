package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type config struct {
	claudePath     string
	turnsRaw       string
	resume         string
	asUser         string
	configDir      string
	envRaw         string
	extraRaw       string
	eventsPath     string
	transcriptPath string
	cancelAfter    time.Duration
	cancelGrace    time.Duration
	killWait       time.Duration
}

type runConfig struct {
	claudePath     string
	turns          []string
	resume         string
	asUser         string
	configDir      string
	extraEnv       map[string]string
	extraArgs      []string
	eventsPath     string
	transcriptPath string
	cancelAfter    time.Duration
	cancelGrace    time.Duration
	killWait       time.Duration
	pathEnv        string
	home           string
	now            func() time.Time
	signalGroup    func(asUser string, euid, pgid int, sig syscall.Signal)
}

func main() {
	var cfg config
	var cancelAfter float64
	flag.StringVar(&cfg.claudePath, "claude", "claude", "path to the claude executable")
	flag.StringVar(&cfg.turnsRaw, "turns", "", "turns separated by ||")
	flag.StringVar(&cfg.resume, "resume", "", "session id to resume")
	flag.StringVar(&cfg.asUser, "as", "", "macOS account to run as (via sudo -u)")
	flag.StringVar(&cfg.configDir, "config-dir", "", "CLAUDE_CONFIG_DIR for the engine")
	flag.StringVar(&cfg.envRaw, "env", "", "extra environment entries K=V;K=V")
	flag.StringVar(&cfg.extraRaw, "extra", "", "extra arguments passed to claude")
	flag.StringVar(&cfg.eventsPath, "events", "", "write all engine events to this file")
	flag.StringVar(&cfg.transcriptPath, "transcript", "", "write a redacted in/out transcript jsonl to this file")
	flag.Float64Var(&cancelAfter, "cancel-after", 0, "seconds after sending the first turn to cancel the process group")
	flag.Parse()

	if cancelAfter < 0 {
		fmt.Fprintln(os.Stderr, "driver: -cancel-after must be >= 0")
		os.Exit(2)
	}
	cfg.cancelAfter = time.Duration(cancelAfter * float64(time.Second))
	cfg.cancelGrace = 5 * time.Second
	cfg.killWait = 2 * time.Second

	os.Exit(run(cfg, os.Stdout, os.Stderr))
}

func run(cfg config, stdout, stderr io.Writer) int {
	turns, err := parseTurns(cfg.turnsRaw)
	if err != nil {
		fmt.Fprintf(stderr, "driver: %v\n", err)
		return 2
	}
	extraEnv, err := parseEnv(cfg.envRaw)
	if err != nil {
		fmt.Fprintf(stderr, "driver: %v\n", err)
		return 2
	}
	extraArgs, err := splitExtraArgs(cfg.extraRaw)
	if err != nil {
		fmt.Fprintf(stderr, "driver: %v\n", err)
		return 2
	}
	rc := runConfig{
		claudePath:     cfg.claudePath,
		turns:          turns,
		resume:         cfg.resume,
		asUser:         cfg.asUser,
		configDir:      cfg.configDir,
		extraEnv:       extraEnv,
		extraArgs:      extraArgs,
		eventsPath:     cfg.eventsPath,
		transcriptPath: cfg.transcriptPath,
		cancelAfter:    cfg.cancelAfter,
		cancelGrace:    cfg.cancelGrace,
		killWait:       cfg.killWait,
		now:            time.Now,
	}
	return runWithConfig(rc, stdout, stderr)
}

func runWithConfig(rc runConfig, stdout, stderr io.Writer) int {
	if len(rc.turns) == 0 {
		fmt.Fprintln(stderr, "driver: no turns provided")
		return 2
	}
	if rc.cancelGrace <= 0 {
		rc.cancelGrace = 5 * time.Second
	}
	if rc.killWait <= 0 {
		rc.killWait = 2 * time.Second
	}
	if rc.now == nil {
		rc.now = time.Now
	}
	if rc.signalGroup == nil {
		rc.signalGroup = sendSignalToGroup
	}
	euid := os.Geteuid()
	if rc.pathEnv == "" {
		rc.pathEnv = os.Getenv("PATH")
		if rc.pathEnv == "" {
			rc.pathEnv = defaultPathEnv
		}
	}
	if rc.home == "" {
		rc.home = homeForUser(rc.asUser)
	}
	configDir := rc.configDir
	if configDir == "" {
		configDir = filepath.Join(rc.home, ".claude")
	}

	secrets := collectSecrets(rc.extraEnv)
	claudeArgs := buildClaudeArgs(rc.resume, rc.extraArgs)
	spec := buildLaunch(rc.claudePath, rc.asUser, rc.home, configDir, rc.pathEnv, rc.extraEnv, claudeArgs)

	eventsFile, eventsW, err := openWriter(rc.eventsPath)
	if err != nil {
		fmt.Fprintf(stderr, "driver: open events file: %v\n", err)
		return 1
	}
	defer closeWriter(eventsFile, eventsW)

	transcriptFile, transcriptW, err := openWriter(rc.transcriptPath)
	if err != nil {
		fmt.Fprintf(stderr, "driver: open transcript file: %v\n", err)
		return 1
	}
	defer closeWriter(transcriptFile, transcriptW)

	if transcriptW != nil {
		header := map[string]any{
			"_meta": map[string]string{
				"program":  "claude-code",
				"version":  detectVersion(rc.claudePath, rc.asUser, rc.home, configDir, rc.pathEnv),
				"recorded": rc.now().UTC().Format(time.RFC3339),
				"host":     hostDescription(),
			},
		}
		b, err := marshalJSON(header)
		if err != nil {
			fmt.Fprintf(stderr, "driver: encode transcript header: %v\n", err)
			return 1
		}
		if _, err := transcriptW.Write(append(b, '\n')); err != nil {
			fmt.Fprintf(stderr, "driver: write transcript header: %v\n", err)
			return 1
		}
		_ = transcriptW.Flush()
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(stderr, "driver: stdin pipe: %v\n", err)
		return 1
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		fmt.Fprintf(stderr, "driver: stdout pipe: %v\n", err)
		return 1
	}

	cmd := exec.Command(spec.name, spec.args...)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = redactWriter{w: stderr, secrets: secrets}
	cmd.Env = spec.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	start := rc.now()
	if err := cmd.Start(); err != nil {
		stdinR.Close()
		stdinW.Close()
		stdoutR.Close()
		stdoutW.Close()
		fmt.Fprintf(stderr, "driver: start %s: %v\n", spec.name, err)
		return 1
	}
	pgid := cmd.Process.Pid
	_ = stdinR.Close()
	_ = stdoutW.Close()
	defer stdinW.Close()
	defer stdoutR.Close()

	lineCh := make(chan []byte, 64)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(lineCh)
		scanner := bufio.NewScanner(stdoutR)
		scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			lineCh <- line
		}
		if err := scanner.Err(); err != nil {
			fmt.Fprintf(stderr, "driver: read stdout: %v\n", err)
		}
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	nextTurn := 0
	waiting := false
	var turnSentAt time.Time
	firstEvent := false
	sessionPrinted := false
	processExited := false
	var processErr error
	readerClosed := false

	var cancelTimer *time.Timer
	var cancelTimerC <-chan time.Time
	var plan *cancelPlan
	cancelArmed := false
	cancelling := false
	var termSentAt time.Time
	var killTimer *time.Timer
	var killTimerC <-chan time.Time
	var giveUpTimer *time.Timer
	var giveUpTimerC <-chan time.Time
	var pollTicker *time.Ticker
	var pollC <-chan time.Time
	sigkillSent := false
	cancelFinished := false
	var cancelExitAt time.Time
	cancelExited := false
	cancelWithin := false
	writeFailed := false

	stopTimers := func() {
		if cancelTimer != nil {
			cancelTimer.Stop()
			cancelTimer = nil
			cancelTimerC = nil
		}
		if killTimer != nil {
			killTimer.Stop()
			killTimer = nil
			killTimerC = nil
		}
		if giveUpTimer != nil {
			giveUpTimer.Stop()
			giveUpTimer = nil
			giveUpTimerC = nil
		}
		if pollTicker != nil {
			pollTicker.Stop()
			pollTicker = nil
			pollC = nil
		}
	}

	cancelPrinted := false
	printCancel := func() {
		if cancelPrinted {
			return
		}
		cancelPrinted = true
		stopTimers()
		fmt.Fprintf(stdout, "CANCEL pgid=%d term_s=%.3f sigkill=%t exited=%t within_limit=%t elapsed_s=%.3f\n",
			pgid, termSentAt.Sub(turnSentAt).Seconds(), sigkillSent, cancelExited, cancelWithin, cancelExitAt.Sub(turnSentAt).Seconds())
	}

	sendTurn := func(content string) error {
		line, err := buildUserLine(content)
		if err != nil {
			return err
		}
		if transcriptW != nil {
			redactedIn := redact(string(line), secrets)
			if _, err := transcriptW.WriteString(transcriptLine("in", redactedIn) + "\n"); err != nil {
				return err
			}
			_ = transcriptW.Flush()
		}
		if _, err := stdinW.Write(append(line, '\n')); err != nil {
			return err
		}
		return nil
	}

	for {
		if cancelling && !cancelFinished && !groupAlive(pgid) {
			cancelExitAt = rc.now()
			cancelExited = true
			cancelWithin = plan.exitedInTime(cancelExitAt)
			cancelFinished = true
		}

		if !waiting && !cancelling && !processExited && nextTurn < len(rc.turns) {
			if err := sendTurn(rc.turns[nextTurn]); err != nil {
				fmt.Fprintf(stderr, "driver: send turn %d: %v\n", nextTurn+1, err)
				writeFailed = true
				break
			}
			waiting = true
			turnSentAt = rc.now()
			if rc.cancelAfter > 0 && nextTurn == 0 && !cancelArmed {
				cancelArmed = true
				p := newCancelPlan(turnSentAt, rc.cancelAfter, rc.cancelGrace, rc.killWait)
				plan = &p
				cancelTimer = time.NewTimer(rc.cancelAfter)
				cancelTimerC = cancelTimer.C
			}
			continue
		}

		if !cancelling && readerClosed && processExited {
			break
		}
		if cancelling && cancelFinished {
			printCancel()
			break
		}

		select {
		case line, ok := <-lineCh:
			if !ok {
				readerClosed = true
				lineCh = nil
				continue
			}
			now := rc.now()
			if !firstEvent {
				firstEvent = true
				fmt.Fprintf(stdout, "MEASURE\tS3-M1\tfirst_event_s\t%.3f\ts\n", now.Sub(start).Seconds())
			}
			raw := redact(string(line), secrets)
			if eventsW != nil {
				if _, err := eventsW.WriteString(raw + "\n"); err != nil {
					fmt.Fprintf(stderr, "driver: write events: %v\n", err)
				}
				_ = eventsW.Flush()
			}
			if transcriptW != nil {
				if _, err := transcriptW.WriteString(transcriptLine("out", raw) + "\n"); err != nil {
					fmt.Fprintf(stderr, "driver: write transcript: %v\n", err)
				}
				_ = transcriptW.Flush()
			}
			info, valid := parseEvent(line)
			if !valid {
				continue
			}
			if info.SessionID != "" && !sessionPrinted {
				fmt.Fprintf(stdout, "SESSION %s\n", info.SessionID)
				sessionPrinted = true
			}
			if info.Type == "result" && waiting {
				if cancelTimer != nil {
					cancelTimer.Stop()
					cancelTimer = nil
					cancelTimerC = nil
				}
				waiting = false
				nextTurn++
				fmt.Fprintf(stdout, "MEASURE\tS3-M1\tturn_s\t%.3f\ts\n", now.Sub(turnSentAt).Seconds())
				fmt.Fprintf(stdout, "TURN %d %s\n", nextTurn, oneLine(redact(info.Result, secrets)))
				if nextTurn >= len(rc.turns) {
					_ = stdinW.Close()
				}
			}

		case <-cancelTimerC:
			cancelTimer = nil
			cancelTimerC = nil
			if !waiting || processExited || plan == nil {
				continue
			}
			cancelling = true
			termSentAt = rc.now()
			rc.signalGroup(rc.asUser, euid, pgid, syscall.SIGTERM)
			killDelay := plan.killAt.Sub(termSentAt)
			if killDelay < 0 {
				killDelay = 0
			}
			killTimer = time.NewTimer(killDelay)
			killTimerC = killTimer.C
			giveUpDelay := plan.giveUpAt.Sub(termSentAt)
			if giveUpDelay < 0 {
				giveUpDelay = 0
			}
			giveUpTimer = time.NewTimer(giveUpDelay)
			giveUpTimerC = giveUpTimer.C
			pollTicker = time.NewTicker(20 * time.Millisecond)
			pollC = pollTicker.C

		case <-killTimerC:
			killTimer = nil
			killTimerC = nil
			if groupAlive(pgid) {
				rc.signalGroup(rc.asUser, euid, pgid, syscall.SIGKILL)
				sigkillSent = true
			}

		case <-giveUpTimerC:
			giveUpTimer = nil
			giveUpTimerC = nil
			cancelExitAt = rc.now()
			cancelExited = !groupAlive(pgid)
			cancelWithin = cancelExited
			if !cancelExited {
				rc.signalGroup(rc.asUser, euid, pgid, syscall.SIGKILL)
			}
			cancelFinished = true

		case <-pollC:
			if !groupAlive(pgid) {
				cancelExitAt = rc.now()
				cancelExited = true
				cancelWithin = plan.exitedInTime(cancelExitAt)
				cancelFinished = true
			}

		case err := <-waitCh:
			processExited = true
			processErr = err
			waitCh = nil
		}

		if cancelFinished {
			printCancel()
			break
		}
	}

	stopTimers()
	_ = stdinW.Close()

	if writeFailed {
		rc.signalGroup(rc.asUser, euid, pgid, syscall.SIGKILL)
	}
	if waitCh != nil {
		select {
		case err := <-waitCh:
			processExited = true
			processErr = err
		case <-time.After(2 * time.Second):
		}
	}
	select {
	case <-readerDone:
	case <-time.After(500 * time.Millisecond):
		_ = stdoutR.Close()
		select {
		case <-readerDone:
		case <-time.After(500 * time.Millisecond):
		}
	}

	if cancelling {
		if !cancelFinished {
			fmt.Fprintln(stderr, "driver: cancel did not complete")
			return 1
		}
		return 0
	}
	if writeFailed {
		return 1
	}
	if nextTurn < len(rc.turns) || waiting {
		fmt.Fprintf(stderr, "driver: engine exited before completing turns (%d/%d)\n", nextTurn, len(rc.turns))
		if processErr != nil {
			fmt.Fprintf(stderr, "driver: engine error: %v\n", processErr)
		}
		return 1
	}
	if processErr != nil {
		fmt.Fprintf(stderr, "driver: engine exited with error: %v\n", processErr)
		return 1
	}
	return 0
}

func groupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
}

func sendSignalToGroup(asUser string, euid, pgid int, sig syscall.Signal) {
	if pgid <= 0 {
		return
	}
	if asUser == "" || euid == 0 {
		_ = syscall.Kill(-pgid, sig)
		return
	}
	for _, argv := range buildSudoKillCommands(asUser, pgid, sig) {
		if len(argv) == 0 {
			continue
		}
		if err := exec.Command(argv[0], argv[1:]...).Run(); err == nil {
			return
		}
	}
}

func homeForUser(asUser string) string {
	if asUser == "" {
		if home := os.Getenv("HOME"); home != "" {
			return home
		}
		return "."
	}
	if u, err := user.Lookup(asUser); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return filepath.Join("/Users", asUser)
}

func openWriter(path string) (*os.File, *bufio.Writer, error) {
	if path == "" {
		return nil, nil, nil
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, err
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, nil, err
	}
	return f, bufio.NewWriter(f), nil
}

func closeWriter(f *os.File, w *bufio.Writer) {
	if w != nil {
		_ = w.Flush()
	}
	if f != nil {
		_ = f.Close()
	}
}

func detectVersion(claudePath, asUser, home, configDir, pathEnv string) string {
	direct := buildLaunch(claudePath, "", home, configDir, pathEnv, nil, []string{"--version"})
	if v := runVersion(direct); v != "" {
		return v
	}
	if asUser != "" {
		viaUser := buildLaunch(claudePath, asUser, home, configDir, pathEnv, nil, []string{"--version"})
		if v := runVersion(viaUser); v != "" {
			return v
		}
	}
	return "unknown"
}

func runVersion(spec launchSpec) string {
	cmd := exec.Command(spec.name, spec.args...)
	cmd.Env = spec.env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.Split(string(out), "\n")[0])
}

func hostDescription() string {
	if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
		ver := strings.TrimSpace(string(out))
		build := ""
		if b, err := exec.Command("sw_vers", "-buildVersion").Output(); err == nil {
			build = strings.TrimSpace(string(b))
		}
		if build != "" {
			return fmt.Sprintf("macOS %s (%s)", ver, build)
		}
		return "macOS " + ver
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}
