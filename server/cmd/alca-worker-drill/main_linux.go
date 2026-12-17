//go:build linux && alca_m7

// Command alca-worker-drill checks only preprovisioned M7 fixture identities.
// It never creates accounts, changes permissions or executes a system command.
package main

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const root = "/var/lib/alca"
const fixture = ".alca-m7-isolation"
const payload = "synthetic worker drill\n"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("PASS", os.Args[1])
}

func run(ctx context.Context, args []string) error {
	if len(args) != 1 || os.Geteuid() == 0 || os.Geteuid() != os.Getuid() {
		return errors.New("expected unprivileged prepare, isolation or lifecycle")
	}
	current, err := user.Current()
	if err != nil {
		return err
	}
	names := [2]string{"m7test-a", "m7test-b"}
	switch args[0] {
	case "prepare", "isolation":
		if current.Username == "alca-"+names[1] {
			names[0], names[1] = names[1], names[0]
		}
		own, _ := host.MemberHome(root, names[0])
		other, _ := host.MemberHome(root, names[1])
		if current.Username != "alca-"+names[0] || current.HomeDir != own {
			return errors.New("expected fixture account")
		}
		return probe(own, other, args[0] == "prepare")
	case "lifecycle":
		if current.Username != "_alca" {
			return errors.New("expected _alca")
		}
	default:
		return errors.New("unknown drill")
	}
	svc := uint32(os.Geteuid())
	var members [2]host.WorkerIdentity
	for i, name := range names {
		account, err := user.Lookup("alca-" + name)
		if err != nil {
			return err
		}
		uid, err := strconv.ParseUint(account.Uid, 10, 32)
		if err != nil || uid == 0 || uint32(uid) == svc || uint32(uid) == members[0].UID {
			return errors.New("distinct non-root identities required")
		}
		members[i], err = host.WorkerIdentityFor(root, "usr_m7test_"+name, "alca-"+name, uint32(uid))
		if err != nil || members[i].Home != account.HomeDir {
			return errors.New("unexpected member home")
		}
	}
	accounts := host.NewAccounts("/run/alca/helper.sock")
	workers, _ := host.NewWorkers(accounts, svc, protocol.MinClientVersion)
	paths := [2]string{}
	for i, name := range names {
		paths[i], err = host.MemberWorkerSocket(root, name)
		if err != nil {
			return err
		}
		if _, err = os.Lstat(paths[i]); !errors.Is(err, os.ErrNotExist) {
			return errors.New("expected cold fixture workers")
		}
	}
	var handles []int
	defer func() {
		for _, fd := range handles {
			unix.Close(fd)
		}
	}()
	check := func(i int) error {
		status, err := workers.Status(ctx, members[i])
		if err != nil {
			return err
		}
		if status.UserID != members[i].UserID || len(status.ActiveAttemptIDs) != 0 {
			return errors.New("unexpected worker binding or active attempts")
		}
		if err = checkSocket(paths[i], members[i].UID, uint32(os.Getegid())); err != nil {
			return err
		}
		fd, err := workerHandle(paths[i], members[i].UID)
		if err != nil {
			return err
		}
		handles = append(handles, fd)
		return nil
	}
	for i := range members {
		if err = check(i); err != nil {
			return err
		}
	}
	if err = waitGone(ctx, paths, 115*time.Second, 150*time.Second, time.Second); err != nil {
		return err
	}
	if err = confirmExit(handles); err != nil {
		return err
	}
	for i, name := range names {
		if err = check(i); err != nil {
			return err
		}
		if err = accounts.StopWorker(ctx, name); err != nil {
			return err
		}
	}
	if err = waitGone(ctx, paths, 0, 10*time.Second, 100*time.Millisecond); err != nil {
		return err
	}
	return confirmExit(handles[2:])
}

func probe(own, other string, prepare bool) error {
	info, err := os.Lstat(own)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return errors.New("unsafe fixture home")
	}
	path := filepath.Join(own, fixture)
	if prepare {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = io.WriteString(f, payload)
		return errors.Join(err, f.Close())
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return errors.New("unsafe fixture file")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(len(payload)+1)))
	if err != nil || string(b) != payload {
		return errors.New("unexpected fixture contents")
	}
	foreign, err := os.OpenFile(filepath.Join(other, fixture), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		foreign.Close()
		return errors.New("cross-account fixture readable")
	}
	if !errors.Is(err, os.ErrPermission) {
		return errors.New("expected permission denial")
	}
	return nil
}

func checkSocket(path string, uid, gid uint32) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st := info.Sys().(*syscall.Stat_t)
	if info.Mode()&os.ModeSocket == 0 || st.Uid != uid || st.Gid != gid || info.Mode().Perm() != 0770 {
		return errors.New("unexpected worker socket permissions")
	}
	return nil
}

func waitGone(ctx context.Context, paths [2]string, min, max, interval time.Duration) error {
	start := time.Now()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	timer := time.NewTimer(max)
	defer timer.Stop()
	for {
		gone := true
		for _, path := range paths {
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				if time.Since(start) < min {
					return errors.New("worker exited too early")
				}
				continue
			}
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSocket == 0 {
				return errors.New("unexpected socket replacement")
			}
			gone = false
		}
		if gone {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("worker socket still present")
		case <-ticker.C:
		}
	}
}

// SO_PEERPIDFD binds the observation to the connected peer without relying on
// a recyclable numeric PID. This diagnostic never sends a signal.
func workerHandle(path string, uid uint32) (int, error) {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return -1, err
	}
	defer conn.Close()
	peer, err := host.PeerIdentity(conn)
	if err != nil || peer.UID != uid {
		return -1, errors.New("wrong worker peer")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return -1, err
	}
	var optionErr error
	var handle int
	if err = raw.Control(func(fd uintptr) {
		handle, optionErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}); err != nil {
		return -1, err
	}
	if optionErr != nil {
		return -1, fmt.Errorf("SO_PEERPIDFD required: %w", optionErr)
	}
	return handle, nil
}

func confirmExit(handles []int) error {
	for _, fd := range handles {
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(poll, 2000)
		if err != nil {
			return err
		}
		if n != 1 || poll[0].Revents&unix.POLLIN == 0 {
			return errors.New("worker process exit unconfirmed")
		}
	}
	return nil
}
