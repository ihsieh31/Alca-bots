//go:build linux && alca_m7

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"
)

const linuxConfig = "/etc/alca/alca.toml"
const linuxConfigLimit = 64 << 10

func loadConfig(path string) (Config, error) {
	if path != linuxConfig {
		return Config{}, errors.New("linux: expected " + linuxConfig)
	}
	root, err := os.Open("/")
	if err != nil {
		return Config{}, err
	}
	defer root.Close()
	data, err := readSettings(root, 0)
	if err != nil {
		return Config{}, err
	}
	service, err := user.Lookup("_alca")
	if err != nil {
		return Config{}, err
	}
	return decodeSettings(data, service)
}

// readSettings pins each directory before opening its child. Only loadConfig
// chooses the trust anchor. Tests can supply a private directory and owner.
func readSettings(root *os.File, owner uint32) ([]byte, error) {
	dir := root
	for _, name := range []string{".", "etc", "alca", "alca.toml"} {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if name != "alca.toml" {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(int(dir.Fd()), name, flags, 0)
		if err != nil {
			return nil, fmt.Errorf("linux: open %s: %w", name, err)
		}
		dir = os.NewFile(uintptr(fd), name)
		defer dir.Close()
		var st unix.Stat_t
		if err = unix.Fstat(fd, &st); err != nil {
			return nil, err
		}
		if st.Uid != owner || st.Mode&0022 != 0 {
			return nil, errors.New("linux: untrusted settings ownership or permissions")
		}
		if name == "alca.toml" && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size > linuxConfigLimit) {
			return nil, errors.New("linux: invalid settings file")
		}
	}
	data, err := io.ReadAll(io.LimitReader(dir, linuxConfigLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > linuxConfigLimit {
		return nil, errors.New("linux: oversized settings")
	}
	return data, nil
}

func decodeSettings(data []byte, service *user.User) (Config, error) {
	var raw configFile
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&raw); err != nil {
		return Config{}, err
	}
	cfg, err := configFromFile(raw)
	if err != nil {
		return Config{}, err
	}
	uid := strconv.FormatUint(uint64(cfg.ServiceUID), 10)
	gid := strconv.FormatUint(uint64(cfg.AdminGID), 10)
	if service == nil || service.Username != "_alca" || service.Uid != uid || cfg.ServiceUID == ^uint32(0) || cfg.AdminGID == 0 || cfg.AdminGID == ^uint32(0) || service.Gid == gid {
		return Config{}, errors.New("linux: invalid service or admin identity")
	}
	if cfg.DataDir != "/var/lib/alca" || cfg.HelperSocket != "/run/alca/helper.sock" || cfg.ClaudeBin != "/usr/local/bin/claude" || cfg.ShutdownSeconds >= 60 || raw.ShutdownSeconds < 0 || strings.HasSuffix(cfg.Listen, ":0") {
		return Config{}, errors.New("linux: settings do not match systemd service")
	}
	return cfg, nil
}

// Worker and operator processes also read the settings. Only the coordinator
// must run as _alca and must never inherit the control administrator group.
func loadServeConfig(path string) (Config, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return Config{}, err
	}
	groups, err := os.Getgroups()
	if err != nil {
		return Config{}, err
	}
	if err = validateCoordinator(cfg, os.Getuid(), os.Geteuid(), os.Getegid(), groups); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func validateCoordinator(cfg Config, uid, euid, gid int, groups []int) error {
	if uid <= 0 || uid != euid || uint32(uid) != cfg.ServiceUID || gid <= 0 || uint32(gid) == cfg.AdminGID {
		return errors.New("linux: unexpected coordinator credentials")
	}
	for _, group := range groups {
		if group == 0 || uint32(group) == cfg.AdminGID {
			return errors.New("linux: privileged coordinator group")
		}
	}
	return nil
}
