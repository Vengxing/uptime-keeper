package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
)

// DiskState latches each metric's highest alert until it recovers below 80%.
// Keeping it separate from service watches enables automatic monitoring.
type DiskState struct {
	Space  string `json:"space,omitempty"`
	Inodes string `json:"inodes,omitempty"`
}

type DiskInfo struct {
	Device, Mount             string
	Total, Available          uint64
	UsedPercent, InodePercent int
	HasInodes                 bool
}

// Use space available to ordinary processes, matching df's reserved-block
// handling. A filesystem with no available blocks is full even for small totals.
func diskPercent(used, available uint64) int {
	denom := float64(used) + float64(available)
	if denom == 0 {
		return 0
	}
	return int(math.Ceil(float64(used) / denom * 100))
}

// No downgrade alert at 95 -> 94 or re-warning at 84 -> 85. Only escalation
// or full recovery rearms the alerts, avoiding threshold oscillation spam.
func diskLevel(previous string, percent int) (next string, changed bool) {
	next = previous
	switch {
	case percent < 80:
		next = ""
	case percent >= 95:
		next = "critical"
	case percent >= 85 && previous == "":
		next = "warning"
	}
	return next, next != previous
}

func diskHost() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "VPS"
	}
	return host
}

func diskSummary(d DiskInfo) string {
	text := fmt.Sprintf("%s (%s)\n%d%% used · %.1f GiB available of %.1f GiB",
		esc(d.Mount), esc(d.Device), d.UsedPercent,
		float64(d.Available)/(1<<30), float64(d.Total)/(1<<30))
	if d.HasInodes {
		text += fmt.Sprintf("\nInodes: %d%% used", d.InodePercent)
	}
	return text
}

func (e *Engine) applyDisks(disks []DiskInfo) {
	var alerts []string
	host := diskHost()
	err := e.st.With(func(data *Data) {
		if data.Disks == nil {
			data.Disks = map[string]DiskState{}
		}
		for _, disk := range disks {
			// Include both mount and source so a replacement disk starts fresh.
			key := disk.Device + "\x00" + disk.Mount
			state := data.Disks[key]
			metrics := []struct {
				name    string
				percent int
				level   *string
			}{{"storage", disk.UsedPercent, &state.Space}}
			if disk.HasInodes {
				metrics = append(metrics, struct {
					name    string
					percent int
					level   *string
				}{"inodes", disk.InodePercent, &state.Inodes})
			}
			for _, m := range metrics {
				next, changed := diskLevel(*m.level, m.percent)
				*m.level = next
				if !changed {
					continue
				}
				label := "🟢 " + m.name + " recovered"
				if next == "warning" {
					label = "⚠️ " + m.name + " warning"
				} else if next == "critical" {
					label = "🔴 " + m.name + " critical"
				}
				alerts = append(alerts, label+" · <b>"+esc(host)+"</b>\n"+diskSummary(disk))
			}
			data.Disks[key] = state
		}
	})
	if err != nil {
		logLimited("disk-save", "save disk state: %v", err)
	}
	for _, alert := range alerts {
		e.notify(alert, "")
	}
}

func (e *Engine) runDisks(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		disks, err := ScanDisks()
		if err != nil {
			logLimited("disks", "disk discovery: %v", err)
		}
		// Partial scans only update successful readings; a failed scan must
		// never imply a recovery or rearm an existing alert.
		if len(disks) > 0 {
			e.applyDisks(disks)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (b *Bot) disksView() string {
	disks, err := ScanDisks()
	var text strings.Builder
	fmt.Fprintf(&text, "<b>Disks · %s</b>\n", esc(diskHost()))
	if err != nil {
		fmt.Fprintf(&text, "⚠️ Could not read all disks: %s\n", esc(err.Error()))
	}
	if len(disks) == 0 && err == nil {
		text.WriteString("No writable local disk filesystems found.\n")
	}
	for _, d := range disks {
		text.WriteString("\n" + diskSummary(d) + "\n")
	}
	text.WriteString("\nAutomatically checked every 60s. Alerts once at 85%, once at 95%, and recovery below 80% (space and inodes). No repeating alerts.")
	return text.String()
}
