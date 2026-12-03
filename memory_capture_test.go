package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryIncidentCapture(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pressure/memory", "some avg60=29.39\nfull avg60=25.06\n")
	write("pressure/io", "some avg60=7.00\nfull avg60=3.00\n")
	write("vmstat", "pswpout 31\npgscan_direct 65\nallocstall_normal 2\n")
	write("meminfo", "MemTotal: 32000 kB\nMemAvailable: 16000 kB\nSwapTotal: 4000 kB\nSwapFree: 3000 kB\n")
	write("123/cmdline", "render\x00--token=private\x00")
	statePath := filepath.Join(root, "state.json")
	incidentPath := statePath + ".memory-incident.json"
	st, err := OpenStore(statePath)
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(Config{}, st, func(string, string) {})
	var capture memoryCapture
	var window memoryWindow
	mem := memoryFixture()
	start := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	for i := 0; i <= 18; i++ {
		fields := strings.Fields(strings.Repeat("0 ", 40))
		fields[9], fields[19], fields[21], fields[39] = fmt.Sprint(9*i), "1", fmt.Sprint(20+i), fmt.Sprint(2*i)
		write("123/stat", "123 (render ) job) "+strings.Join(fields, " "))
		now := start.Add(time.Duration(i) * memorySampleInterval)
		capture.sample(root, now)
		if i >= 12 {
			mem.Full60 = 25.06
		}
		if i%3 == 0 {
			eng.applyMemory(mem, now, &window, &capture)
		}
		if i < 18 {
			if _, err := os.Stat(incidentPath); !os.IsNotExist(err) {
				t.Fatalf("incident appeared before critical alert: %v", err)
			}
		}
	}
	data, err := os.ReadFile(incidentPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private") {
		t.Fatal("command arguments leaked")
	}
	var incident struct {
		Alert   string         `json:"alert"`
		Samples []memorySample `json:"samples"`
	}
	if err := json.Unmarshal(data, &incident); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(incident.Alert, "memory critical") || len(incident.Samples) != memoryCaptureSamples {
		t.Fatalf("unexpected alert or sample count: %q, %d", incident.Alert, len(incident.Samples))
	}
	first := incident.Samples[0]
	last := incident.Samples[len(incident.Samples)-1]
	if !first.At.Equal(start.Add(time.Minute)) || last.At.Sub(first.At) != memoryCapturePeriod ||
		last.IOPressure == nil || last.IOPressure.Full60 != 3 || last.VMCounters["pswpout"] != 31 ||
		last.AvailableKiB == nil || *last.AvailableKiB != 16000 || len(last.Processes) != 1 {
		t.Fatalf("unexpected capture: %+v through %+v", first, last)
	}
	p := last.Processes[0]
	if p.Name != "render ) job" || p.FaultDiff != 9 || p.IODiff != 2 || p.RSSDiffKiB != int64(os.Getpagesize()/1024) {
		t.Fatalf("unexpected process sample: %+v", p)
	}
}
