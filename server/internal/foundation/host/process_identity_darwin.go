//go:build darwin

package host

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
)

func processStartIdentity(pid int) (string, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	if info.Proc.P_pid == 0 {
		return "", os.ErrNotExist
	}
	return fmt.Sprintf("%d:%d", info.Proc.P_starttime.Sec, info.Proc.P_starttime.Usec), nil
}
