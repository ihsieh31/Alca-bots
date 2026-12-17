//go:build alca_m6

package control

import (
	"os/user"
	"testing"
)

func TestMaintenanceAdmin(t *testing.T) {
	admin := &user.Group{Name: "admin", Gid: "80"}
	for _, tc := range []struct {
		group                *user.Group
		uid, euid, gid, egid int
		groups               []int
		allowed              bool
	}{
		{admin, 501, 501, 20, 20, []int{20, 80}, true},
		{admin, 501, 501, 80, 80, nil, true},
		{admin, 501, 501, 20, 20, []int{20}, false},
		{admin, 0, 0, 80, 80, nil, false},
		{admin, 501, 502, 80, 80, nil, false},
		{admin, 501, 501, 20, 80, nil, false},
		{nil, 501, 501, 80, 80, nil, false},
		{&user.Group{Name: "other", Gid: "80"}, 501, 501, 80, 80, nil, false},
		{&user.Group{Name: "admin", Gid: "0"}, 501, 501, 0, 0, nil, false},
		{&user.Group{Name: "admin", Gid: "invalid"}, 501, 501, 80, 80, nil, false},
	} {
		if ok := maintenanceAdmin(tc.group, tc.uid, tc.euid, tc.gid, tc.egid, tc.groups) == nil; ok != tc.allowed {
			t.Fatalf("policy mismatch: %+v", tc)
		}
	}
}
