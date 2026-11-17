package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskThresholdsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	// Pre-feature state must still load with monitoring enabled automatically.
	if err := os.WriteFile(path, []byte(`{"watch":{},"names":{},"known":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	var alerts []string
	eng := NewEngine(Config{}, st, func(text, key string) {
		if key != "" {
			t.Error("disk alerts must not have service Details buttons")
		}
		alerts = append(alerts, text)
	})
	disk := DiskInfo{Device: "/dev/vdb2", Mount: "/mnt/data", Total: 100 << 30, Available: 11 << 30, HasInodes: true}
	check := func(percent, count int, label string) {
		t.Helper()
		disk.UsedPercent = percent
		eng.applyDisks([]DiskInfo{disk})
		if len(alerts) != count {
			t.Fatalf("at %d%%: got %d alerts, want %d: %v", percent, len(alerts), count, alerts)
		}
		if label != "" && !strings.Contains(alerts[count-1], label) {
			t.Fatalf("expected %q in %s", label, alerts[count-1])
		}
	}
	check(89, 1, "storage warning") // Already high at first installation.
	check(89, 1, "")
	check(84, 1, "")
	check(85, 1, "")
	check(95, 2, "storage critical")
	check(94, 2, "")
	check(96, 2, "")
	st, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	eng.st = st
	check(96, 2, "")    // Restart must preserve the critical latch.
	eng.applyDisks(nil) // Missing/failed readings must not reset it.
	check(80, 2, "")
	check(79, 3, "storage recovered")
	check(79, 3, "")
	check(85, 4, "storage warning")
	disk.InodePercent = 99
	eng.applyDisks([]DiskInfo{disk})
	eng.applyDisks([]DiskInfo{disk})
	if len(alerts) != 5 || !strings.Contains(alerts[4], "inodes critical") {
		t.Fatalf("independent inode alert: %v", alerts)
	}
	if !strings.Contains(alerts[0], "/dev/vdb2") || !strings.Contains(alerts[0], "/mnt/data") || !strings.Contains(alerts[0], "11.0 GiB available") {
		t.Fatalf("missing alert details: %s", alerts[0])
	}
}

func TestDiskStartsCriticalAndHealthyStaysQuiet(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var alerts []string
	e := NewEngine(Config{}, st, func(text, _ string) { alerts = append(alerts, text) })
	e.applyDisks([]DiskInfo{{Device: "/dev/vda3", Mount: "/", UsedPercent: 73}})
	if len(alerts) != 0 {
		t.Fatal(alerts)
	}
	e.applyDisks([]DiskInfo{{Device: "/dev/vdb2", Mount: "/mnt/data", UsedPercent: 100}})
	if len(alerts) != 1 || !strings.Contains(alerts[0], "storage critical") {
		t.Fatal(alerts)
	}
}

func TestDiskPercentReservedSpace(t *testing.T) {
	for _, tc := range []struct {
		used, available uint64
		want            int
	}{
		{79, 11, 88}, {0, 100, 0}, {1, 0, 100}, {0, 0, 0}, {85, 15, 85},
	} {
		if got := diskPercent(tc.used, tc.available); got != tc.want {
			t.Errorf("(%d,%d): got %d want %d", tc.used, tc.available, got, tc.want)
		}
	}
}

func TestDiskMountDiscovery(t *testing.T) {
	fixture := `20 1 253:3 / / rw,relatime - ext4 /dev/vda3 rw
21 1 253:18 / /mnt/data rw,relatime shared:1 - ext4 /dev/vdb2 rw
22 1 253:2 / /boot/efi rw - vfat /dev/vda2 rw
23 1 0:2 / /run rw - tmpfs tmpfs rw
24 1 7:0 / /snap/core20/2922 ro - squashfs /dev/loop0 ro
25 1 0:3 / /mnt/data/docker/overlay2/abc/merged rw - overlay overlay rw
26 1 253:18 /docker /some/container rw - ext4 /dev/vdb2 rw
27 1 0:4 / /network rw - nfs host:/data rw
28 1 253:19 / /read-only ro - ext4 /dev/vdc1 rw
29 1 253:20 / /mnt/my\040drive rw - xfs /dev/vdd1 rw
30 1 253:3 / /bind-root rw - ext4 /dev/vda3 rw
31 1 7:1 / /loop rw - ext4 /dev/loop1 rw
`
	got, err := parseDiskMounts(strings.NewReader(fixture))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/", "/boot/efi", "/mnt/data", "/mnt/my drive"}
	if len(got) != len(want) {
		t.Fatalf("unexpected mounts: %+v", got)
	}
	for i, mount := range got {
		if mount.Path != want[i] {
			t.Errorf("mount %d: %s want %s", i, mount.Path, want[i])
		}
	}
	for _, input := range []string{"broken", "1 - ext4 /dev/x rw"} {
		if _, err := parseDiskMounts(strings.NewReader(input)); err == nil {
			t.Fatalf("expected error for %q", input)
		}
	}
}

func TestDisksCommand(t *testing.T) {
	b := &Bot{}
	text, kb := b.command(context.Background(), "/disks")
	if kb != nil || !strings.Contains(text, "Disks") || !strings.Contains(text, "No repeating alerts") {
		t.Fatalf("unexpected view: %s %v", text, kb)
	}
	if text := diskSummary(DiskInfo{Device: "<disk>", Mount: "/a&b"}); strings.Contains(text, "<disk>") || !strings.Contains(text, "/a&amp;b") {
		t.Fatalf("disk summary must escape HTML: %s", text)
	}
}
