package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const accountsCallTimeout = 30 * time.Second

type accountsClient struct {
	socket string
}

var _ Accounts = (*accountsClient)(nil)

// NewAccounts 回傳透過 unix socket 呼叫 alca-helper 的 Accounts 實作。
// 每次呼叫使用一條連線，並驗證回應 ID 與請求一致。
func NewAccounts(socket string) Accounts {
	return &accountsClient{socket: socket}
}

func (c *accountsClient) CreateUser(ctx context.Context, name string) (UnixUser, error) {
	if err := validateMemberName(name); err != nil {
		return UnixUser{}, err
	}
	var result helperCreateUserResult
	if err := c.call(ctx, rpc.MethodUserCreate, helperUserParams{Name: name}, &result); err != nil {
		return UnixUser{}, err
	}
	if result.UID == 0 || result.Home == "" {
		return UnixUser{}, errors.New("host: helper 回傳不完整的帳號資料")
	}
	return UnixUser{Name: unixUserName(name), Home: result.Home, UID: result.UID}, nil
}

func (c *accountsClient) DisableUser(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	return c.call(ctx, rpc.MethodUserDisable, helperUserParams{Name: name}, nil)
}

// DeleteUser 在 M1 未啟用；保留介面給後續階段。
func (c *accountsClient) DeleteUser(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	return notAvailableError()
}

func (c *accountsClient) SetACL(ctx context.Context, path string, acl ACL) error {
	if err := validateACLPathSyntax(path); err != nil {
		return err
	}
	return c.call(ctx, rpc.MethodACLSet, helperACLParams{Path: path, Entries: acl.Entries}, nil)
}

func (c *accountsClient) EnsureWorker(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	return c.call(ctx, rpc.MethodWorkerEnsure, helperUserParams{Name: name}, nil)
}

func (c *accountsClient) StopWorker(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	return c.call(ctx, rpc.MethodWorkerStop, helperUserParams{Name: name}, nil)
}

func (c *accountsClient) call(ctx context.Context, method rpc.Method, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.socket == "" {
		return errors.New("host: helper socket 路徑不可為空")
	}
	reqID, err := protocol.NewID("rpc")
	if err != nil {
		return fmt.Errorf("host: 產生 RPC 請求 ID: %w", err)
	}
	var rawParams json.RawMessage
	if params != nil {
		rawParams, err = json.Marshal(params)
		if err != nil {
			return fmt.Errorf("host: 序列化 RPC 參數: %w", err)
		}
	}
	req := rpc.Request{ID: reqID, Method: string(method), Params: rawParams}

	var dialer net.Dialer
	dialer.Timeout = accountsCallTimeout
	conn, err := dialer.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return fmt.Errorf("host: 連線 helper: %w", err)
	}
	defer conn.Close()

	deadline := time.Now().Add(accountsCallTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Now())
		case <-stop:
		}
	}()

	if err := WriteFrame(conn, req); err != nil {
		return fmt.Errorf("host: 送出 helper 請求: %w", err)
	}
	var resp rpc.Response
	if err := ReadFrame(conn, &resp); err != nil {
		return fmt.Errorf("host: 讀取 helper 回應: %w", err)
	}
	if resp.ID != req.ID {
		return fmt.Errorf("host: helper 回應 ID 不符: %q != %q", resp.ID, req.ID)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("host: 解析 helper 回應: %w", err)
		}
	}
	return nil
}
