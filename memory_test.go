package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func memoryFixture() MemoryInfo {
	return MemoryInfo{Total: 16 << 30, Available: 2 << 30, SwapTotal: 8 << 30,
		SwapFree: 100 << 20, HasPressure: true, HasOOM: true, BootID: "boot-a", OOMKills: 5}
}

func TestMemorySustainedThresholds(t *testing.T) {
	var state MemoryState
	var window memoryWindow
	now := time.Unix(1000000, 0)
	m := memoryFixture()
	step := func(want string) {
		t.Helper()
		got := window.advance(&state, m, now)
		now = now.Add(memoryInterval)
		if (want == "" && got != "") || (want != "" && !strings.Contains(got, want)) {
			t.Fatalf("want %q, got %q at %v", want, got, now)
		}
	}
	for i := 0; i < 20; i++ {
		step("") // 87.5% used, high swap, no actual pressure: quiet.
	}
	m.Available = 900 << 20
	for i := 0; i < 10; i++ {
		step("")
	}
	step("memory warning") // Full five minutes, not five samples.
	for i := 0; i < 20; i++ {
		step("")
	}
	m.Available = 100 << 20
	step("")
	step("")
	step("memory critical")
	for i := 0; i < 5; i++ {
		step("")
	}
	m.Available = 1 << 30
	for i := 0; i < 12; i++ {
		step("")
	} // Cannot recover at warning levels.
	m.Available = 2 << 30
	for i := 0; i < 10; i++ {
		step("")
	}
	step("memory recovered")
	step("")
	m.Available = 100 << 20
	step("")
	m.Available = 2 << 30
	step("") // Brief dip is forgotten.
	m.Available = 100 << 20
	step("")
	step("")
	step("memory critical") // Direct healthy -> critical, without a warning.
}

func TestMemoryPressureAndRecovery(t *testing.T) {
	var state MemoryState
	var window memoryWindow
	now := time.Unix(1000000, 0)
	m := memoryFixture()
	m.Some60 = 25
	for i := 0; i <= 10; i++ {
		got := window.advance(&state, m, now.Add(time.Duration(i)*memoryInterval))
		if (i < 10 && got != "") || (i == 10 && !strings.Contains(got, "warning")) {
			t.Fatalf("pressure warning sample %d: %s", i, got)
		}
	}
	now = now.Add(6 * time.Minute)
	m.Full60 = 12
	for i := 0; i <= 2; i++ {
		got := window.advance(&state, m, now.Add(time.Duration(i)*memoryInterval))
		if (i < 2 && got != "") || (i == 2 && !strings.Contains(got, "critical")) {
			t.Fatalf("pressure critical sample %d: %s", i, got)
		}
	}
	now = now.Add(90 * time.Second)
	m.Some60, m.Full60 = 15, 0
	for i := 0; i < 12; i++ {
		if got := window.advance(&state, m, now); got != "" {
			t.Fatal(got)
		}
		now = now.Add(memoryInterval)
	}
	m.Some60 = 0
	m.PressureFailed = true
	m.HasPressure = false
	for i := 0; i < 12; i++ {
		if got := window.advance(&state, m, now); got != "" {
			t.Fatal("failed PSI reading counted as recovery:", got)
		}
		now = now.Add(memoryInterval)
	}
	m.PressureFailed, m.HasPressure = false, true
	for i := 0; i <= 10; i++ {
		got := window.advance(&state, m, now.Add(time.Duration(i)*memoryInterval))
		if (i < 10 && got != "") || (i == 10 && !strings.Contains(got, "recovered")) {
			t.Fatalf("pressure recovery sample %d: %s", i, got)
		}
	}
}

func TestMemoryGapsBreakContinuity(t *testing.T) {
	m := memoryFixture()
	m.Available = 900 << 20
	var state MemoryState
	var w memoryWindow
	now := time.Unix(1000000, 0)
	for i := 0; i < 10; i++ {
		w.advance(&state, m, now.Add(time.Duration(i)*memoryInterval))
	}
	if got := w.advance(&state, m, now.Add(8*time.Minute)); got != "" {
		t.Fatal("unobserved gap counted toward sustained warning:", got)
	}
	w = memoryWindow{} // A failed required reading resets observation windows.
	if got := w.advance(&state, m, now.Add(9*time.Minute)); got != "" {
		t.Fatal(got)
	}
}

func TestMemoryOOMRestartAndReboot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	var alerts []string
	eng := NewEngine(Config{}, st, func(text, key string) {
		if key != "" {
			t.Error("unexpected Details button")
		}
		alerts = append(alerts, text)
	})
	m := memoryFixture()
	now := time.Unix(1000000, 0)
	var window memoryWindow
	step := func() {
		eng.applyMemory(m, now, &window, nil)
		now = now.Add(memoryInterval)
	}
	step()
	if len(alerts) != 0 {
		t.Fatal("historical kills replayed:", alerts)
	}
	m.OOMKills++
	step()
	if len(alerts) != 1 || !strings.Contains(alerts[0], "OOM kill detected (1 new)") {
		t.Fatal(alerts)
	}
	eng.st, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	window = memoryWindow{}
	step()
	m.OOMKills++
	step()
	if len(alerts) != 1 {
		t.Fatal("restart or ongoing OOM repeated:", alerts)
	}
	// Every new kill interrupts recovery. After five healthy minutes, rearm.
	for i := 0; i <= 10; i++ {
		step()
	}
	if len(alerts) != 2 || !strings.Contains(alerts[1], "recovered") {
		t.Fatal(alerts)
	}
	m.OOMKills++
	step()
	if len(alerts) != 3 {
		t.Fatal("OOM did not rearm:", alerts)
	}
	m.BootID, m.OOMKills = "boot-b", 100
	step()
	if len(alerts) != 3 {
		t.Fatal("reboot baseline replayed:", alerts)
	}
	m.OOMKills++
	step()
	if len(alerts) != 4 {
		t.Fatal("new boot OOM missed:", alerts)
	}
	m.OOMKills = 0
	step()
	if len(alerts) != 4 {
		t.Fatal("counter decrease overflowed:", alerts)
	}
}

func TestMemoryLimits(t *testing.T) {
	for _, total := range []uint64{1 << 30, 8 << 30, 16 << 30, 64 << 30} {
		warning, critical, recovery := memoryLimits(total)
		if critical >= warning || warning >= recovery || recovery >= total || warning > 1<<30 {
			t.Fatalf("bad thresholds for %d: %d %d %d", total, warning, critical, recovery)
		}
	}
	warning, critical, recovery := memoryLimits(16 << 30)
	if warning != 1<<30 || critical != 500<<20 || recovery != 1536<<20 {
		t.Fatal(warning, critical, recovery)
	}
}

const testMemInfo = `MemTotal:       16777216 kB
MemFree:          102400 kB
MemAvailable:    2097152 kB
Cached:          8388608 kB
SwapTotal:       8388608 kB
SwapFree:         102400 kB
`

func TestMemoryReaders(t *testing.T) {
	m, err := parseMemInfo(strings.NewReader(testMemInfo))
	if err != nil || m.Total != 16<<30 || m.Available != 2<<30 {
		t.Fatal(m, err)
	}
	for _, bad := range []string{
		strings.ReplaceAll(testMemInfo, "MemAvailable:", "Missing:"),
		strings.ReplaceAll(testMemInfo, "2097152", "-1"),
		strings.ReplaceAll(testMemInfo, "2097152", "99999999999"),
		strings.ReplaceAll(testMemInfo, "kB", "MB"),
		strings.ReplaceAll(testMemInfo, "16777216", "0"),
	} {
		if _, err := parseMemInfo(strings.NewReader(bad)); err == nil {
			t.Fatal("invalid meminfo accepted:", bad)
		}
	}
	some, full, err := parseMemoryPressure(strings.NewReader("some avg10=2 avg60=20.50 avg300=3 total=4\nfull avg10=1 avg60=10.25 avg300=2 total=3\n"))
	if err != nil || some != 20.5 || full != 10.25 {
		t.Fatal(some, full, err)
	}
	for _, bad := range []string{"", "some avg60=1", "some avg60=NaN\nfull avg60=1", "some avg60=101\nfull avg60=1"} {
		if _, _, err := parseMemoryPressure(strings.NewReader(bad)); err == nil {
			t.Fatal("invalid PSI accepted:", bad)
		}
	}
	if count, err := parseOOMKills(strings.NewReader("pgfault 999\noom_kill 12\n")); err != nil || count != 12 {
		t.Fatal(count, err)
	}
	for _, bad := range []string{"", "oom_kill", "oom_kill -1"} {
		if _, err := parseOOMKills(strings.NewReader(bad)); err == nil {
			t.Fatal("bad OOM counter accepted:", bad)
		}
	}
}

func TestReadMemoryOptionalKernelFeatures(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("meminfo", testMemInfo)
	write("sys/kernel/random/boot_id", "test-boot\n")
	write("vmstat", "oom_kill 12\n")
	write("pressure/memory", "some avg60=1.50\nfull avg60=0.25\n")
	m, err := readMemory(root)
	if err != nil || !m.HasPressure || !m.HasOOM || m.BootID != "test-boot" || m.OOMKills != 12 {
		t.Fatal(m, err)
	}
	write("pressure/memory", "broken PSI")
	m, err = readMemory(root)
	if err != nil || m.HasPressure || !m.PressureFailed || len(m.Issues) == 0 {
		t.Fatal(m, err)
	}
	if err := os.Remove(filepath.Join(root, "pressure/memory")); err != nil {
		t.Fatal(err)
	}
	write("vmstat", "pgfault 100\n") // Older kernel without oom_kill.
	m, err = readMemory(root)
	if err != nil || m.HasPressure || m.HasOOM || m.PressureFailed {
		t.Fatal(m, err)
	}
	write("vmstat", "oom_kill 999\n")
	write("sys/kernel/random/boot_id", "")
	m, err = readMemory(root)
	if err != nil || m.HasOOM {
		t.Fatal("OOM detection needs boot identity:", m, err)
	}
	write("meminfo", "invalid")
	if _, err := readMemory(root); err == nil {
		t.Fatal("required reading failure ignored")
	}
}

func TestMemoryCommand(t *testing.T) {
	b := &Bot{}
	text, kb := b.command(context.Background(), "/memory")
	if kb != nil || (!strings.Contains(text, "Memory") && !strings.Contains(text, "Could not read memory")) {
		t.Fatal(text, kb)
	}
	if got := memorySummary(memoryFixture()); !strings.Contains(got, "Available RAM: 2.00 GiB") || !strings.Contains(got, "OOM kills since boot: 5") {
		t.Fatal(got)
	}
}
