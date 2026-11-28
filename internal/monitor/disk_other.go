//go:build !linux

package monitor

// DiskSpace is only known on Linux, where the program runs.
func DiskSpace(string) (total, free uint64) { return 0, 0 }
