package host

import (
	"path/filepath"
	"strings"
)

// MemberHome 回傳成員家目錄 ALCA_DATA/homes/<name>。
// member 可為短名稱或 alca-<name>；目錄一律以短名稱組成。
func MemberHome(dataRoot, member string) (string, error) {
	short, err := shortMemberName(member)
	if err != nil {
		return "", err
	}
	root, err := cleanDataRoot(dataRoot)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "homes", short), nil
}

// MemberWorkerSocketDir 回傳成員 worker socket 目錄 ALCA_DATA/run/workers/<name>。
func MemberWorkerSocketDir(dataRoot, member string) (string, error) {
	short, err := shortMemberName(member)
	if err != nil {
		return "", err
	}
	root, err := cleanDataRoot(dataRoot)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "run", "workers", short), nil
}

// MemberWorkerSocket 回傳成員 worker socket ALCA_DATA/run/workers/<name>/worker.sock。
func MemberWorkerSocket(dataRoot, member string) (string, error) {
	dir, err := MemberWorkerSocketDir(dataRoot, member)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "worker.sock"), nil
}

// WorkerIdentityFor 以成員帳號資料與資料根目錄建立 worker 身分。
// 成員家目錄與 worker socket 的路徑規則只由 host 維護，呼叫端不自行拼接。
func WorkerIdentityFor(dataRoot, userID, unixName string, uid uint32) (WorkerIdentity, error) {
	if userID == "" || uid == 0 {
		return WorkerIdentity{}, invalidRequest("errors.invalid_worker_identity")
	}
	home, err := MemberHome(dataRoot, unixName)
	if err != nil {
		return WorkerIdentity{}, invalidRequest("errors.invalid_worker_identity")
	}
	return WorkerIdentity{UserID: userID, Name: unixName, Home: home, UID: uid}, nil
}

// workerSocketPath 由成員身分推導 worker socket；家目錄必須符合 ALCA_DATA/homes/<name>。
func workerSocketPath(identity WorkerIdentity) (string, error) {
	if identity.Home == "" {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	short, err := shortMemberName(identity.Name)
	if err != nil {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	dataRoot, err := memberDataRoot(identity.Home, short)
	if err != nil {
		return "", err
	}
	return MemberWorkerSocket(dataRoot, short)
}

func cleanDataRoot(dataRoot string) (string, error) {
	root := strings.TrimSpace(dataRoot)
	if root == "" || strings.ContainsRune(root, 0) || !filepath.IsAbs(root) {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	root = filepath.Clean(root)
	if root == string(filepath.Separator) {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	return root, nil
}

func memberDataRoot(home, member string) (string, error) {
	clean := filepath.Clean(home)
	if filepath.Base(clean) != member || filepath.Base(filepath.Dir(clean)) != "homes" {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	root := filepath.Dir(filepath.Dir(clean))
	if root == "." || root == string(filepath.Separator) {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	return root, nil
}
