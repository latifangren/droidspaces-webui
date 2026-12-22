//go:build !linux && !android

package rootfsarchive

// freeSpaceBytes is unavailable on this platform; extraction proceeds
// without the free-space floor check.
func freeSpaceBytes(dir string) (uint64, bool) {
	return 0, false
}
