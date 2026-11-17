package main

import (
	"bufio"
	"errors"
	"io"
	"sort"
	"strings"
)

type diskMount struct {
	ID, Root, Path, Device string
}

var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func parseDiskMounts(r io.Reader) ([]diskMount, error) {
	// An allowlist excludes network mounts, tmpfs, overlays, and squashfs
	// Snap images. Deduplicate bind mounts by kernel filesystem identity.
	local := map[string]bool{"ext2": true, "ext3": true, "ext4": true,
		"xfs": true, "btrfs": true, "zfs": true, "f2fs": true,
		"jfs": true, "reiserfs": true, "nilfs2": true, "vfat": true,
		"exfat": true, "ntfs": true, "ntfs3": true, "fuseblk": true}
	byID := map[string]diskMount{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		parts := strings.SplitN(scanner.Text(), " - ", 2)
		if len(parts) != 2 {
			return nil, errors.New("malformed mountinfo record")
		}
		left, right := strings.Fields(parts[0]), strings.Fields(parts[1])
		if len(left) < 6 || len(right) < 3 {
			return nil, errors.New("incomplete mountinfo record")
		}
		if !local[right[0]] || hasMountOption(left[5], "ro") || hasMountOption(right[2], "ro") || strings.HasPrefix(right[1], "/dev/loop") {
			continue
		}
		m := diskMount{ID: left[2], Root: mountEscapes.Replace(left[3]),
			Path: mountEscapes.Replace(left[4]), Device: mountEscapes.Replace(right[1])}
		old, exists := byID[m.ID]
		if !exists || (m.Root == "/" && old.Root != "/") ||
			(m.Root == old.Root && (len(m.Path) < len(old.Path) || (len(m.Path) == len(old.Path) && m.Path < old.Path))) {
			byID[m.ID] = m
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	var mounts []diskMount
	for _, m := range byID {
		mounts = append(mounts, m)
	}
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].Path < mounts[j].Path })
	return mounts, nil
}

func hasMountOption(options, option string) bool {
	return strings.Contains(","+options+",", ","+option+",")
}
