package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	memorySampleInterval = 10 * time.Second
	memoryCapturePeriod  = 2 * time.Minute
	memoryCaptureSamples = int(memoryCapturePeriod/memorySampleInterval) + 1
	memoryProcessLimit   = 4096
	memoryProcessTop     = 8
)

type capturePressure struct {
	Some60 float64 `json:"some_avg60_pct"`
	Full60 float64 `json:"full_avg60_pct"`
}

type memorySample struct {
	At             time.Time         `json:"at"`
	AvailableKiB   *uint64           `json:"available_kib,omitempty"`
	SwapUsedKiB    *uint64           `json:"swap_used_kib,omitempty"`
	MemoryPressure *capturePressure  `json:"memory_pressure,omitempty"`
	IOPressure     *capturePressure  `json:"io_pressure,omitempty"`
	VMCounters     map[string]uint64 `json:"vm_counters_since_boot,omitempty"`
	Processes      []processSample   `json:"processes"`
}

type processSample struct {
	PID        int    `json:"pid"`
	Name       string `json:"name"`
	RSSKiB     int64  `json:"rss_kib"`
	RSSDiffKiB int64  `json:"rss_change_kib,omitempty"`
	FaultDiff  uint64 `json:"major_faults_since_previous_sample,omitempty"`
	IODiff     uint64 `json:"block_io_delay_ticks_since_previous_sample,omitempty"`
	start      uint64
	faults     uint64
	ioDelay    uint64
}

type memoryCapture struct {
	samples  [memoryCaptureSamples]memorySample
	next     int
	previous map[int]processSample
}

func (c *memoryCapture) sample(procRoot string, now time.Time) {
	s := memorySample{At: now}
	if b, err := os.ReadFile(filepath.Join(procRoot, "meminfo")); err == nil {
		if m, err := parseMemInfo(strings.NewReader(string(b))); err == nil {
			available, swapUsed := m.Available/1024, (m.SwapTotal-m.SwapFree)/1024
			s.AvailableKiB, s.SwapUsedKiB = &available, &swapUsed
		}
	}
	s.MemoryPressure = readCapturePressure(filepath.Join(procRoot, "pressure/memory"))
	s.IOPressure = readCapturePressure(filepath.Join(procRoot, "pressure/io"))
	if b, err := os.ReadFile(filepath.Join(procRoot, "vmstat")); err == nil {
		s.VMCounters = captureVMCounters(string(b))
	}
	s.Processes = c.sampleProcesses(procRoot)
	c.samples[c.next] = s
	c.next = (c.next + 1) % len(c.samples)
}

func readCapturePressure(path string) *capturePressure {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	some, full, err := parseMemoryPressure(strings.NewReader(string(b)))
	if err != nil {
		return nil
	}
	return &capturePressure{Some60: some, Full60: full}
}

func captureVMCounters(contents string) map[string]uint64 {
	counters := make(map[string]uint64)
	for _, line := range strings.Split(contents, "\n") {
		key, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		switch key {
		case "pswpin", "pswpout", "pgmajfault", "compact_stall", "pgscan_direct", "pgscan_kswapd":
		default:
			if !strings.HasPrefix(key, "allocstall") {
				continue
			}
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil {
			counters[key] = n
		}
	}
	return counters
}

func (c *memoryCapture) sampleProcesses(procRoot string) []processSample {
	dir, err := os.Open(procRoot)
	if err != nil {
		c.previous = nil
		return nil
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(memoryProcessLimit)
	current := make(map[int]processSample)
	processes := make([]processSample, 0, len(names))
	pageKiB := int64(os.Getpagesize() / 1024)
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil || pid < 1 {
			continue
		}
		b, err := os.ReadFile(filepath.Join(procRoot, name, "stat"))
		if err != nil {
			continue // Processes can exit during enumeration.
		}
		p, ok := parseProcessSample(pid, string(b), pageKiB)
		if !ok {
			continue
		}
		current[pid] = p
		if old, ok := c.previous[pid]; ok && old.start == p.start {
			p.RSSDiffKiB = p.RSSKiB - old.RSSKiB
			if p.faults >= old.faults {
				p.FaultDiff = p.faults - old.faults
			}
			if p.ioDelay >= old.ioDelay {
				p.IODiff = p.ioDelay - old.ioDelay
			}
		}
		processes = append(processes, p)
	}
	c.previous = current
	sort.Slice(processes, func(i, j int) bool {
		a, b := processes[i], processes[j]
		if a.FaultDiff != b.FaultDiff {
			return a.FaultDiff > b.FaultDiff
		}
		if a.IODiff != b.IODiff {
			return a.IODiff > b.IODiff
		}
		if a.RSSDiffKiB != b.RSSDiffKiB {
			return a.RSSDiffKiB > b.RSSDiffKiB
		}
		if a.RSSKiB != b.RSSKiB {
			return a.RSSKiB > b.RSSKiB
		}
		return a.PID < b.PID
	})
	// Copy the shortlist so the rolling buffer doesn't retain the full process list.
	return append([]processSample{}, processes[:min(len(processes), memoryProcessTop)]...)
}

func parseProcessSample(pid int, stat string, pageKiB int64) (processSample, bool) {
	open, close := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || close <= open {
		return processSample{}, false
	}
	// The process name can itself contain spaces and parentheses. The fields
	// after the last ')' start at field 3 of /proc/<pid>/stat.
	f := strings.Fields(stat[close+1:])
	if len(f) <= 21 {
		return processSample{}, false
	}
	faults, faultErr := strconv.ParseUint(f[9], 10, 64)
	start, startErr := strconv.ParseUint(f[19], 10, 64)
	rss, rssErr := strconv.ParseInt(f[21], 10, 64)
	if faultErr != nil || startErr != nil || rssErr != nil || rss < 0 {
		return processSample{}, false
	}
	var ioDelay uint64
	if len(f) > 39 {
		ioDelay, _ = strconv.ParseUint(f[39], 10, 64)
	}
	return processSample{PID: pid, Name: stat[open+1 : close], RSSKiB: rss * pageKiB,
		start: start, faults: faults, ioDelay: ioDelay}, true
}

func (c *memoryCapture) save(path string, now time.Time, alert string) error {
	incident := struct {
		At      time.Time      `json:"alert_at"`
		Alert   string         `json:"alert"`
		Samples []memorySample `json:"samples"`
	}{At: now, Alert: alert, Samples: make([]memorySample, 0, len(c.samples))}
	for i := range c.samples {
		s := c.samples[(c.next+i)%len(c.samples)]
		if !s.At.IsZero() && !s.At.After(now) && now.Sub(s.At) <= memoryCapturePeriod {
			incident.Samples = append(incident.Samples, s)
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".memory-incident-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", "  ")
	writeErr := encoder.Encode(incident)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
