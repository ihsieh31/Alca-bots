//go:build host

// Package hosttests 存放必須在真主机執行的 M1 案例。
// 本套件不依賴內部假程式；缺少真憑證或授權時只回報 INFO 並略過。
package hosttests

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	envControlSocket = "ALCA_HOST_CONTROL"
	envOrigin        = "ALCA_HOST_ORIGIN"
	envSessions      = "ALCA_HOST_SESSIONS_FILE"
	envEvidence      = "ALCA_HOST_EVIDENCE_DIR"
	envTestProvision = "ALCA_HOST_TEST_PROVISION"
	envMismatch      = "ALCA_HOST_MISMATCH_WORKER"
	envHelperSocket  = "ALCA_HOST_HELPER"
	envServiceUID    = "ALCA_HOST_SERVICE_UID"
)

type hostConfig struct {
	ControlSocket string
	HelperSocket  string
	Origin        string
	SessionsFile  string
	EvidenceDir   string
	TestProvision bool
	ServiceUID    uint32
}

type sessionRecord struct {
	Label   string `json:"label"`
	UserID  string `json:"user_id"`
	Token   string `json:"token"`
	User    string `json:"unix_user"`
	Name    string `json:"name"`
	Member  string `json:"member"`
	Home    string `json:"home"`
	UID     uint32 `json:"uid"`
	Enabled bool   `json:"enabled"`
}

type hostState struct {
	cfg      hostConfig
	sessions []sessionRecord
}

func loadHostState(t *testing.T) *hostState {
	t.Helper()
	state := &hostState{cfg: loadHostConfig()}
	missing := state.cfg.missing()
	if len(missing) == 0 {
		sessions, err := readSessions(state.cfg.SessionsFile)
		if err != nil {
			missing = append(missing, "工作階段檔無法讀取（"+err.Error()+"）；用 0600 權限的清單填入至少兩位成員的 token")
		} else {
			state.sessions = sessions
		}
	}
	if len(missing) > 0 {
		for _, item := range missing {
			reportInfo(t, t.Name(), item)
		}
		t.Skip("需要的真主机前置條件不足；詳見 server/hosttests/README.md")
	}
	return state
}

func loadHostConfig() hostConfig {
	serviceUID, _ := strconv.ParseUint(strings.TrimSpace(os.Getenv(envServiceUID)), 10, 32)
	return hostConfig{
		ControlSocket: strings.TrimSpace(os.Getenv(envControlSocket)),
		HelperSocket:  strings.TrimSpace(os.Getenv(envHelperSocket)),
		Origin:        strings.TrimSpace(os.Getenv(envOrigin)),
		SessionsFile:  strings.TrimSpace(os.Getenv(envSessions)),
		EvidenceDir:   strings.TrimSpace(os.Getenv(envEvidence)),
		TestProvision: os.Getenv(envTestProvision) == "1",
		ServiceUID:    uint32(serviceUID),
	}
}

func (cfg hostConfig) missing() []string {
	var missing []string
	if cfg.ControlSocket == "" {
		missing = append(missing, "缺 "+envControlSocket+"；填入已部署 control.sock 的絕對路徑")
	}
	if cfg.HelperSocket == "" {
		missing = append(missing, "缺 "+envHelperSocket+"；填入已部署 alca-helper.sock 的絕對路徑")
	}
	if cfg.ServiceUID == 0 {
		missing = append(missing, "缺 "+envServiceUID+"；填入 _alca 服務帳號的 uid（dscl . -read /Users/_alca UniqueID）")
	}
	if cfg.Origin == "" {
		missing = append(missing, "缺 "+envOrigin+"；填入已部署 gateway 的 https origin")
	}
	if cfg.SessionsFile == "" {
		missing = append(missing, "缺 "+envSessions+"；指向存放兩位本人 session 的私有檔")
	}
	if cfg.EvidenceDir == "" {
		missing = append(missing, "缺 "+envEvidence+"；指向授權的 host evidence bundle 私有目錄")
	}
	return missing
}

func readSessions(path string) ([]sessionRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []sessionRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, err
	}
	if len(records) < 2 {
		return nil, errors.New("至少需要兩位成員的工作階段")
	}
	for index, record := range records {
		if record.Token == "" || (record.UserID == "" && record.Name == "") {
			return nil, fmt.Errorf("第 %d 筆工作階段缺 token 或 member 識別", index+1)
		}
	}
	return records, nil
}

func reportInfo(t *testing.T, id, detail string) {
	t.Helper()
	fmt.Fprintf(os.Stdout, "RESULT\t%s\tINFO\t%s\n", id, strings.ReplaceAll(detail, "\t", " "))
}

func reportResult(t *testing.T, id, status, detail string) {
	t.Helper()
	fmt.Fprintf(os.Stdout, "RESULT\t%s\t%s\t%s\n", id, status, strings.ReplaceAll(detail, "\t", " "))
}

func failCase(t *testing.T, id string, err error) {
	t.Helper()
	reportResult(t, id, "FAIL", err.Error())
	t.Fatal(err)
}

type controlClient struct {
	socket string
}

func newControlClient(socket string) *controlClient {
	return &controlClient{socket: socket}
}

func (client *controlClient) call(ctx context.Context, method string, params any, out any) error {
	requestID, err := protocol.NewID("rpc")
	if err != nil {
		return fmt.Errorf("產生 control 請求 ID: %w", err)
	}
	var rawParams json.RawMessage
	if params != nil {
		rawParams, err = json.Marshal(params)
		if err != nil {
			return fmt.Errorf("序列化 control 參數: %w", err)
		}
	}
	if err := callRPC(ctx, client.socket, rpc.Request{ID: requestID, Method: method, Params: rawParams}, out); err != nil {
		return fmt.Errorf("control %s: %w", method, err)
	}
	return nil
}

func callRPC(ctx context.Context, socket string, req rpc.Request, out any) error {
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("連線 %s: %w", socket, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("設定連線期限: %w", err)
		}
	}
	if err := writeFrame(conn, req); err != nil {
		return err
	}
	var frame rpc.Frame
	if err := readFrame(conn, &frame); err != nil {
		return fmt.Errorf("讀取 RPC frame: %w", err)
	}
	if frame.Response == nil || frame.Response.ID != req.ID {
		return errors.New("RPC 回應 ID 不符")
	}
	if frame.Response.Error != nil {
		return fmt.Errorf("RPC 回應錯誤 %s/%s", frame.Response.Error.Code, frame.Response.Error.MessageKey)
	}
	if out == nil || len(frame.Response.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(frame.Response.Result, out); err != nil {
		return fmt.Errorf("解析 RPC 回應: %w", err)
	}
	return nil
}

func writeFrame(writer io.Writer, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("序列化 frame: %w", err)
	}
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, uint32(len(payload)))
	if _, err := writer.Write(append(header, payload...)); err != nil {
		return fmt.Errorf("寫入 frame: %w", err)
	}
	return nil
}

func readFrame(reader io.Reader, out any) error {
	var header [4]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > 8<<20 {
		return fmt.Errorf("frame 長度不合法: %d", size)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return err
	}
	return json.Unmarshal(payload, out)
}

type apiClient struct {
	baseURL   string
	client    *http.Client
	tokenByID map[string]string
}

func newAPIClient(state *hostState) *apiClient {
	tokens := make(map[string]string, len(state.sessions))
	for _, session := range state.sessions {
		key := session.UserID
		if key == "" {
			key = session.Name
		}
		tokens[key] = session.Token
	}
	return &apiClient{
		baseURL:   strings.TrimRight(state.cfg.Origin, "/"),
		client:    &http.Client{Timeout: 20 * time.Second},
		tokenByID: tokens,
	}
}

func sessionKey(session sessionRecord) string {
	if session.UserID != "" {
		return session.UserID
	}
	return session.Name
}

func (client *apiClient) do(ctx context.Context, session sessionRecord, method, path string, body []byte, out any) (int, error) {
	url := client.baseURL + path
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return 0, fmt.Errorf("建立 %s 請求: %w", path, err)
	}
	req.Header.Set("Cookie", "alca_session="+session.Token)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("呼叫 %s: %w", path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, fmt.Errorf("讀取 %s 回應: %w", path, err)
	}
	if out != nil && resp.StatusCode < http.StatusBadRequest && len(payload) > 0 {
		if err := json.Unmarshal(payload, out); err != nil {
			return resp.StatusCode, fmt.Errorf("解析 %s 回應: %w", path, err)
		}
	}
	return resp.StatusCode, nil
}

func (client *apiClient) get(ctx context.Context, session sessionRecord, path string, out any) (int, error) {
	return client.do(ctx, session, http.MethodGet, path, nil, out)
}

func (client *apiClient) post(ctx context.Context, session sessionRecord, path string, body any, out any) (int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, fmt.Errorf("序列化 %s 請求: %w", path, err)
	}
	return client.do(ctx, session, http.MethodPost, path, payload, out)
}

func requireStatus(status, want int, path string) error {
	if status != want {
		return fmt.Errorf("%s 回 %d，預期 %d", path, status, want)
	}
	return nil
}

func streamLineCount(ctx context.Context, state *hostState, session sessionRecord) (int, error) {
	api := newAPIClient(state)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(state.cfg.Origin, "/")+"/stream", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Cookie", "alca_session="+session.Token)
	req.Header.Set("Accept", "application/x-ndjson")
	resp, err := api.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("/stream 回 %d", resp.StatusCode)
	}
	buf := make([]byte, 4096)
	count := 0
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			count += bytes.Count(buf[:n], []byte{'\n'})
		}
		if errors.Is(readErr, io.EOF) {
			return count, nil
		}
		if readErr != nil {
			return count, readErr
		}
		if count > 0 && len(buf) > 0 {
			return count, nil
		}
	}
}

func evidencePath(state *hostState, name string) string {
	return filepath.Join(state.cfg.EvidenceDir, name)
}

func evidenceFile(state *hostState, name string) error {
	info, err := os.Stat(evidencePath(state, name))
	if err != nil {
		return fmt.Errorf("讀取證據 %s: %w", name, err)
	}
	if info.Size() == 0 {
		return fmt.Errorf("證據 %s 是空檔", name)
	}
	return nil
}

func readVersion(t *testing.T) struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
} {
	t.Helper()
	var document struct {
		ClaudeCode struct {
			Version string `json:"version"`
			SHA256  string `json:"sha256"`
		} `json:"claude_code"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "version.json"))
	if err != nil {
		t.Fatalf("讀取 version.json: %v", err)
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("解析 version.json: %v", err)
	}
	return document.ClaudeCode
}

func checkControlReachable(ctx context.Context, state *hostState) error {
	client := newControlClient(state.cfg.ControlSocket)
	var response struct {
		Version string `json:"version"`
	}
	return client.call(ctx, "ping", nil, &response)
}

func checkProtocolUser(user protocol.User, expected sessionRecord) error {
	if user.State == "" || user.UnixUser == "" {
		return errors.New("protocol.User 缺 state 或 unix_user")
	}
	if expected.User != "" && user.UnixUser != expected.User {
		return fmt.Errorf("使用者 %s 的 unix_user=%s，與憑證 %s 不符", user.ID, user.UnixUser, expected.User)
	}
	if expected.UID != 0 && user.UnixUID != expected.UID {
		return fmt.Errorf("使用者 %s 的 uid=%d，與憑證 %d 不符", user.ID, user.UnixUID, expected.UID)
	}
	return nil
}

func workerIdentity(session sessionRecord) host.WorkerIdentity {
	name := session.User
	if name == "" {
		name = session.Name
	}
	home := session.Home
	if home == "" && name != "" {
		home = filepath.Join("/Users", name)
	}
	return host.WorkerIdentity{UserID: session.UserID, Name: name, Home: home, UID: session.UID}
}

func newRealWorkers(state *hostState) host.Workers {
	workers, _ := host.NewWorkers(host.NewAccounts(state.cfg.HelperSocket), state.cfg.ServiceUID, "m1")
	return workers
}
