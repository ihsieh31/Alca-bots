//go:build !darwin && (!linux || !alca_m7)

package host

import (
	"net"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// PeerIdentity 在尚未支援的平台上回傳 not_available；Linux 須明確啟用 alca_m7。
func PeerIdentity(conn *net.UnixConn) (Peer, error) {
	return Peer{}, &protocol.Error{
		Code:       "not_available",
		MessageKey: "errors.not_available",
	}
}
