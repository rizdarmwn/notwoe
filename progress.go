package main

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// progressReporter renders phase-based progress to a writer (stderr).
type progressReporter struct {
	w          io.Writer
	tty        bool
	total      int64
	phaseBase  int64
	phaseName  string
	phaseDone  int64
	start      time.Time
	lastRender time.Time
	lastPct    int
}

func newProgress(w io.Writer, tty bool, total int64) *progressReporter {
	return &progressReporter{w: w, tty: tty, total: total, start: time.Now(), lastPct: -1}
}

func (p *progressReporter) SetTotal(total int64) {
	p.total = total
	p.start = time.Now()
}

func (p *progressReporter) StartPhase(name string, phaseTotal int64) {
	if p == nil || p.w == nil {
		return
	}
	p.phaseBase += p.phaseDone
	p.phaseDone = 0
	p.phaseName = name
	p.lastPct = -1
	p.render(true)
}

func (p *progressReporter) Add(n int64) {
	if p == nil || n <= 0 {
		return
	}
	p.phaseDone += n
	p.render(false)
}

func (p *progressReporter) EndPhase() {
	if p == nil || p.w == nil {
		return
	}
	p.render(true)
}

func (p *progressReporter) Finish() {
	if p == nil || p.w == nil {
		return
	}
	p.render(true)
	if p.tty {
		fmt.Fprintln(p.w)
	}
}

func (p *progressReporter) overallDone() int64 { return p.phaseBase + p.phaseDone }

func (p *progressReporter) render(force bool) {
	if p.w == nil {
		return
	}
	now := time.Now()
	if !force && p.tty && now.Sub(p.lastRender) < 100*time.Millisecond {
		return
	}
	var pct int
	if p.total > 0 {
		pct = min(int(p.overallDone()*100/p.total), 100)
	}
	if !p.tty && !force && pct < p.lastPct+5 {
		return
	}
	if !p.tty && pct == p.lastPct && !force {
		return
	}
	p.lastRender = now
	p.lastPct = pct

	elapsed := now.Sub(p.start).Seconds()
	speed := float64(0)
	if elapsed > 0 {
		speed = float64(p.overallDone()) / elapsed
	}
	eta := ""
	if speed > 0 && p.total > p.overallDone() {
		secs := int(float64(p.total-p.overallDone()) / speed)
		eta = " ETA " + formatDuration(time.Duration(secs)*time.Second)
	}
	line := fmt.Sprintf("%s: %d%% (%s/%s) at %s/s%s",
		p.phaseName, pct, formatBytes(p.overallDone()), formatBytes(p.total), formatBytes(int64(speed)), eta)
	if p.tty {
		bar := progressBar(pct, 24)
		fmt.Fprintf(p.w, "\r%s %s", bar, line)
		// pad to clear remnants
		if len(line)+26 < 100 {
			fmt.Fprint(p.w, strings.Repeat(" ", 100-(len(line)+26)))
		}
	} else {
		fmt.Fprintln(p.w, line)
	}
}

func progressBar(pct, width int) string {
	if width <= 0 {
		width = 24
	}
	filled := min(pct*width/100, width)
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", width-filled) + "]"
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}
