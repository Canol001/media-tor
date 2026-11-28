package monitor

import "syscall"

// DiskSpace returns the space ordinary programs can use on the disk holding
// dir, and how much of that is free. Space reserved for the system is left out
// of both, so the used space, total minus free, matches what df reports.
func DiskSpace(dir string) (total, free uint64) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, 0
	}
	// The field types differ between processor types.
	block := uint64(s.Bsize)
	used := uint64(s.Blocks) - uint64(s.Bfree)
	free = uint64(s.Bavail) * block
	return used*block + free, free
}
