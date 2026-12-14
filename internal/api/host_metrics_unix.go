//go:build linux || darwin

package api

import "syscall"

func collectDiskMetrics(path string) (HostDiskMetrics, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return HostDiskMetrics{Path: path}, err
	}
	bsize := uint64(st.Bsize)
	total := uint64(st.Blocks) * bsize
	free := uint64(st.Bfree) * bsize
	avail := uint64(st.Bavail) * bsize
	var used uint64
	if total > free {
		used = total - free
	}
	return HostDiskMetrics{
		Path:           path,
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		UsedPercent:    pct(used, total),
	}, nil
}
