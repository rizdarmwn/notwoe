package notwoe

import (
	"bytes"
	"strings"
	"testing"
)

// EndPhase() force-renders the phase's final line and Finish() used to
// force-render it again, duplicating the final 100% line in non-TTY logs.
// A forced re-render with nothing changed must be a no-op.
func TestProgressNoDuplicateFinalLine(t *testing.T) {
	var buf bytes.Buffer
	p := NewProgress(&buf, false, 100)
	p.StartPhase("Writing", 100)
	p.Add(100)
	p.EndPhase()
	p.Finish()
	if got := strings.Count(buf.String(), "Writing: 100%"); got != 1 {
		t.Errorf("final 100%% line rendered %d times, want 1:\n%s", got, buf.String())
	}
}

// On a TTY the duplicate redraw is invisible, but Finish()'s trailing
// newline must still be emitted exactly once.
func TestProgressTTYFinishNewlineKept(t *testing.T) {
	var buf bytes.Buffer
	p := NewProgress(&buf, true, 100)
	p.StartPhase("Writing", 100)
	p.Add(100)
	p.EndPhase()
	p.Finish()
	if got := strings.Count(buf.String(), "100%"); got != 1 {
		t.Errorf("TTY 100%% rendered %d times, want 1: %q", got, buf.String())
	}
	if !strings.HasSuffix(buf.String(), "\n") {
		t.Errorf("TTY Finish() lost its trailing newline: %q", buf.String())
	}
}

// Suppression must key on the rendered done/total/phase, not on the
// percentage: a phase change still prints its first line, and EndPhase
// still flushes a final line whose percentage was throttled below the
// usual 5% step.
func TestProgressPhaseChangeAndFlushStillPrint(t *testing.T) {
	var buf bytes.Buffer
	p := NewProgress(&buf, false, 200)
	p.StartPhase("Phase A", 100)
	p.Add(100)
	p.EndPhase() // duplicates the Add(100) line: suppressed
	p.StartPhase("Phase B", 100)
	p.Add(50)
	p.EndPhase() // duplicates the Add(50) line: suppressed
	p.Finish()   // duplicates again: suppressed
	for _, want := range []string{"Phase A: 0%", "Phase A: 50%", "Phase B: 50%", "Phase B: 75%"} {
		if got := strings.Count(buf.String(), want); got != 1 {
			t.Errorf("%q rendered %d times, want 1:\n%s", want, got, buf.String())
		}
	}
	if got := strings.Count(strings.TrimSpace(buf.String()), "\n"); got != 3 {
		t.Errorf("rendered %d lines, want 4:\n%s", got+1, buf.String())
	}

	var buf2 bytes.Buffer
	q := NewProgress(&buf2, false, 10_000)
	q.StartPhase("Writing", 10_000)
	q.Add(100) // 1%: below the 5% non-TTY step, not rendered by Add
	q.EndPhase()
	q.Finish()
	if got := strings.Count(buf2.String(), "Writing: 1%"); got != 1 {
		t.Errorf("throttled flush rendered %d times, want 1:\n%s", got, buf2.String())
	}
}
