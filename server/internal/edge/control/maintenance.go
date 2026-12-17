//go:build alca_m6

package control

import (
	"errors"
	"os"
	"os/user"
	"strconv"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
)

var errMaintenanceDenied = errors.New("maintenance requires an unprivileged member of the OS admin group")

// RequireMaintenanceAdmin applies the control policy to the local process.
// Neither the target group nor the asserted credentials are CLI parameters.
func RequireMaintenanceAdmin() error {
	admin, err := user.LookupGroup("admin")
	if err != nil {
		return errMaintenanceDenied
	}
	groups, err := os.Getgroups()
	if err != nil {
		return errMaintenanceDenied
	}
	return maintenanceAdmin(admin, os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid(), groups)
}

func maintenanceAdmin(admin *user.Group, uid, euid, gid, egid int, groups []int) error {
	if admin == nil || admin.Name != "admin" || uid <= 0 || uid != euid || gid != egid || gid < 0 {
		return errMaintenanceDenied
	}
	target, err := strconv.ParseUint(admin.Gid, 10, 32)
	if err != nil || target == uint64(^uint32(0)) {
		return errMaintenanceDenied
	}
	peer := host.Peer{UID: uint32(uid), GID: uint32(gid), Groups: []uint32{uint32(gid)}}
	for _, group := range groups {
		if group < 0 {
			return errMaintenanceDenied
		}
		peer.Groups = append(peer.Groups, uint32(group))
	}
	if !isAdminPeer(peer, uint32(target)) {
		return errMaintenanceDenied
	}
	return nil
}
