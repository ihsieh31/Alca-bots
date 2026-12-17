package files

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"golang.org/x/sys/unix"
)

// OpenGrantSource serves an exact owner-selected name without following symbolic
// links. Unlike an ordinary owner read, a different logical path is not in scope.
func (l *Library) OpenGrantSource(ctx context.Context, principal protocol.Principal, ownerID, logical string) (io.ReadCloser, error) {
	if err := l.authorize(ctx, principal, ownerID, logical); err != nil {
		return nil, err
	}
	target, err := normalizeLogical(logical)
	if err != nil || target.rel != logical || target.area == "inbox" {
		return nil, ErrInvalidPath
	}
	home, err := l.homeForUser(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(home, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, ErrNotFound
	}
	parts := strings.Split(target.rel, "/")
	for i, part := range parts {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if i+1 < len(parts) {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, ErrNotFound
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), parts[len(parts)-1])
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, ErrNotFound
	}
	return f, nil
}
