//go:build !darwin

package host

import (
	"context"
)

// Linux 的帳號與 worker 實作留到 M7；M1 只提供介面與 not_available。
type unsupportedHelperOps struct{}

var _ HelperOps = unsupportedHelperOps{}

func newHelperOps(_ string, _ uint32) HelperOps {
	return unsupportedHelperOps{}
}

func (unsupportedHelperOps) CreateUser(context.Context, string) (UnixUser, error) {
	return UnixUser{}, notAvailableError()
}

func (unsupportedHelperOps) DisableUser(context.Context, string) error {
	return notAvailableError()
}

func (unsupportedHelperOps) EnsureWorker(context.Context, string) error {
	return notAvailableError()
}

func (unsupportedHelperOps) StopWorker(context.Context, string) error {
	return notAvailableError()
}

func (unsupportedHelperOps) SetACL(context.Context, string, ACL) error {
	return notAvailableError()
}
