//go:build darwin

package host

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	alcaRootDir       = "/Library/Application Support/Alca"
	alcaLaunchDaemons = "/Library/LaunchDaemons"
	alcaMemberGroup   = "alca-users"
	alcaServiceGroup  = "_alca"
	alcaHomeACL       = "user:_alca allow read,write,execute,delete,append,readattr,writeattr,readextattr,writeextattr,list,search,add_file,add_subdirectory,delete_child,file_inherit,directory_inherit"

	workerPlistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>dev.alca.worker.{{NAME}}</string>
	<key>UserName</key>
	<string>{{UNIX_NAME}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>{{ALCA_ROOT}}/bin/alcad</string>
		<string>worker</string>
		<string>-member</string>
		<string>{{NAME}}</string>
		<string>-config</string>
		<string>{{ALCA_ROOT}}/alca.toml</string>
	</array>
	<key>RunAtLoad</key>
	<false/>
	<key>KeepAlive</key>
	<false/>
	<key>ProcessType</key>
	<string>Background</string>
</dict>
</plist>
`
)

type darwinHelperOps struct {
	root       string
	serviceUID uint32
}

var _ HelperOps = (*darwinHelperOps)(nil)

func newHelperOps(root string, serviceUID uint32) HelperOps {
	return &darwinHelperOps{root: filepath.Clean(root), serviceUID: serviceUID}
}

func (o *darwinHelperOps) homePath(name string) string {
	return filepath.Join(o.root, "homes", name)
}

func (o *darwinHelperOps) socketDirPath(name string) string {
	return filepath.Join(o.root, "run", "workers", name)
}

func (o *darwinHelperOps) workerLabel(name string) string {
	return "dev.alca.worker." + name
}

func (o *darwinHelperOps) workerPlistPath(name string) string {
	return filepath.Join(alcaLaunchDaemons, o.workerLabel(name)+".plist")
}

func (o *darwinHelperOps) CreateUser(ctx context.Context, name string) (UnixUser, error) {
	if err := validateMemberName(name); err != nil {
		return UnixUser{}, err
	}
	if err := requireRoot(); err != nil {
		return UnixUser{}, err
	}
	unixName := unixUserName(name)
	home := o.homePath(name)

	memberGID, err := lookupGroupGID(ctx, alcaMemberGroup)
	if err != nil {
		return UnixUser{}, fmt.Errorf("查詢群組 %s: %w", alcaMemberGroup, err)
	}
	serviceGID, err := lookupGroupGID(ctx, alcaServiceGroup)
	if err != nil {
		return UnixUser{}, fmt.Errorf("查詢群組 %s: %w", alcaServiceGroup, err)
	}

	user, exists, err := lookupDarwinUser(ctx, unixName)
	if err != nil {
		return UnixUser{}, err
	}
	if !exists {
		// 帳號以 /usr/bin/false 為 shell 且不供人登入；建立時給隨機且不保存的密碼，
		// 避免固定字串成為可用密碼，也避免在命令列留下已知密碼。
		password, err := randomAccountPassword()
		if err != nil {
			return UnixUser{}, err
		}
		if _, err := runCommand(ctx, "/usr/sbin/sysadminctl",
			"-addUser", unixName,
			"-fullName", "Alca "+name,
			"-shell", "/usr/bin/false",
			"-home", home,
			"-GID", strconv.FormatUint(uint64(memberGID), 10),
			"-password", password,
		); err != nil {
			return UnixUser{}, fmt.Errorf("建立帳號 %s: %w", unixName, err)
		}
		if _, err := runCommand(ctx, "/usr/bin/dscl", ".", "-create", "/Users/"+unixName, "IsHidden", "1"); err != nil {
			return UnixUser{}, fmt.Errorf("設定隱藏帳號 %s: %w", unixName, err)
		}
		user, exists, err = lookupDarwinUser(ctx, unixName)
		if err != nil {
			return UnixUser{}, err
		}
		if !exists {
			return UnixUser{}, fmt.Errorf("建立帳號 %s 後查不到記錄", unixName)
		}
	}
	if filepath.Clean(user.Home) != filepath.Clean(home) {
		return UnixUser{}, &protocol.Error{
			Code:       "conflict",
			MessageKey: "errors.conflict",
			Detail:     map[string]string{"field": "home"},
		}
	}

	if err := ensureDirectory(home, 0o700, int(user.UID), int(memberGID)); err != nil {
		return UnixUser{}, fmt.Errorf("設定家目錄 %s: %w", home, err)
	}
	if err := ensureDarwinACL(ctx, home, alcaHomeACL); err != nil {
		return UnixUser{}, err
	}
	if err := ensureDirectory(o.socketDirPath(name), 0o750, int(user.UID), int(serviceGID)); err != nil {
		return UnixUser{}, fmt.Errorf("設定 worker socket 目錄: %w", err)
	}
	if err := o.writeWorkerPlist(name, unixName); err != nil {
		return UnixUser{}, err
	}
	if err := o.loadWorkerService(ctx, name); err != nil {
		return UnixUser{}, err
	}
	return UnixUser{Name: unixName, Home: home, UID: user.UID}, nil
}

func (o *darwinHelperOps) DisableUser(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	if err := requireRoot(); err != nil {
		return err
	}
	unixName := unixUserName(name)
	_, exists, err := lookupDarwinUser(ctx, unixName)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if _, err := runCommand(ctx, "/usr/sbin/sysadminctl", "-disableUser", unixName); err != nil {
		// 重送 user.disable 時帳號可能已停用；確認 AuthenticationAuthority 已標記後視為成功。
		if !darwinUserDisabled(ctx, unixName) {
			return fmt.Errorf("停用帳號 %s: %w", unixName, err)
		}
	}
	label := o.workerLabel(name)
	if _, err := runCommand(ctx, "/bin/launchctl", "print", "system/"+label); err == nil {
		if _, err := runCommand(ctx, "/bin/launchctl", "bootout", "system/"+label); err != nil {
			return fmt.Errorf("卸載 worker 服務 %s: %w", label, err)
		}
	}
	if err := os.Remove(o.workerPlistPath(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("移除 worker 服務設定: %w", err)
	}
	return nil
}

func (o *darwinHelperOps) EnsureWorker(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	if err := requireRoot(); err != nil {
		return err
	}
	label := o.workerLabel(name)
	plistPath := o.workerPlistPath(name)
	info, err := os.Lstat(plistPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
		}
		return fmt.Errorf("檢查 worker 服務設定: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return invalidFieldError("name")
	}
	if _, err := runCommand(ctx, "/bin/launchctl", "print", "system/"+label); err != nil {
		if _, err := runCommand(ctx, "/bin/launchctl", "bootstrap", "system", plistPath); err != nil {
			return fmt.Errorf("載入 worker 服務 %s: %w", label, err)
		}
	}
	if _, err := runCommand(ctx, "/bin/launchctl", "kickstart", "system/"+label); err != nil {
		return fmt.Errorf("啟動 worker 服務 %s: %w", label, err)
	}
	return nil
}

func (o *darwinHelperOps) StopWorker(ctx context.Context, name string) error {
	if err := validateMemberName(name); err != nil {
		return err
	}
	if err := requireRoot(); err != nil {
		return err
	}
	label := o.workerLabel(name)
	if _, err := runCommand(ctx, "/bin/launchctl", "print", "system/"+label); err != nil {
		return nil
	}
	if _, err := runCommand(ctx, "/bin/launchctl", "bootout", "system/"+label); err != nil {
		return fmt.Errorf("停止 worker 服務 %s: %w", label, err)
	}
	return nil
}

// SetACL 只接受 ALCA_DATA 下的既有路徑，拒絕 symlink 與逃逸；entries 為 macOS
// chmod +a 的 ACE 字串（例如 "user:alca-b allow read"），以先移除同項再加入的方式冪等套用。
func (o *darwinHelperOps) SetACL(ctx context.Context, path string, acl ACL) error {
	safePath, err := o.resolveDataPath(path)
	if err != nil {
		return err
	}
	if err := validateACLEntries(acl.Entries); err != nil {
		return err
	}
	if err := requireRoot(); err != nil {
		return err
	}
	for _, entry := range acl.Entries {
		if err := applyDarwinACE(ctx, safePath, entry); err != nil {
			return err
		}
	}
	return nil
}

func (o *darwinHelperOps) resolveDataPath(path string) (string, error) {
	if err := validateACLPathSyntax(path); err != nil {
		return "", err
	}
	if o.root == "" {
		return "", invalidFieldError("path")
	}
	cleanRoot := filepath.Clean(o.root)
	cleanPath := filepath.Clean(path)
	rootInfo, err := os.Lstat(cleanRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
		}
		return "", fmt.Errorf("檢查資料根目錄: %w", err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return "", invalidFieldError("path")
	}
	rel, err := filepath.Rel(cleanRoot, cleanPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", forbiddenError()
	}
	cur := cleanRoot
	if rel != "." {
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if part == "" || part == "." {
				continue
			}
			cur = filepath.Join(cur, part)
			info, err := os.Lstat(cur)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return "", &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
				}
				return "", fmt.Errorf("檢查資料路徑: %w", err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", invalidFieldError("path")
			}
		}
	}
	return cleanPath, nil
}

func (o *darwinHelperOps) writeWorkerPlist(name, unixName string) error {
	content := strings.NewReplacer(
		"{{NAME}}", name,
		"{{UNIX_NAME}}", unixName,
		"{{ALCA_ROOT}}", alcaRootDir,
	).Replace(workerPlistTemplate)
	path := o.workerPlistPath(name)
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("清除暫存 worker 服務設定: %w", err)
	}
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("寫入 worker 服務設定: %w", err)
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(tmp)
	}
	if _, err := file.WriteString(content); err != nil {
		cleanup()
		return fmt.Errorf("寫入 worker 服務設定: %w", err)
	}
	if err := file.Chmod(0o644); err != nil {
		cleanup()
		return fmt.Errorf("設定 worker 服務設定權限: %w", err)
	}
	if err := file.Chown(0, 0); err != nil {
		cleanup()
		return fmt.Errorf("設定 worker 服務設定擁有者: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("關閉 worker 服務設定: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("安裝 worker 服務設定: %w", err)
	}
	return nil
}

func (o *darwinHelperOps) loadWorkerService(ctx context.Context, name string) error {
	label := o.workerLabel(name)
	if _, err := runCommand(ctx, "/bin/launchctl", "print", "system/"+label); err == nil {
		return nil
	}
	if _, err := runCommand(ctx, "/bin/launchctl", "bootstrap", "system", o.workerPlistPath(name)); err != nil {
		return fmt.Errorf("載入 worker 服務 %s: %w", label, err)
	}
	return nil
}

func ensureDirectory(path string, perm os.FileMode, uid, gid int) error {
	if err := os.MkdirAll(path, perm); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("路徑不是一般目錄")
	}
	if err := os.Chown(path, uid, gid); err != nil {
		return err
	}
	return os.Chmod(path, perm)
}

func ensureDarwinACL(ctx context.Context, path, entry string) error {
	if err := applyDarwinACE(ctx, path, entry); err != nil {
		return err
	}
	return nil
}

func applyDarwinACE(ctx context.Context, path, entry string) error {
	_, _ = runCommand(ctx, "/bin/chmod", "-a", entry, path)
	if _, err := runCommand(ctx, "/bin/chmod", "+a", entry, path); err != nil {
		return fmt.Errorf("設定 ACL %s: %w", path, err)
	}
	return nil
}

func randomAccountPassword() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("產生帳號隨機密碼: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func requireRoot() error {
	if os.Geteuid() != 0 {
		return forbiddenError()
	}
	return nil
}

func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func lookupDarwinUser(ctx context.Context, unixName string) (UnixUser, bool, error) {
	out, err := runCommand(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+unixName, "UniqueID", "NFSHomeDirectory")
	if err != nil {
		if strings.Contains(out, "eDSRecordNotFound") || strings.Contains(out, "Record was not found") {
			return UnixUser{}, false, nil
		}
		return UnixUser{}, false, fmt.Errorf("查詢帳號 %s: %w", unixName, err)
	}
	var uid uint32
	var home string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "UniqueID:"):
			value := strings.TrimSpace(strings.TrimPrefix(line, "UniqueID:"))
			parsed, parseErr := strconv.ParseUint(value, 10, 32)
			if parseErr != nil {
				return UnixUser{}, false, fmt.Errorf("解析 UniqueID %q: %w", value, parseErr)
			}
			uid = uint32(parsed)
		case strings.HasPrefix(line, "NFSHomeDirectory:"):
			home = strings.TrimSpace(strings.TrimPrefix(line, "NFSHomeDirectory:"))
		}
	}
	if uid == 0 || home == "" {
		return UnixUser{}, false, nil
	}
	return UnixUser{Name: unixName, Home: home, UID: uid}, true, nil
}

func darwinUserDisabled(ctx context.Context, unixName string) bool {
	out, err := runCommand(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+unixName, "AuthenticationAuthority")
	return err == nil && strings.Contains(out, "DisabledUser")
}

func lookupGroupGID(ctx context.Context, group string) (uint32, error) {
	out, err := runCommand(ctx, "/usr/bin/dscl", ".", "-read", "/Groups/"+group, "PrimaryGroupID")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "PrimaryGroupID:") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "PrimaryGroupID:"))
			parsed, parseErr := strconv.ParseUint(value, 10, 32)
			if parseErr != nil {
				return 0, fmt.Errorf("解析群組 GID %q: %w", value, parseErr)
			}
			return uint32(parsed), nil
		}
	}
	return 0, fmt.Errorf("找不到群組 %s 的 PrimaryGroupID", group)
}
