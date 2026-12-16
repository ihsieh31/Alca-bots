package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/spikes/internal/report"
)

type turn struct {
	RunID         string `json:"run_id"`
	Check         string `json:"check"`
	SessionID     string `json:"session_id"`
	Answer        string `json:"answer"`
	Engine        string `json:"engine"`
	EngineVersion string `json:"engine_version"`
	OSUser        string `json:"os_user"`
	FinishedAt    string `json:"finished_at"`
}

type pageData struct {
	HasTurn       bool
	Stale         bool
	Turn          turn
	GeneratedAt   string
	Host          string
	TLS           bool
	TailscaleUser string
}

type reportJSON struct {
	TurnPresent   bool   `json:"turn_present"`
	Stale         bool   `json:"stale"`
	RunID         string `json:"run_id"`
	Check         string `json:"check"`
	SessionID     string `json:"session_id"`
	Answer        string `json:"answer"`
	Engine        string `json:"engine"`
	EngineVersion string `json:"engine_version"`
	OSUser        string `json:"os_user"`
	FinishedAt    string `json:"finished_at"`
	GeneratedAt   string `json:"generated_at"`
	Host          string `json:"host"`
	TLS           bool   `json:"tls"`
	TailscaleUser string `json:"tailscale_user"`
}

type requestInfo struct {
	Host          string
	TLS           bool
	TailscaleUser string
}

type diag struct {
	turnPath string
	runID    string
	token    string
	report   *report.Report
	now      func() time.Time
}

var pageTmpl = template.Must(template.New("page").Parse(pageHTML))

const pageHTML = `<!DOCTYPE html>
<html lang="zh-Hant">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Alca M0-4 診斷頁</title>
<style>
  :root { color-scheme: light dark; }
  body { margin: 0; padding: 16px; font-family: -apple-system, BlinkMacSystemFont, "Helvetica Neue", sans-serif; line-height: 1.5; background: #f5f5f7; color: #1d1d1f; }
  main { max-width: 720px; margin: 0 auto; }
  h1 { font-size: 1.4rem; margin: 0 0 16px; }
  .card { background: #fff; border-radius: 12px; padding: 16px; margin-bottom: 12px; box-shadow: 0 1px 3px rgba(0,0,0,.12); }
  dl { margin: 0; display: grid; grid-template-columns: max-content 1fr; gap: 6px 12px; }
  dt { color: #6e6e73; }
  dd { margin: 0; overflow-wrap: anywhere; }
  .answer { white-space: pre-wrap; overflow-wrap: anywhere; }
  .warn { color: #b25000; font-weight: 600; }
  .ok { color: #1b7f3b; }
  @media (prefers-color-scheme: dark) {
    body { background: #000; color: #f5f5f7; }
    .card { background: #1c1c1e; box-shadow: none; }
    dt { color: #98989d; }
    .warn { color: #ffb340; }
    .ok { color: #4cd964; }
  }
</style>
</head>
<body>
<main>
  <h1>Alca M0-4 手機連線診斷</h1>
  {{if .HasTurn}}
  <section class="card">
    <dl>
      <dt>回合識別</dt><dd>{{.Turn.SessionID}}</dd>
      <dt>答案</dt><dd class="answer">{{.Turn.Answer}}</dd>
      <dt>引擎</dt><dd>{{.Turn.Engine}}</dd>
      <dt>引擎版本</dt><dd>{{.Turn.EngineVersion}}</dd>
      <dt>OS 帳號</dt><dd>{{.Turn.OSUser}}</dd>
      <dt>完成時間</dt><dd>{{.Turn.FinishedAt}}</dd>
      <dt>檢查</dt><dd>{{.Turn.Check}}</dd>
    </dl>
  </section>
  {{else}}
  <section class="card">
    <p class="warn">本次 run 尚未完成 M0-1</p>
    {{if .Stale}}
    <p>回合結果檔的 run_id 與本次 run 不符；M0-1 完成後重新整理即可顯示。</p>
    {{else}}
    <p>找不到回合結果檔；M0-1 完成後重新整理即可顯示。</p>
    {{end}}
  </section>
  {{end}}
  <section class="card">
    <dl>
      <dt>頁面產生時間</dt><dd>{{.GeneratedAt}}</dd>
      <dt>Host</dt><dd>{{.Host}}</dd>
      <dt>TLS</dt><dd>{{if .TLS}}<span class="ok">true</span>{{else}}<span class="warn">false</span>{{end}}</dd>
      {{if .TailscaleUser}}<dt>Tailscale 使用者</dt><dd>{{.TailscaleUser}}</dd>{{end}}
    </dl>
  </section>
</main>
</body>
</html>
`

func newDiag(turnPath, runID, token string, out io.Writer) *diag {
	return &diag{
		turnPath: turnPath,
		runID:    runID,
		token:    token,
		report:   report.New(out),
		now:      time.Now,
	}
}

func (d *diag) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", d.handlePage)
	mux.HandleFunc("GET /report.json", d.handleReport)
	mux.HandleFunc("GET /healthz", d.handleHealth)
	return mux
}

func (d *diag) authorized(r *http.Request) bool {
	got := r.URL.Query().Get("k")
	if got == "" || d.token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(d.token)) == 1
}

func (d *diag) handlePage(w http.ResponseWriter, r *http.Request) {
	if !d.authorized(r) {
		http.NotFound(w, r)
		return
	}
	t, present, stale, err := loadTurn(d.turnPath, d.runID)
	if err != nil {
		log.Printf("diag: %v", err)
		http.Error(w, "讀取回合結果失敗", http.StatusInternalServerError)
		return
	}
	info := requestDetails(r)
	d.report.Info("M0-4", fmt.Sprintf("page served host=%s tls=%t", info.Host, info.TLS))

	data := pageData{
		HasTurn:       present,
		Stale:         stale,
		Turn:          t,
		GeneratedAt:   d.now().Format(time.RFC3339),
		Host:          info.Host,
		TLS:           info.TLS,
		TailscaleUser: info.TailscaleUser,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := pageTmpl.Execute(w, data); err != nil {
		log.Printf("diag: render page: %v", err)
	}
}

func (d *diag) handleReport(w http.ResponseWriter, r *http.Request) {
	if !d.authorized(r) {
		http.NotFound(w, r)
		return
	}
	t, present, stale, err := loadTurn(d.turnPath, d.runID)
	if err != nil {
		log.Printf("diag: %v", err)
		http.Error(w, "讀取回合結果失敗", http.StatusInternalServerError)
		return
	}
	info := requestDetails(r)
	resp := reportJSON{
		TurnPresent:   present,
		Stale:         stale,
		RunID:         t.RunID,
		Check:         t.Check,
		SessionID:     t.SessionID,
		Answer:        t.Answer,
		Engine:        t.Engine,
		EngineVersion: t.EngineVersion,
		OSUser:        t.OSUser,
		FinishedAt:    t.FinishedAt,
		GeneratedAt:   d.now().Format(time.RFC3339),
		Host:          info.Host,
		TLS:           info.TLS,
		TailscaleUser: info.TailscaleUser,
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		log.Printf("diag: write report: %v", err)
	}
}

func (d *diag) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok")
}

func loadTurn(path, runID string) (turn, bool, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return turn{}, false, false, nil
		}
		return turn{}, false, false, fmt.Errorf("read turn file: %w", err)
	}
	var t turn
	if err := json.Unmarshal(data, &t); err != nil {
		return turn{}, false, false, fmt.Errorf("parse turn file: %w", err)
	}
	if runID != "" && t.RunID != runID {
		return turn{}, false, true, nil
	}
	return t, true, false, nil
}

func requestDetails(r *http.Request) requestInfo {
	tls := r.TLS != nil
	if xfp := r.Header.Get("X-Forwarded-Proto"); xfp != "" {
		first := strings.TrimSpace(strings.Split(xfp, ",")[0])
		tls = strings.EqualFold(first, "https")
	}
	return requestInfo{
		Host:          r.Host,
		TLS:           tls,
		TailscaleUser: r.Header.Get("Tailscale-User-Login"),
	}
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid -addr %q: %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("-addr %q must be a loopback address", addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return fmt.Errorf("-addr %q must be a loopback address", addr)
		}
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("resolve -addr host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("-addr host %q did not resolve", host)
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return fmt.Errorf("-addr %q resolves to non-loopback %s", addr, ip)
		}
	}
	return nil
}

func newToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func serve(srv *http.Server, ln net.Listener, ttl time.Duration) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()
	timer := time.NewTimer(ttl)
	defer timer.Stop()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-timer.C:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
		err := <-errCh
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("diag", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:7801", "要監聽的 loopback 位址")
	turnPath := fs.String("turn", "spikes/logs/m0-turn.json", "M0-1 回合結果 JSON 檔")
	runID := fs.String("run-id", "", "本次 verify-host 的 run ID；回合檔 run_id 不符時視為尚未完成")
	ttl := fs.Duration("ttl", 15*time.Minute, "診斷頁存活時間，時間到自動關閉")
	token := fs.String("token", "", "頁面存取 token；未提供時隨機產生 16 bytes hex")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := validateLoopbackAddr(*addr); err != nil {
		return err
	}
	effectiveToken := *token
	if effectiveToken == "" {
		generated, err := newToken()
		if err != nil {
			return fmt.Errorf("產生 token: %w", err)
		}
		effectiveToken = generated
		fmt.Fprintf(stdout, "diag: token=%s\n", effectiveToken)
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", *addr, err)
	}
	fmt.Fprintf(stdout, "diag: listening on %s\n", ln.Addr())
	fmt.Fprintf(stdout, "diag: url=http://%s/?k=%s\n", ln.Addr(), effectiveToken)
	d := newDiag(*turnPath, *runID, effectiveToken, stdout)
	srv := &http.Server{Handler: d.handler()}
	return serve(srv, ln, *ttl)
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "diag: %v\n", err)
		os.Exit(1)
	}
}
