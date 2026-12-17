//go:build linux && alca_m7

package host

import (
	"errors"
	"fmt"
	"net"
	"unsafe"

	"golang.org/x/sys/unix"
)

// PeerIdentity reads both credential sets on the same pinned socket descriptor.
func PeerIdentity(conn *net.UnixConn) (Peer, error) {
	if conn == nil {
		return Peer{}, errors.New("host: missing unix connection")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var peer Peer
	var readErr error
	if err = raw.Control(func(fd uintptr) { peer, readErr = linuxPeer(int(fd)) }); err != nil {
		return Peer{}, err
	}
	if readErr != nil {
		return Peer{}, fmt.Errorf("host: linux peer credentials: %w", readErr)
	}
	return peer, nil
}

func linuxPeer(fd int) (Peer, error) {
	kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil {
		return Peer{}, err
	}
	if kind != unix.SOCK_STREAM {
		return Peer{}, errors.New("expected stream socket")
	}
	addr, err := unix.Getpeername(fd)
	if err != nil {
		return Peer{}, err
	}
	if _, ok := addr.(*unix.SockaddrUnix); !ok {
		return Peer{}, errors.New("expected unix peer")
	}
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return Peer{}, err
	}
	if cred == nil || cred.Pid <= 0 || cred.Uid == ^uint32(0) || cred.Gid == ^uint32(0) {
		return Peer{}, errors.New("invalid peer credentials")
	}
	groups, err := peerGroups(fd, cred.Gid)
	if err != nil {
		return Peer{}, err
	}
	return Peer{UID: cred.Uid, GID: cred.Gid, Groups: groups}, nil
}

// SO_PEERGROUPS returns a packed array of Linux gid_t values. On ERANGE
// the kernel supplies the required byte count. Bound allocation by NGROUPS_MAX.
func peerGroups(fd int, primary uint32) ([]uint32, error) {
	const maxGroups = 65536
	buf := make([]uint32, 16)
	for {
		capacity := uint32(len(buf) * 4)
		size := capacity
		_, _, errno := unix.Syscall6(unix.SYS_GETSOCKOPT, uintptr(fd), unix.SOL_SOCKET, unix.SO_PEERGROUPS, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0)
		if errno == unix.ERANGE && size > capacity && size <= maxGroups*4 && size%4 == 0 {
			buf = make([]uint32, size/4)
			continue
		}
		if errno != 0 {
			return nil, errno
		}
		if size > capacity || size%4 != 0 {
			return nil, errors.New("malformed peer groups")
		}
		groups := []uint32{primary}
		for _, g := range buf[:size/4] {
			if g == ^uint32(0) {
				return nil, errors.New("invalid peer group")
			}
			if g != primary {
				groups = append(groups, g)
			}
		}
		return groups, nil
	}
}
