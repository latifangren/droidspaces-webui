//go:build linux || android

package rootfsarchive

import "syscall"

// freeSpaceBytes returns free bytes available to unprivileged users on
// the filesystem holding dir.
func freeSpaceBytes(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return st.Bavail * uint64(st.Bsize), true
}
