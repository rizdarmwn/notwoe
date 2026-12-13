package notwoe

// Flash integrity / bad-block check.
//
// CheckFlashIntegrity writes a position-dependent pseudo-random pattern to
// every block of the device and reads it back, per pass. Because the
// expected contents vary with the block's address, the check detects not
// only unreadable/unwritable blocks but also fake-capacity flash: a device
// that aliases high addresses onto low ones returns the low block's pattern
// where the high block's pattern belongs. The check is destructive (it
// overwrites the whole device); when integrated into a write it runs before
// the image is written, and the write then proceeds onto verified media.

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

const (
	integrityChunkBytes = 4 << 20
	maxIntegrityPasses  = 8
	maxStoredBadRanges  = 64
)

// IntegrityOptions configures CheckFlashIntegrity.
type IntegrityOptions struct {
	// Passes is the number of write/read-back passes (0 = 1, max 8). Extra
	// passes use different patterns and help catch retention/stuck-at faults.
	Passes   int
	Progress *ProgressReporter
}

// IntegrityBadRange is one contiguous range that failed verification.
type IntegrityBadRange struct {
	Offset int64
	Length int64
	Reason string // "read-back mismatch", or the I/O error encountered
}

// IntegrityResult summarises a flash integrity check.
type IntegrityResult struct {
	DevicePath    string
	Size          int64
	Passes        int
	BytesChecked  int64 // device bytes verified per pass, summed over passes
	BadRanges     []IntegrityBadRange
	BadRangeCount int
	BadBytes      int64
	OK            bool
}

// Summary renders a one-line human-readable result.
func (r IntegrityResult) Summary() string {
	if r.OK {
		return fmt.Sprintf("Flash integrity check OK: %s checked in %d pass(es), no bad blocks found", FormatBytes(r.BytesChecked), r.Passes)
	}
	first := "none"
	if len(r.BadRanges) > 0 {
		b := r.BadRanges[0]
		first = fmt.Sprintf("offset %s, %s", FormatBytes(b.Offset), b.Reason)
	}
	return fmt.Sprintf("Flash integrity check FAILED: %d bad block range(s) covering %s (first at %s) — %s should not be trusted", r.BadRangeCount, FormatBytes(r.BadBytes), first, r.DevicePath)
}

type integrityRW interface {
	ReadAt(p []byte, off int64) (int, error)
	WriteAt(p []byte, off int64) (int, error)
}

type integritySyncer interface {
	Sync() error
}

func normalizeIntegrityPasses(passes int) (int, error) {
	if passes == 0 {
		return 1, nil
	}
	if passes < 0 || passes > maxIntegrityPasses {
		return 0, fmt.Errorf("invalid integrity passes %d (want 1-%d)", passes, maxIntegrityPasses)
	}
	return passes, nil
}

// integrityWorkBytes is the progress-accounted work (write + read-back) of a
// check, for callers that fold it into a larger operation's total.
func integrityWorkBytes(size int64, passes int, enabled bool) int64 {
	if !enabled {
		return 0
	}
	p, err := normalizeIntegrityPasses(passes)
	if err != nil {
		p = 1
	}
	return 2 * int64(p) * size
}

func splitmix64(x uint64) uint64 {
	x += 0x9E3779B97F4A7C15
	x = (x ^ (x >> 30)) * 0xBF58476D1CE4E5B9
	x = (x ^ (x >> 27)) * 0x94D049BB133111EB
	return x ^ (x >> 31)
}

func integritySeed(offset int64, pass int) uint64 {
	return splitmix64(uint64(offset) ^ (uint64(pass+1) * 0x2545F4914F6CDD1D) ^ 0xD1B54A32D192ED03)
}

func fillIntegrityPattern(buf []byte, seed uint64) {
	state := seed | 1
	var tmp [8]byte
	for i := 0; i < len(buf); {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		binary.LittleEndian.PutUint64(tmp[:], state)
		n := copy(buf[i:], tmp[:])
		i += n
	}
}

// runFlashIntegrityCheck is the shared implementation behind
// CheckFlashIntegrity and the write-integrated checks. A non-nil error is
// returned when the check fails (bad blocks) or cannot run; the result is
// still populated for reporting.
func runFlashIntegrityCheck(rw integrityRW, devicePath string, size int64, opts IntegrityOptions) (IntegrityResult, error) {
	res := IntegrityResult{DevicePath: devicePath, Size: size}
	passes, err := normalizeIntegrityPasses(opts.Passes)
	if err != nil {
		return res, err
	}
	res.Passes = passes
	if size <= 0 {
		return res, fmt.Errorf("cannot check %s: device size is %d", devicePath, size)
	}
	prog := opts.Progress
	writeBuf := make([]byte, integrityChunkBytes)
	readBuf := make([]byte, integrityChunkBytes)
	record := func(offset, length int64, reason string) {
		res.BadBytes += length
		if n := len(res.BadRanges); n > 0 {
			last := &res.BadRanges[n-1]
			if last.Reason == reason && last.Offset+last.Length == offset {
				last.Length += length
				return
			}
		}
		res.BadRangeCount++
		if len(res.BadRanges) < maxStoredBadRanges {
			res.BadRanges = append(res.BadRanges, IntegrityBadRange{Offset: offset, Length: length, Reason: reason})
		}
	}
	for pass := range passes {
		if prog != nil {
			prog.StartPhase(fmt.Sprintf("Flash integrity check: writing test pattern (pass %d/%d)", pass+1, passes), size)
		}
		for off := int64(0); off < size; off += integrityChunkBytes {
			if prog.Cancelled() {
				return res, ErrCancelled
			}
			n := min(int64(len(writeBuf)), size-off)
			fillIntegrityPattern(writeBuf[:n], integritySeed(off, pass))
			wn, werr := rw.WriteAt(writeBuf[:n], off)
			if werr != nil {
				record(off, n, fmt.Sprintf("write error: %v", werr))
			} else if int64(wn) != n {
				record(off, n, fmt.Sprintf("short write (%d of %d bytes)", wn, n))
			}
			if prog != nil {
				prog.Add(int64(wn))
			}
		}
		if s, ok := rw.(integritySyncer); ok {
			if err := s.Sync(); err != nil {
				return res, fmt.Errorf("syncing %s during flash integrity check: %w", devicePath, err)
			}
		}
		if prog != nil {
			prog.EndPhase()
			prog.StartPhase(fmt.Sprintf("Flash integrity check: reading back (pass %d/%d)", pass+1, passes), size)
		}
		for off := int64(0); off < size; off += integrityChunkBytes {
			if prog.Cancelled() {
				return res, ErrCancelled
			}
			n := min(int64(len(readBuf)), size-off)
			fillIntegrityPattern(writeBuf[:n], integritySeed(off, pass))
			rn, rerr := rw.ReadAt(readBuf[:n], off)
			switch {
			case rerr != nil:
				record(off, n, fmt.Sprintf("read error: %v", rerr))
			case int64(rn) != n:
				record(off, n, fmt.Sprintf("short read (%d of %d bytes)", rn, n))
			case !bytes.Equal(readBuf[:n], writeBuf[:n]):
				record(off, n, "read-back mismatch")
			}
			if prog != nil {
				prog.Add(int64(rn))
			}
		}
		if prog != nil {
			prog.EndPhase()
		}
		res.BytesChecked += size
	}
	res.OK = res.BadRangeCount == 0
	if !res.OK {
		return res, fmt.Errorf("%s", res.Summary())
	}
	return res, nil
}

// CheckFlashIntegrity runs the destructive bad-block/flash-integrity check
// over the whole device. It returns a result even on failure; a non-nil
// error means the device should not be trusted (or the check could not run).
func CheckFlashIntegrity(dev *BlockDevice, opts IntegrityOptions) (IntegrityResult, error) {
	return runFlashIntegrityCheck(dev, dev.Path(), dev.Size(), opts)
}

// maybeRunFlashIntegrityCheck runs the check when enabled, for callers that
// integrate it into a write. The returned result is zero when disabled.
func maybeRunFlashIntegrityCheck(dev *BlockDevice, enabled bool, passes int, prog *ProgressReporter) (IntegrityResult, error) {
	if !enabled {
		return IntegrityResult{}, nil
	}
	return CheckFlashIntegrity(dev, IntegrityOptions{Passes: passes, Progress: prog})
}
