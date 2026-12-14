package notwoe

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ErrCancelled is returned by the write operations when the caller's
// ProgressReporter cancellation hook (see CancelWhen) reports that the
// operation should stop. The device may be only partially written.
var ErrCancelled = errors.New("write cancelled")

// ProgressReporter renders phase-based progress to a writer (stderr).
type ProgressReporter struct {
	w          io.Writer
	tty        bool
	total      int64
	phaseBase  int64
	phaseName  string
	phaseDone  int64
	start      time.Time
	lastRender time.Time
	lastPct    int
	lastNotify time.Time
	onProgress func(fraction float64, phase string, done, total int64)
	cancelWhen func() bool

	// Snapshot of the last line actually rendered, so a forced re-render
	// that would print the identical line (EndPhase immediately followed
	// by Finish) is suppressed instead of duplicating it in non-TTY logs.
	rendered      bool
	renderedPhase string
	renderedDone  int64
	renderedTotal int64
}

func NewProgress(w io.Writer, tty bool, total int64) *ProgressReporter {
	return &ProgressReporter{w: w, tty: tty, total: total, start: time.Now(), lastPct: -1}
}

func (p *ProgressReporter) SetTotal(total int64) {
	p.total = total
	p.start = time.Now()
}

// OnProgress registers a callback invoked (throttled, from whichever
// goroutine calls Add) with the overall fraction, current phase, and
// done/total bytes. It lets a GUI drive a progress bar from the same
// writers the CLI uses. The callback must be goroutine-safe (e.g. post to
// the UI thread); progress state itself is owned by the writing goroutine.
func (p *ProgressReporter) OnProgress(fn func(fraction float64, phase string, done, total int64)) *ProgressReporter {
	p.onProgress = fn
	return p
}

// CancelWhen registers fn as the cancellation check for a write
// operation: the copy loops poll it between chunks and abort with
// ErrCancelled as soon as it reports true. fn must be cheap and safe to
// call from the goroutine performing the write. With no hook registered
// (the CLI default) an operation is never cancelled this way.
func (p *ProgressReporter) CancelWhen(fn func() bool) *ProgressReporter {
	if p != nil {
		p.cancelWhen = fn
	}
	return p
}

// Cancelled reports whether the registered cancellation hook asks the
// operation to stop. A nil reporter or hook never cancels.
func (p *ProgressReporter) Cancelled() bool {
	return p != nil && p.cancelWhen != nil && p.cancelWhen()
}

func (p *ProgressReporter) notify(force bool) {
	if p.onProgress == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(p.lastNotify) < 50*time.Millisecond {
		return
	}
	p.lastNotify = now
	frac := 0.0
	if p.total > 0 {
		frac = float64(p.overallDone()) / float64(p.total)
		if frac > 1 {
			frac = 1
		}
	}
	p.onProgress(frac, p.phaseName, p.overallDone(), p.total)
}

func (p *ProgressReporter) StartPhase(name string, phaseTotal int64) {
	if p == nil {
		return
	}
	p.phaseBase += p.phaseDone
	p.phaseDone = 0
	p.phaseName = name
	p.lastPct = -1
	p.notify(true)
	p.render(true)
}

func (p *ProgressReporter) Add(n int64) {
	if p == nil || n <= 0 {
		return
	}
	p.phaseDone += n
	p.notify(false)
	p.render(false)
}

func (p *ProgressReporter) EndPhase() {
	if p == nil {
		return
	}
	p.notify(true)
	p.render(true)
}

func (p *ProgressReporter) Finish() {
	if p == nil {
		return
	}
	p.notify(true)
	p.render(true)
	if p.tty && p.w != nil {
		fmt.Fprintln(p.w)
	}
}

func (p *ProgressReporter) overallDone() int64 { return p.phaseBase + p.phaseDone }

func (p *ProgressReporter) render(force bool) {
	if p.w == nil {
		return
	}
	now := time.Now()
	if !force && p.tty && now.Sub(p.lastRender) < 100*time.Millisecond {
		return
	}
	done := p.overallDone()
	// A forced render (EndPhase/Finish) must not repeat the exact line
	// the previous render already produced: on a TTY that is a harmless
	// redraw, but in a redirected log it is a duplicate final 100% line.
	if force && p.rendered && p.phaseName == p.renderedPhase && done == p.renderedDone && p.total == p.renderedTotal {
		return
	}
	var pct int
	if p.total > 0 {
		pct = min(int(done*100/p.total), 100)
	}
	if !p.tty && !force && pct < p.lastPct+5 {
		return
	}
	if !p.tty && pct == p.lastPct && !force {
		return
	}
	p.lastRender = now
	p.lastPct = pct
	p.rendered = true
	p.renderedPhase = p.phaseName
	p.renderedDone = done
	p.renderedTotal = p.total

	elapsed := now.Sub(p.start).Seconds()
	speed := float64(0)
	if elapsed > 0 {
		speed = float64(done) / elapsed
	}
	eta := ""
	if speed > 0 && p.total > done {
		secs := int(float64(p.total-done) / speed)
		eta = " ETA " + formatDuration(time.Duration(secs)*time.Second)
	}
	line := fmt.Sprintf("%s: %d%% (%s/%s) at %s/s%s",
		p.phaseName, pct, FormatBytes(done), FormatBytes(p.total), FormatBytes(int64(speed)), eta)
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
