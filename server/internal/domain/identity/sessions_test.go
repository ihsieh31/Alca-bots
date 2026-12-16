package identity_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type sessionsHarness struct {
	db       *store.DB
	path     string
	dir      *identity.Directory
	sessions *identity.Sessions
	events   *subscriber
	accounts *fakeAccounts
}

func newSessionsHarness(t *testing.T) *sessionsHarness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sessions.db")
	db, err := store.Open(path, store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, []store.MigrationSet{identity.Migrations(), identity.MigrationsSessions()}); err != nil {
		t.Fatalf("執行 migration: %v", err)
	}
	busObj := bus.New()
	observed := &subscriber{}
	if _, err := busObj.For("gateway").Subscribe(
		[]bus.EventType{bus.DevicePaired, bus.DeviceRevoked},
		observed.collect,
		bus.SubOptions{Capacity: 32},
	); err != nil {
		t.Fatalf("訂閱裝置事件: %v", err)
	}
	accounts := newFakeAccounts()
	directory := identity.NewDirectory(db, accounts, busObj.For("identity"), nil)
	sessions := identity.NewSessions(db, directory, busObj.For("identity"))
	return &sessionsHarness{
		db:       db,
		path:     path,
		dir:      directory,
		sessions: sessions,
		events:   observed,
		accounts: accounts,
	}
}

func (h *sessionsHarness) issue(t *testing.T, by protocol.Principal, userID, purpose string) protocol.Invite {
	t.Helper()
	invite, err := h.sessions.IssuePairCode(context.Background(), by, userID, purpose)
	if err != nil {
		t.Fatalf("產生配對碼(%s): %v", purpose, err)
	}
	return invite
}

func (h *sessionsHarness) pair(t *testing.T, code, name, kind, attemptKey string) protocol.PairResult {
	t.Helper()
	result, err := h.sessions.Pair(context.Background(), code, protocol.DeviceInfo{Name: name, Kind: kind}, attemptKey)
	if err != nil {
		t.Fatalf("配對 %s: %v", name, err)
	}
	return result
}

func (h *sessionsHarness) createMember(t *testing.T, owner protocol.User, clientID, name, role string) protocol.User {
	t.Helper()
	ctx := context.Background()
	user, err := h.dir.CreateUser(ctx, principal(owner), protocol.UserSpec{
		ClientID: clientID, Name: name, DisplayName: name, Role: "member",
	})
	if err != nil {
		t.Fatalf("建立成員 %s: %v", name, err)
	}
	if role == "admin" {
		if err := h.dir.SetRole(ctx, principal(owner), user.ID, "admin"); err != nil {
			t.Fatalf("任命管理員 %s: %v", name, err)
		}
		updated, err := h.dir.GetUser(ctx, user.ID)
		if err != nil {
			t.Fatalf("查詢管理員 %s: %v", name, err)
		}
		user = updated
	}
	return user
}

func (h *sessionsHarness) pairForUser(t *testing.T, owner protocol.User, user protocol.User, name string) (protocol.PairResult, protocol.Principal) {
	t.Helper()
	invite := h.issue(t, principal(owner), user.ID, "invite")
	result := h.pair(t, invite.Code, name, "pwa", "pair-"+user.ID+"-"+name)
	who, err := h.sessions.AuthenticateDevice(context.Background(), result.Session)
	if err != nil {
		t.Fatalf("驗證 %s 的裝置: %v", name, err)
	}
	return result, who
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func TestPairSingleUseAtomic(t *testing.T) {
	h := newSessionsHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, h.dir)
	ownerP := principal(owner)
	invite := h.issue(t, ownerP, owner.ID, "invite")

	if len(invite.Code) != 6 || strings.Trim(invite.Code, "0123456789") != "" {
		t.Fatalf("配對碼必須是 6 位數字: %q", invite.Code)
	}
	remaining := time.Until(invite.ExpiresAt)
	if remaining <= 0 || remaining > 11*time.Minute {
		t.Fatalf("配對碼有效期應約 10 分鐘: %v", remaining)
	}

	type pairOutcome struct {
		result protocol.PairResult
		err    error
	}
	outcomes := make(chan pairOutcome, 4)
	var start sync.WaitGroup
	start.Add(1)
	for i := 0; i < 4; i++ {
		i := i
		go func() {
			start.Wait()
			res, err := h.sessions.Pair(ctx, invite.Code, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, fmt.Sprintf("peer-%d", i))
			outcomes <- pairOutcome{result: res, err: err}
		}()
	}
	start.Done()

	var successes []protocol.PairResult
	invalid := 0
	for i := 0; i < 4; i++ {
		out := <-outcomes
		switch {
		case out.err == nil:
			successes = append(successes, out.result)
		case errors.Is(out.err, identity.ErrInvalidPairCode):
			invalid++
		default:
			t.Fatalf("配對出現非預期錯誤: %v", out.err)
		}
	}
	if len(successes) != 1 || invalid != 3 {
		t.Fatalf("同一配對碼只能成功一次: successes=%d invalid=%d", len(successes), invalid)
	}
	winner := successes[0]
	if winner.Session == "" || len(winner.Device.ID) == 0 || winner.Device.UserID != owner.ID {
		t.Fatalf("配對結果不完整: %+v", winner)
	}

	if _, err := h.sessions.Pair(ctx, invite.Code, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-after"); !errors.Is(err, identity.ErrInvalidPairCode) {
		t.Fatalf("已使用的配對碼不得再配對: err=%v", err)
	}

	devices, err := h.sessions.ListDevices(ctx, protocol.Principal{UserID: owner.ID, DeviceID: winner.Device.ID})
	if err != nil {
		t.Fatalf("列出裝置: %v", err)
	}
	if len(devices) != 1 || devices[0].ID != winner.Device.ID || !devices[0].Current {
		t.Fatalf("應只有一個目前裝置: %+v", devices)
	}

	waitForEvents(t, h.events, 1)
	if got := h.events.types(); len(got) != 1 || got[0] != bus.DevicePaired {
		t.Fatalf("應只發一次 device.paired: %v", got)
	}

	receipts, err := h.dir.Receipts(ctx, "", 20)
	if err != nil {
		t.Fatalf("查詢收據: %v", err)
	}
	pairedReceipts := 0
	for _, receipt := range receipts {
		if receipt.Action == "device_paired" && receipt.TargetRef == winner.Device.ID {
			pairedReceipts++
		}
	}
	if pairedReceipts != 1 {
		t.Fatalf("應有一筆 device_paired 收據: %d", pairedReceipts)
	}
}

func TestPairExpiresAndLocksAfterFive(t *testing.T) {
	h := newSessionsHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, h.dir)
	ownerP := principal(owner)

	expired := h.issue(t, ownerP, owner.ID, "invite")
	if err := h.db.Write(ctx, func(tx *sql.Tx) error {
		past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		_, err := tx.ExecContext(ctx, `UPDATE identity_pair_codes SET expires_at = ? WHERE code_hash = ?`, past, sha256Hex(expired.Code))
		return err
	}); err != nil {
		t.Fatalf("設定配對碼過期: %v", err)
	}
	if _, err := h.sessions.Pair(ctx, expired.Code, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-expired"); !errors.Is(err, identity.ErrInvalidPairCode) {
		t.Fatalf("過期配對碼應失敗: err=%v", err)
	}
	var attempts int
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT attempts FROM identity_pair_codes WHERE code_hash = ?`, sha256Hex(expired.Code),
	).Scan(&attempts); err != nil {
		t.Fatalf("查詢命中碼嘗試次數: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("命中過期碼也應累計 attempts: %d", attempts)
	}

	valid := h.issue(t, ownerP, owner.ID, "invite")
	wrong := "000000"
	if wrong == valid.Code {
		wrong = "000001"
	}
	for i := 0; i < 5; i++ {
		if _, err := h.sessions.Pair(ctx, wrong, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-locked"); !errors.Is(err, identity.ErrInvalidPairCode) {
			t.Fatalf("第 %d 次錯誤配對應為 invalid: err=%v", i+1, err)
		}
	}
	if _, err := h.sessions.Pair(ctx, valid.Code, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-locked"); !errors.Is(err, identity.ErrPairLocked) {
		t.Fatalf("五次失敗後應鎖定同一 attemptKey: err=%v", err)
	}
	first := h.pair(t, valid.Code, "iPhone", "pwa", "peer-other")
	if first.Session == "" {
		t.Fatal("不同 attemptKey 應可成功配對")
	}
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT attempts FROM identity_pair_codes WHERE code_hash = ?`, sha256Hex(valid.Code),
	).Scan(&attempts); err != nil {
		t.Fatalf("查詢成功碼嘗試次數: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("成功消耗應記 attempts=1: %d", attempts)
	}
	if _, err := h.sessions.Pair(ctx, valid.Code, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-other"); !errors.Is(err, identity.ErrInvalidPairCode) {
		t.Fatalf("已使用配對碼應失敗: err=%v", err)
	}
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT attempts FROM identity_pair_codes WHERE code_hash = ?`, sha256Hex(valid.Code),
	).Scan(&attempts); err != nil {
		t.Fatalf("查詢已使用碼嘗試次數: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("再次命中已使用碼也應累計 attempts: %d", attempts)
	}

	window := h.issue(t, ownerP, owner.ID, "invite")
	wrongWindow := "000000"
	if wrongWindow == window.Code {
		wrongWindow = "000001"
	}
	for i := 0; i < 5; i++ {
		if _, err := h.sessions.Pair(ctx, wrongWindow, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-window"); !errors.Is(err, identity.ErrInvalidPairCode) {
			t.Fatalf("時間窗第 %d 次錯誤應為 invalid: err=%v", i+1, err)
		}
	}
	if _, err := h.sessions.Pair(ctx, window.Code, protocol.DeviceInfo{Name: "iPhone", Kind: "pwa"}, "peer-window"); !errors.Is(err, identity.ErrPairLocked) {
		t.Fatalf("時間窗內第五次失敗後應鎖定: err=%v", err)
	}
	if err := h.db.Write(ctx, func(tx *sql.Tx) error {
		past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		_, err := tx.ExecContext(ctx, `UPDATE identity_pair_attempts SET locked_until = ?, expires_at = ?`, past, past)
		return err
	}); err != nil {
		t.Fatalf("設定嘗試窗過期: %v", err)
	}
	if result := h.pair(t, window.Code, "iPhone", "pwa", "peer-window"); result.Session == "" {
		t.Fatal("時間窗到期後應可再次配對")
	}
}

func TestRevokedAndDisabledSessionUnauthorized(t *testing.T) {
	h := newSessionsHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, h.dir)
	ownerP := principal(owner)
	member := h.createMember(t, owner, "member-client", "member", "member")
	admin := h.createMember(t, owner, "admin-client", "admin", "admin")
	memberP := protocol.Principal{UserID: member.ID, Role: "member"}
	adminP := protocol.Principal{UserID: admin.ID, Role: "admin"}

	device, who := h.pairForUser(t, owner, member, "member-phone")
	if who.UserID != member.ID || who.DeviceID != device.Device.ID || who.Role != "member" {
		t.Fatalf("裝置 principal 不正確: %+v", who)
	}
	devices, err := h.sessions.ListDevices(ctx, who)
	if err != nil || len(devices) != 1 || !devices[0].Current {
		t.Fatalf("應標出目前裝置: devices=%+v err=%v", devices, err)
	}
	otherView, err := h.sessions.ListDevices(ctx, protocol.Principal{UserID: member.ID, DeviceID: "dev_other"})
	if err != nil || len(otherView) != 1 || otherView[0].Current {
		t.Fatalf("其他裝置不應標成目前: devices=%+v err=%v", otherView, err)
	}

	if err := h.sessions.RevokeDevice(ctx, who, device.Device.ID); err != nil {
		t.Fatalf("撤銷自己的裝置: %v", err)
	}
	if _, err := h.sessions.AuthenticateDevice(ctx, device.Session); !errors.Is(err, identity.ErrUnauthorized) {
		t.Fatalf("撤銷後 token 應失效: err=%v", err)
	}
	if err := h.sessions.RevokeDevice(ctx, who, device.Device.ID); err != nil {
		t.Fatalf("重複撤銷應冪等: %v", err)
	}
	waitForEvents(t, h.events, 2)
	if got := h.events.types(); countEvent(got, bus.DeviceRevoked) != 1 {
		t.Fatalf("重複撤銷不應重發事件: %v", got)
	}

	addCode := h.issue(t, memberP, member.ID, "add_device")
	second := h.pair(t, addCode.Code, "member-tablet", "pwa", "peer-add-device")
	if _, err := h.sessions.AuthenticateDevice(ctx, second.Session); err != nil {
		t.Fatalf("add_device 配對應可用: %v", err)
	}

	if err := h.sessions.RevokeDevice(ctx, adminP, second.Device.ID); err != nil {
		t.Fatalf("admin 應能撤銷 member 裝置: %v", err)
	}
	if _, err := h.sessions.AuthenticateDevice(ctx, second.Session); !errors.Is(err, identity.ErrUnauthorized) {
		t.Fatalf("admin 撤銷後 member token 應失效: err=%v", err)
	}

	adminDevice, _ := h.pairForUser(t, owner, admin, "admin-phone")
	if err := h.sessions.RevokeDevice(ctx, memberP, adminDevice.Device.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("member 不得撤銷 admin 裝置且應回 not_found: err=%v", err)
	}
	if _, err := h.sessions.AuthenticateDevice(ctx, adminDevice.Session); err != nil {
		t.Fatalf("未授權的撤銷不應生效: %v", err)
	}

	ownerDevice, _ := h.pairForUser(t, owner, owner, "owner-phone")
	if err := h.sessions.RevokeDevice(ctx, adminP, ownerDevice.Device.ID); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("admin 不得撤銷 owner 裝置: err=%v", err)
	}
	if _, err := h.sessions.AuthenticateDevice(ctx, ownerDevice.Session); err != nil {
		t.Fatalf("owner 裝置仍應有效: %v", err)
	}

	third := h.issue(t, ownerP, member.ID, "invite")
	thirdDevice := h.pair(t, third.Code, "member-laptop", "pwa", "peer-third")
	if err := h.dir.DisableUser(ctx, ownerP, member.ID); err != nil {
		t.Fatalf("停用成員: %v", err)
	}
	if _, err := h.sessions.AuthenticateDevice(ctx, thirdDevice.Session); !errors.Is(err, identity.ErrUnauthorized) {
		t.Fatalf("停用後 session 應立即失效: err=%v", err)
	}
	var revokedAt sql.NullString
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT revoked_at FROM identity_devices WHERE id = ?`, thirdDevice.Device.ID,
	).Scan(&revokedAt); err != nil {
		t.Fatalf("查詢補寫撤銷列: %v", err)
	}
	if !revokedAt.Valid {
		t.Fatal("停用後應補寫裝置撤銷列")
	}
	receipts, err := h.dir.Receipts(ctx, "", 50)
	if err != nil {
		t.Fatalf("查詢收據: %v", err)
	}
	foundBackfill := false
	for _, receipt := range receipts {
		if receipt.Action == "device_revoked" && receipt.TargetRef == thirdDevice.Device.ID {
			foundBackfill = true
		}
	}
	if !foundBackfill {
		t.Fatal("停用後補寫撤銷列應同時寫收據")
	}
	if _, err := h.sessions.IssuePairCode(ctx, ownerP, member.ID, "invite"); !errors.Is(err, identity.ErrConflict) {
		t.Fatalf("不得對停用使用者發配對碼: err=%v", err)
	}
}

func TestM1CapabilityMatrix(t *testing.T) {
	h := newSessionsHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, h.dir)
	member := h.createMember(t, owner, "matrix-member", "member", "member")
	admin := h.createMember(t, owner, "matrix-admin", "admin", "admin")

	common := []string{
		"room.read", "room.post", "bot.manage", "task.delegate", "team.ask",
		"files.request", "approval.decide", "grant.decide", "visibility.set",
		"credential.manage", "sandbox.use", "browser.use",
	}
	cases := []struct {
		name string
		user protocol.User
		want []string
	}{
		{name: "owner", user: owner, want: append(append([]string{}, common...), "admin.read", "admin.manage", "admin.roles")},
		{name: "admin", user: admin, want: append(append([]string{}, common...), "admin.read", "admin.manage")},
		{name: "member", user: member, want: append([]string{}, common...)},
	}
	for _, tc := range cases {
		_, who := h.pairForUser(t, owner, tc.user, tc.name+"-device")
		if who.Role != tc.user.Role {
			t.Fatalf("%s 角色不正確: %q", tc.name, who.Role)
		}
		assertCapabilitySet(t, tc.name, who, tc.want)
	}

	_, memberWho := h.pairForUser(t, owner, member, "matrix-member-2")
	if memberWho.Can("admin.manage") || memberWho.Can("admin.read") || memberWho.Can("admin.roles") {
		t.Fatalf("member 不應有管理能力: %v", memberWho.Capabilities)
	}
	if memberWho.Can("guest.answer") {
		t.Fatalf("使用者 principal 不應有 guest.answer: %v", memberWho.Capabilities)
	}

	memberP := protocol.Principal{UserID: member.ID, Role: "member"}
	if _, err := h.sessions.IssuePairCode(ctx, memberP, owner.ID, "invite"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("member 不得發邀請碼: err=%v", err)
	}
	if _, err := h.sessions.IssuePairCode(ctx, memberP, owner.ID, "add_device"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("member 不得替他人發新增裝置碼: err=%v", err)
	}
	adminP := protocol.Principal{UserID: admin.ID, Role: "admin"}
	if _, err := h.sessions.IssuePairCode(ctx, adminP, member.ID, "invite"); err != nil {
		t.Fatalf("admin 應可發邀請碼: %v", err)
	}
	if _, err := h.sessions.IssuePairCode(ctx, protocol.Principal{UserID: owner.ID, Role: "owner"}, owner.ID, "bad-purpose"); !isInvalidRequest(err) {
		t.Fatalf("未知用途應為 invalid_request: err=%v", err)
	}
}

func TestTokenAndCodeNotPersisted(t *testing.T) {
	h := newSessionsHarness(t)
	ctx := context.Background()
	owner := bootstrap(t, h.dir)
	invite := h.issue(t, principal(owner), owner.ID, "invite")
	const attemptKey = "peer-secret-attempt"
	result := h.pair(t, invite.Code, "iPhone", "pwa", attemptKey)

	if len(result.Session) != 64 {
		t.Fatalf("裝置 token 應為 256-bit(64 hex): len=%d", len(result.Session))
	}
	if _, err := hex.DecodeString(result.Session); err != nil {
		t.Fatalf("裝置 token 應為十六進位: %v", err)
	}

	var tokenHash, codeHash, storedAttempt string
	var attempts int
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT token_hash FROM identity_devices WHERE id = ?`, result.Device.ID,
	).Scan(&tokenHash); err != nil {
		t.Fatalf("查詢 token_hash: %v", err)
	}
	if tokenHash == result.Session || tokenHash != sha256Hex(result.Session) {
		t.Fatalf("token 只能存 SHA-256 雜湊: %q", tokenHash)
	}
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT code_hash, attempts FROM identity_pair_codes WHERE code_hash = ?`, sha256Hex(invite.Code),
	).Scan(&codeHash, &attempts); err != nil {
		t.Fatalf("查詢 code_hash: %v", err)
	}
	if codeHash == invite.Code || attempts != 1 {
		t.Fatalf("配對碼只能存雜湊並記消耗次數: hash=%q attempts=%d", codeHash, attempts)
	}
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT attempt_key FROM identity_pair_attempts LIMIT 1`,
	).Scan(&storedAttempt); err != nil {
		t.Fatalf("查詢 attempt_key: %v", err)
	}
	if storedAttempt == attemptKey || storedAttempt != sha256Hex(attemptKey) {
		t.Fatalf("attempt_key 只能存雜湊: %q", storedAttempt)
	}

	rows, err := h.db.Read(ctx).QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatalf("列出資料表: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("讀取資料表名稱: %v", err)
		}
		if !strings.HasPrefix(name, "sqlite_") && !strings.HasPrefix(name, "store_") {
			tables = append(tables, name)
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("關閉資料表查詢: %v", err)
	}
	for _, table := range tables {
		tableRows, err := h.db.Read(ctx).QueryContext(ctx, `SELECT * FROM `+table)
		if err != nil {
			t.Fatalf("讀取 %s: %v", table, err)
		}
		columns, err := tableRows.Columns()
		if err != nil {
			tableRows.Close()
			t.Fatalf("讀取 %s 欄位: %v", table, err)
		}
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		for tableRows.Next() {
			if err := tableRows.Scan(pointers...); err != nil {
				tableRows.Close()
				t.Fatalf("讀取 %s 資料: %v", table, err)
			}
			for i, value := range values {
				var text string
				switch typed := value.(type) {
				case string:
					text = typed
				case []byte:
					text = string(typed)
				default:
					continue
				}
				if strings.Contains(text, result.Session) {
					t.Fatalf("%s.%s 不得包含明文 token", table, columns[i])
				}
				if strings.Contains(text, invite.Code) {
					t.Fatalf("%s.%s 不得包含明文配對碼", table, columns[i])
				}
				if strings.Contains(text, attemptKey) {
					t.Fatalf("%s.%s 不得包含明文 attemptKey", table, columns[i])
				}
			}
		}
		if err := tableRows.Err(); err != nil {
			tableRows.Close()
			t.Fatalf("讀取 %s: %v", table, err)
		}
		tableRows.Close()
	}

	if err := h.db.Close(); err != nil {
		t.Fatalf("關閉資料庫: %v", err)
	}
	for _, path := range []string{h.path, h.path + "-wal"} {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("讀取資料庫檔案 %s: %v", path, err)
		}
		if strings.Contains(string(raw), result.Session) {
			t.Fatalf("%s 不得包含明文 token", path)
		}
	}
}

func assertCapabilitySet(t *testing.T, name string, p protocol.Principal, want []string) {
	t.Helper()
	got := append([]string{}, p.Capabilities...)
	sort.Strings(got)
	sortedWant := append([]string{}, want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Fatalf("%s 能力不符:\n got=%v\nwant=%v", name, got, sortedWant)
	}
	for i := 1; i < len(got); i++ {
		if got[i] == got[i-1] {
			t.Fatalf("%s 能力重複: %v", name, got)
		}
	}
	for _, cap := range sortedWant {
		if !p.Can(cap) {
			t.Fatalf("%s 應有 %s", name, cap)
		}
	}
}

func countEvent(types []bus.EventType, want bus.EventType) int {
	count := 0
	for _, eventType := range types {
		if eventType == want {
			count++
		}
	}
	return count
}

func isInvalidRequest(err error) bool {
	var protocolErr *protocol.Error
	return errors.As(err, &protocolErr) && protocolErr.Code == "invalid_request"
}
