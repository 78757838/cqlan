//go:build linux || darwin

package web

import "syscall"

// statfsUsage reports total and available bytes of the filesystem holding path.
func statfsUsage(path string) (total, avail uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return st.Blocks * uint64(st.Bsize), st.Bavail * uint64(st.Bsize), nil
}
