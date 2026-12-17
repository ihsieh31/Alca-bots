//go:build !darwin

package host

import "errors"

// cloneFile 在非 darwin 平台不支援 clonefile，交由一般複製處理。
func cloneFile(src, dst string) error {
	return errCloneNotSupported
}

func isCloneNotSupported(err error) bool {
	return errors.Is(err, errCloneNotSupported)
}
