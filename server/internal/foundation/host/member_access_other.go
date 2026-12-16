//go:build !darwin

package host

import (
	"context"
	"os"
)

func MemberAccess(ctx context.Context, path string, uid uint32, writable bool) error {
	if uid != 0 && uid == uint32(os.Geteuid()) {
		return nil
	}
	return notAvailableError()
}
