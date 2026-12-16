//go:build !darwin

package host

import (
	"errors"
	"net"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// PeerIdentity 在尚未支援的平台上回傳 not_available；Linux 實作留到 M7。
func PeerIdentity(conn *net.UnixConn) (Peer, error) {
	return Peer{}, &protocol.Error{
		Code:       "not_available",
		MessageKey: "errors.not_available",
	}
}

// cloneFile 在非 darwin 平台不支援 clonefile，交由一般複製處理。
func cloneFile(src, dst string) error {
	return errCloneNotSupported
}

func isCloneNotSupported(err error) bool {
	return errors.Is(err, errCloneNotSupported)
}
