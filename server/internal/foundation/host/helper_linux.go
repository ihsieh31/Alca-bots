//go:build linux && alca_m7

package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
	"time"
)

type workerAction uint8

const (
	startInstance workerAction = iota + 1
	stopInstance
)

const drillRoot = "/var/lib/alca"

type linuxDrillOps struct {
	unsupportedHelperOps
	authorize func(string, workerAction) error
	run       func(context.Context, string, ...string) error
}

func newHelperOps(root string, serviceUID uint32) HelperOps {
	if root != drillRoot || serviceUID == 0 || os.Geteuid() != 0 {
		return unsupportedHelperOps{}
	}
	svc, err := user.Lookup("_alca")
	if err != nil || svc.Uid != strconv.FormatUint(uint64(serviceUID), 10) {
		return unsupportedHelperOps{}
	}
	return &linuxDrillOps{
		authorize: func(name string, action workerAction) error {
			if action == stopInstance {
				return nil
			}
			if err := checkDrillMarker(); err != nil {
				return err
			}
			account, err := user.Lookup(unixUserName(name))
			if err != nil {
				return notAvailableError()
			}
			group, err := user.LookupGroup(account.Username)
			if err != nil || group.Gid != account.Gid {
				return forbiddenError()
			}
			groups, err := account.GroupIds()
			if err != nil {
				return notAvailableError()
			}
			return checkDrillAccount(name, svc, account, groups)
		},
		run: func(ctx context.Context, path string, args ...string) error {
			cmd := exec.CommandContext(ctx, path, args...)
			cmd.Dir = "/"
			cmd.Env = []string{"PATH=/usr/sbin:/usr/bin", "LANG=C"}
			return cmd.Run()
		},
	}
}

// The worker drill is unavailable until an administrator opts in separately.
// All ancestors are protected before the marker itself is inspected.
func checkDrillMarker() error {
	for _, path := range []string{"/", "/etc", "/etc/alca", "/etc/alca/linux-worker-drill"} {
		info, err := os.Lstat(path)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 {
			return notAvailableError()
		}
		if path == "/etc/alca/linux-worker-drill" {
			if !info.Mode().IsRegular() || info.Size() != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
				return notAvailableError()
			}
		} else if !info.IsDir() {
			return notAvailableError()
		}
	}
	return nil
}

func checkDrillAccount(name string, svc, account *user.User, groups []string) error {
	home, err := MemberHome(drillRoot, name)
	if err != nil || account == nil || svc == nil || account.Username != unixUserName(name) || account.HomeDir != home || account.Uid == svc.Uid || account.Gid == svc.Gid {
		return forbiddenError()
	}
	for _, value := range []string{account.Uid, account.Gid} {
		id, err := strconv.ParseUint(value, 10, 32)
		if err != nil || id == 0 || id >= 4294967295 || strconv.FormatUint(id, 10) != value {
			return forbiddenError()
		}
	}
	for _, gid := range groups {
		if gid != account.Gid {
			return forbiddenError()
		}
	}
	return nil
}

func (o *linuxDrillOps) EnsureWorker(ctx context.Context, name string) error {
	return o.change(ctx, name, startInstance)
}
func (o *linuxDrillOps) StopWorker(ctx context.Context, name string) error {
	return o.change(ctx, name, stopInstance)
}

func (o *linuxDrillOps) change(ctx context.Context, name string, action workerAction) error {
	if name != "m7test-a" && name != "m7test-b" {
		return forbiddenError()
	}
	var verb string
	switch action {
	case startInstance:
		verb = "start"
	case stopInstance:
		verb = "stop"
	default:
		return forbiddenError()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := o.authorize(name, action); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := o.run(ctx, "/usr/bin/systemctl", "--system", "--no-ask-password", "--no-pager", verb, "alca-worker@"+name+".service")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("host: worker systemd operation failed")
	}
	return nil
}
