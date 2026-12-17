//go:build alca_m6

package main

import "golang.org/x/sys/unix"

func localDisk(path string) bool {
	var st unix.Statfs_t
	return unix.Statfs(path, &st) == nil && st.Flags&unix.MNT_LOCAL != 0
}
