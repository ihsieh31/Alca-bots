//go:build linux && alca_m7

package vault

import (
	"context"
	"errors"
	"os"
	"strconv"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/sys/unix"
)

var errSystemdKey = errors.New("vault: required systemd key unavailable or changed")

// SystemdKey owns the sole descriptor inherited by the coordinator. It stores
// file identity only. The vault clears each returned key after constructing AEAD.
type SystemdKey struct {
	file    *os.File
	root    *os.File
	owner   uint32
	initial unix.Stat_t
}

var _ KeySource = (*SystemdKey)(nil)

func validHandoff(serviceUID uint32, uid, euid, pid int, getenv func(string) string) bool {
	return uid > 0 && euid == uid && uint32(uid) == serviceUID && getenv("LISTEN_PID") == strconv.Itoa(pid) && getenv("LISTEN_FDS") == "1" && getenv("LISTEN_FDNAMES") == "alca-vault"
}

// NewSystemdKey takes ownership of fd 3 only for the configured service UID.
// Environment metadata identifies the handoff but never selects a path or key.
func NewSystemdKey(serviceUID uint32) (*SystemdKey, error) {
	if !validHandoff(serviceUID, os.Getuid(), os.Geteuid(), os.Getpid(), os.Getenv) {
		return nil, errSystemdKey
	}
	file, err := takeSystemdFile()
	if err != nil {
		return nil, err
	}
	root, err := os.Open("/")
	if err != nil {
		file.Close()
		return nil, errSystemdKey
	}
	return bindSystemdKey(root, file, 0)
}

// bindSystemdKey consumes both handles. Only the production constructor selects
// the trust anchor and owner. Tests supply synthetic unprivileged fixtures.
func bindSystemdKey(root, file *os.File, owner uint32) (*SystemdKey, error) {
	s := &SystemdKey{root: root, file: file, owner: owner}
	if err := s.inspect(nil); err != nil {
		s.Close()
		return nil, errSystemdKey
	}
	return s, nil
}

func (s *SystemdKey) Close() error {
	if errors.Join(s.file.Close(), s.root.Close()) != nil {
		return errSystemdKey
	}
	return nil
}

func (s *SystemdKey) Key(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := make([]byte, chacha20poly1305.KeySize)
	if s.inspect(key) != nil {
		clear(key)
		return nil, errSystemdKey
	}
	if err := ctx.Err(); err != nil {
		clear(key)
		return nil, err
	}
	return key, nil
}

// Keep both descriptors pinned against Close. Positional reads do not share
// offsets between concurrent vault requests. A nil buffer means metadata only.
func (s *SystemdKey) inspect(buf []byte) error {
	root, err := s.root.SyscallConn()
	if err != nil {
		return errSystemdKey
	}
	file, err := s.file.SyscallConn()
	if err != nil {
		return errSystemdKey
	}
	valid := false
	err = root.Control(func(base uintptr) {
		expected, err := keyMetadata(int(base), s.owner)
		if err != nil {
			return
		}
		err = file.Control(func(fd uintptr) {
			flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
			if err != nil || flags&(unix.O_ACCMODE|unix.O_PATH) != unix.O_RDONLY {
				return
			}
			var st unix.Stat_t
			if unix.Fstat(int(fd), &st) != nil || !sameKey(st, expected) {
				return
			}
			if buf == nil {
				s.initial = st
				valid = true
				return
			}
			if !sameKey(st, s.initial) {
				return
			}
			n, err := unix.Pread(int(fd), buf, 0)
			if err != nil || n != len(buf) {
				return
			}
			valid = unix.Fstat(int(fd), &st) == nil && sameKey(st, s.initial)
		})
		if err != nil {
			valid = false
		}
	})
	if err != nil || !valid {
		return errSystemdKey
	}
	return nil
}

func sameKey(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Uid == b.Uid && a.Mode == b.Mode && a.Nlink == b.Nlink && a.Size == b.Size && a.Ctim == b.Ctim
}

// O_PATH permits metadata checks on a root-only file without giving the
// coordinator permission to open the path for reading.
func keyMetadata(base int, owner uint32) (unix.Stat_t, error) {
	var st unix.Stat_t
	for _, part := range []string{".", "etc", "alca", "vault.key"} {
		flags := unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW
		if part != "vault.key" {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(base, part, flags, 0)
		if err != nil {
			return st, errSystemdKey
		}
		defer unix.Close(fd)
		if unix.Fstat(fd, &st) != nil || st.Uid != owner {
			return st, errSystemdKey
		}
		if part == "vault.key" {
			if st.Mode != unix.S_IFREG|0400 || st.Nlink != 1 || st.Size != chacha20poly1305.KeySize {
				return st, errSystemdKey
			}
		} else if st.Mode&0022 != 0 {
			return st, errSystemdKey
		}
		base = fd
	}
	return st, nil
}

func takeSystemdFile() (*os.File, error) {
	const inherited = 3
	if _, err := unix.FcntlInt(inherited, unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		return nil, errSystemdKey
	}
	file := os.NewFile(inherited, "alca-vault")
	if file == nil {
		return nil, errSystemdKey
	}
	return file, nil
}
