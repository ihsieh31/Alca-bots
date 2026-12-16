//go:build darwin

package host

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// PeerIdentity 以 LOCAL_PEERCRED 取得 Unix socket 對端的 uid、gid 與群組。
func PeerIdentity(conn *net.UnixConn) (Peer, error) {
	if conn == nil {
		return Peer{}, fmt.Errorf("host: PeerIdentity 需要 Unix socket 連線")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return Peer{}, fmt.Errorf("host: 取得 socket 控制介面: %w", err)
	}

	var cred *unix.Xucred
	var getErr error
	if err := raw.Control(func(fd uintptr) {
		cred, getErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return Peer{}, fmt.Errorf("host: 讀取對端身分: %w", err)
	}
	if getErr != nil {
		return Peer{}, fmt.Errorf("host: 讀取對端身分: %w", getErr)
	}
	if cred == nil {
		return Peer{}, fmt.Errorf("host: 讀取對端身分: 沒有憑證")
	}

	peer := Peer{UID: cred.Uid}
	if cred.Ngroups > 0 {
		count := int(cred.Ngroups)
		if count > len(cred.Groups) {
			count = len(cred.Groups)
		}
		peer.Groups = append([]uint32(nil), cred.Groups[:count]...)
		peer.GID = cred.Groups[0]
	}
	return peer, nil
}

// cloneFile 嘗試以 APFS clonefile 建立複本；目標必須不存在。
func cloneFile(src, dst string) error {
	return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
}

func isCloneNotSupported(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP)
}
