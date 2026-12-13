package notwoe

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// cancelAfter returns a CancelWhen hook that reports false for the first
// n checks and true from then on.
func cancelAfter(n int) func() bool {
	calls := 0
	return func() bool {
		calls++
		return calls > n
	}
}

func TestWriteDDImageCancelled(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src.img")
	if err := os.WriteFile(srcPath, patternBytes(7, 32<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	devPath := filepath.Join(dir, "dev.img")
	if err := os.WriteFile(devPath, make([]byte, 64<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	dev, err := OpenBlockDevice(devPath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	// hashReader checks before every 4 MiB read: pass two chunks, then
	// cancel during the third.
	prog := NewProgress(nil, false, 0).CancelWhen(cancelAfter(2))
	_, err = WriteDDImage(srcPath, dev, DDOptions{Verify: true, Progress: prog})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("WriteDDImage err = %v, want ErrCancelled", err)
	}
}

type discardRW struct{}

func (discardRW) ReadAt(p []byte, off int64) (int, error)  { return len(p), nil }
func (discardRW) WriteAt(p []byte, off int64) (int, error) { return len(p), nil }

func TestFlashIntegrityCancelled(t *testing.T) {
	// The write loop checks before every 4 MiB chunk: pass one chunk,
	// cancel on the next.
	prog := NewProgress(nil, false, 0).CancelWhen(cancelAfter(1))
	_, err := runFlashIntegrityCheck(discardRW{}, "fake", 64<<20, IntegrityOptions{Passes: 1, Progress: prog})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("runFlashIntegrityCheck err = %v, want ErrCancelled", err)
	}
}

func TestProgressCancelledNil(t *testing.T) {
	var p *ProgressReporter
	if p.Cancelled() {
		t.Fatal("nil reporter must not report cancelled")
	}
	if NewProgress(nil, false, 0).Cancelled() {
		t.Fatal("reporter without a hook must not report cancelled")
	}
}
