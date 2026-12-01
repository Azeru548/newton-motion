//go:build !windows

package app

import "syscall"

// freeBytes reports free space for the filesystem that holds path. Bavail is
// the space available to an unprivileged process, which is the number a user
// cares about; Bfree counts blocks reserved for root.
func freeBytes(path string) (int64, error) {
	var stats syscall.Statfs_t
	if err := syscall.Statfs(path, &stats); err != nil {
		return 0, err
	}
	return int64(stats.Bavail) * int64(stats.Bsize), nil
}
