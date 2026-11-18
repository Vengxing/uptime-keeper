package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func parseMemInfo(r io.Reader) (MemoryInfo, error) {
	values := map[string]uint64{}
	wanted := map[string]bool{"MemTotal:": true, "MemAvailable:": true, "SwapTotal:": true, "SwapFree:": true}
	s := bufio.NewScanner(r)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) == 0 || !wanted[fields[0]] {
			continue
		}
		if len(fields) != 3 || fields[2] != "kB" {
			return MemoryInfo{}, fmt.Errorf("invalid meminfo field %s", fields[0])
		}
		n, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || n > math.MaxUint64/1024 {
			return MemoryInfo{}, fmt.Errorf("invalid meminfo value %s", fields[0])
		}
		values[fields[0]] = n * 1024
	}
	if err := s.Err(); err != nil {
		return MemoryInfo{}, err
	}
	for key := range wanted {
		if _, ok := values[key]; !ok {
			return MemoryInfo{}, fmt.Errorf("meminfo missing %s", key)
		}
	}
	m := MemoryInfo{Total: values["MemTotal:"], Available: values["MemAvailable:"], SwapTotal: values["SwapTotal:"], SwapFree: values["SwapFree:"]}
	if m.Total == 0 || m.Available > m.Total || m.SwapFree > m.SwapTotal {
		return MemoryInfo{}, errors.New("invalid memory totals")
	}
	return m, nil
}

func parseMemoryPressure(r io.Reader) (some, full float64, err error) {
	values := map[string]float64{}
	s := bufio.NewScanner(r)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) == 0 || (fields[0] != "some" && fields[0] != "full") {
			continue
		}
		for _, field := range fields[1:] {
			if !strings.HasPrefix(field, "avg60=") {
				continue
			}
			n, parseErr := strconv.ParseFloat(strings.TrimPrefix(field, "avg60="), 64)
			if parseErr != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 100 {
				return 0, 0, errors.New("invalid memory pressure avg60")
			}
			values[fields[0]] = n
		}
	}
	if err := s.Err(); err != nil {
		return 0, 0, err
	}
	if len(values) != 2 {
		return 0, 0, errors.New("memory pressure missing some/full avg60")
	}
	return values["some"], values["full"], nil
}

func parseOOMKills(r io.Reader) (uint64, error) {
	s := bufio.NewScanner(r)
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) > 0 && f[0] == "oom_kill" {
			if len(f) != 2 {
				return 0, errors.New("invalid oom_kill counter")
			}
			return strconv.ParseUint(f[1], 10, 64)
		}
	}
	if err := s.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("kernel oom_kill counter unavailable")
}

// procRoot is injectable for tests. No commands, packages or extra privileges
// are needed; these are small, read-only host procfs files.
func readMemory(procRoot string) (MemoryInfo, error) {
	mem, err := os.ReadFile(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return MemoryInfo{}, err
	}
	m, err := parseMemInfo(strings.NewReader(string(mem)))
	if err != nil {
		return MemoryInfo{}, err
	}
	boot, err := os.ReadFile(filepath.Join(procRoot, "sys/kernel/random/boot_id"))
	if err == nil {
		m.BootID = strings.TrimSpace(string(boot))
	}
	if m.BootID == "" {
		m.Issues = append(m.Issues, "Boot ID unavailable; OOM detection disabled to avoid replaying historical kills")
	}
	pressure, err := os.ReadFile(filepath.Join(procRoot, "pressure/memory"))
	if err == nil {
		m.Some60, m.Full60, err = parseMemoryPressure(strings.NewReader(string(pressure)))
		m.HasPressure = err == nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.PressureFailed = true
		m.Issues = append(m.Issues, "Memory pressure: "+err.Error())
	}
	vmstat, err := os.ReadFile(filepath.Join(procRoot, "vmstat"))
	if err == nil {
		m.OOMKills, err = parseOOMKills(strings.NewReader(string(vmstat)))
		m.HasOOM = err == nil && m.BootID != ""
	}
	if err != nil {
		m.Issues = append(m.Issues, "OOM counter: "+err.Error())
	}
	return m, nil
}
