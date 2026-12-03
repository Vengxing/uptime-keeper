package main

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const memoryInterval = 30 * time.Second

type MemoryInfo struct {
	Total, Available, SwapTotal, SwapFree uint64
	Some60, Full60                        float64
	HasPressure, HasOOM                   bool
	PressureFailed                        bool
	OOMKills                              uint64
	BootID                                string
	Issues                                []string
}

// Only alert state and the OOM baseline are persisted; pending durations must
// be observed continuously by this process, never inferred across downtime.
type MemoryState struct {
	Level          string `json:"level,omitempty"`
	BootID         string `json:"boot_id,omitempty"`
	OOMKills       uint64 `json:"oom_kills,omitempty"`
	HasOOMBaseline bool   `json:"has_oom_baseline,omitempty"`
	OOMAlerted     bool   `json:"oom_alerted,omitempty"`
}

type memoryWindow struct {
	last, warning, critical, recovery time.Time
}

// The proposed thresholds apply to a 16 GiB (or larger) VPS. Scale down on
// smaller machines so a healthy 1 GiB VPS can actually recover.
func memoryLimits(total uint64) (warning, critical, recovery uint64) {
	warning, critical, recovery = 1<<30, 500<<20, 1536<<20
	if total < 16<<30 {
		warning = total / 16
		critical = warning * 500 / 1024
		recovery = warning * 3 / 2
	}
	return
}

func heldSince(since *time.Time, condition bool, now time.Time, duration time.Duration) bool {
	if !condition {
		*since = time.Time{}
		return false
	}
	if since.IsZero() {
		*since = now
	}
	return now.Sub(*since) >= duration
}

// advance returns at most one alert per sample. Critical stays latched until
// recovery; repeated OOM kills get one notification per incident, not per kill.
func (w *memoryWindow) advance(state *MemoryState, m MemoryInfo, now time.Time) string {
	if !w.last.IsZero() && (now.Before(w.last) || now.Sub(w.last) > 2*memoryInterval) {
		*w = memoryWindow{}
	}
	if m.BootID != "" && m.BootID != state.BootID {
		*state = MemoryState{BootID: m.BootID}
		*w = memoryWindow{}
	}
	w.last = now
	var kills uint64
	if m.HasOOM && m.BootID != "" {
		if state.HasOOMBaseline && m.OOMKills > state.OOMKills {
			kills = m.OOMKills - state.OOMKills
		}
		state.OOMKills, state.HasOOMBaseline = m.OOMKills, true
	}
	warnLimit, criticalLimit, recoveryLimit := memoryLimits(m.Total)
	pressureWarning := m.HasPressure && m.Some60 >= 20
	pressureCritical := m.HasPressure && m.Full60 >= 10
	warning := heldSince(&w.warning, m.Available < warnLimit || pressureWarning || pressureCritical, now, 5*time.Minute)
	critical := heldSince(&w.critical, m.Available < criticalLimit || pressureCritical, now, time.Minute)
	healthyPressure := !m.PressureFailed && (!m.HasPressure || (m.Some60 < 10 && m.Full60 < 5))
	recovered := heldSince(&w.recovery, kills == 0 && m.Available > recoveryLimit && healthyPressure, now, 5*time.Minute)
	if kills > 0 {
		firstOOM := !state.OOMAlerted
		state.OOMAlerted = true
		if state.Level != "critical" || firstOOM {
			state.Level = "critical"
			return fmt.Sprintf("🔴 memory critical · OOM kill detected (%d new)", kills)
		}
	}
	if critical && state.Level != "critical" {
		state.Level = "critical"
		return "🔴 memory critical · low available RAM or severe pressure for 1 minute"
	}
	if warning && state.Level == "" {
		state.Level = "warning"
		return "⚠️ memory warning · low available RAM or pressure for 5 minutes"
	}
	if recovered && state.Level != "" {
		state.Level, state.OOMAlerted = "", false
		return "🟢 memory recovered · healthy for 5 minutes"
	}
	return ""
}

func memorySummary(m MemoryInfo) string {
	text := fmt.Sprintf("Available RAM: %.2f GiB of %.2f GiB\nSwap used: %.2f GiB of %.2f GiB",
		float64(m.Available)/(1<<30), float64(m.Total)/(1<<30),
		float64(m.SwapTotal-m.SwapFree)/(1<<30), float64(m.SwapTotal)/(1<<30))
	if m.HasPressure {
		text += fmt.Sprintf("\nMemory stalls (60s avg): some %.2f%% · full %.2f%%", m.Some60, m.Full60)
	} else {
		text += "\nMemory pressure: unavailable on this kernel"
	}
	if m.HasOOM {
		text += fmt.Sprintf("\nKernel OOM kills since boot: %d", m.OOMKills)
	} else {
		text += "\nKernel OOM detection: unavailable"
	}
	return text
}

func (e *Engine) applyMemory(m MemoryInfo, now time.Time, window *memoryWindow, capture *memoryCapture) {
	var alert string
	var critical bool
	err := e.st.With(func(data *Data) {
		alert = window.advance(&data.Memory, m, now)
		critical = alert != "" && data.Memory.Level == "critical"
	})
	if err != nil {
		logLimited("memory-save", "save memory state: %v", err)
	}
	if critical && capture != nil {
		if err := capture.save(e.st.path+".memory-incident.json", now, alert); err != nil {
			logLimited("memory-capture-save", "save memory incident: %v", err)
		}
	}
	if alert != "" {
		e.notify(alert+" · <b>"+esc(diskHost())+"</b>\n"+memorySummary(m), "")
	}
}

func (e *Engine) runMemory(ctx context.Context) {
	ticker := time.NewTicker(memoryInterval)
	defer ticker.Stop()
	sampler := time.NewTicker(memorySampleInterval)
	defer sampler.Stop()
	var window memoryWindow
	var capture memoryCapture
	check := func() {
		m, err := ScanMemory()
		if err != nil {
			// A failed reading breaks continuity; it never counts as recovery.
			window = memoryWindow{}
			logLimited("memory", "memory discovery: %v", err)
		} else {
			if len(m.Issues) > 0 {
				logLimited("memory-optional", "memory discovery: %s", strings.Join(m.Issues, "; "))
			}
			e.applyMemory(m, time.Now(), &window, &capture)
		}
	}
	capture.sample("/proc", time.Now())
	check()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check()
		case <-sampler.C:
			capture.sample("/proc", time.Now())
		}
	}
}

func (b *Bot) memoryView() string {
	m, err := ScanMemory()
	if err != nil {
		return "⚠️ Could not read memory: " + esc(err.Error())
	}
	warning, critical, recovery := memoryLimits(m.Total)
	text := "<b>Memory · " + esc(diskHost()) + "</b>\n" + memorySummary(m)
	if b.st != nil {
		b.st.Read(func(data *Data) {
			if data.Memory.Level != "" && (m.BootID == "" || m.BootID == data.Memory.BootID) {
				text += "\nAlert state: " + esc(data.Memory.Level) + " (waiting for sustained recovery)"
			}
		})
	}
	text += fmt.Sprintf("\n\nChecked every 30s. RAM warning below %.0f MiB for 5m; critical below %.0f MiB for 1m; recovery above %.0f MiB for 5m with low pressure.",
		float64(warning)/(1<<20), float64(critical)/(1<<20), float64(recovery)/(1<<20))
	text += "\nPressure can also alert: some ≥20% for 5m or full ≥10% for 1m (60s averages). Kernel OOM kills alert on detection. No repeating alerts or alerts based on swap usage alone."
	for _, issue := range m.Issues {
		text += "\n⚠️ " + esc(issue)
	}
	return text
}
