//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func ScanDisks() ([]DiskInfo, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	mounts, err := parseDiskMounts(f)
	if err != nil {
		return nil, err
	}
	var disks []DiskInfo
	var errs []error
	for _, m := range mounts {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(m.Path, &stat); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m.Path, err))
			continue
		}
		if stat.Blocks == 0 || stat.Bsize <= 0 {
			continue
		}
		used := stat.Blocks - minDiskCount(stat.Bfree, stat.Blocks)
		d := DiskInfo{Device: m.Device, Mount: m.Path,
			Total: stat.Blocks * uint64(stat.Bsize), Available: stat.Bavail * uint64(stat.Bsize),
			UsedPercent: diskPercent(used, stat.Bavail), HasInodes: stat.Files > 0}
		if d.HasInodes {
			d.InodePercent = diskPercent(stat.Files-minDiskCount(stat.Ffree, stat.Files), stat.Ffree)
		}
		disks = append(disks, d)
	}
	return disks, errors.Join(errs...)
}

func minDiskCount(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}
