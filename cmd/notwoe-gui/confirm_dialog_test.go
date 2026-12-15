package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/rizdarmwn/notwoe/internal/testimage"
)

// confirmDialogSetup stages a DD image and a fake device, ready to write.
func confirmDialogSetup(t *testing.T) (*guiApp, *ui.Tester, []byte, string) {
	t.Helper()
	img := testimage.Build([]testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello confirm\n")},
	}, "CONFIRM", true, false)
	isoPath := filepath.Join(t.TempDir(), "linux.iso")
	if err := os.WriteFile(isoPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	devicePath := makeSparseFile(t, 16<<20)
	a := newTestApp(devicePath, 16<<20, nil)
	a.confirm = a.dialogConfirm // replace the auto-accept stub with the real dialog
	tt := ui.NewTester(a.view, 760, 720)
	if err := tt.Click("Image"); err != nil {
		t.Fatal(err)
	}
	tt.Type(isoPath)
	waitFor(t, tt, "device auto-selected", func() bool { return a.devicePath.Peek() == devicePath })
	return a, tt, img, devicePath
}

// countConfirms wraps the real dialogConfirm with an invocation counter.
func countConfirms(a *guiApp) *atomic.Int32 {
	var calls atomic.Int32
	orig := a.dialogConfirm
	a.confirm = func(ctx *ui.Context, kind string, summaryRender func() string, needsPassword bool) (string, bool) {
		calls.Add(1)
		return orig(ctx, kind, summaryRender, needsPassword)
	}
	return &calls
}

// Clicking Write shows the in-app warning dialog exactly once; confirming
// in it performs the write with no further prompt.
func TestViewConfirmDialogAsksOnceOnWrite(t *testing.T) {
	a, tt, img, devicePath := confirmDialogSetup(t)
	calls := countConfirms(a)

	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "warning dialog open", func() bool { return a.confirmOpen.Peek() })
	if !tt.HasText("Wipe this device clean and write the image?") {
		t.Errorf("warning headline missing; texts=%q", tt.Texts())
	}
	if !tt.HasText(devicePath) {
		t.Errorf("warning summary does not name the device; texts=%q", tt.Texts())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("warning asked %d times, want 1", got)
	}

	if err := tt.Click("Write"); err != nil {
		t.Fatalf("confirm write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "write completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2 && !a.confirmOpen.Peek()
	})
	if got := calls.Load(); got != 1 {
		t.Errorf("warning asked %d times total, want 1", got)
	}
	got, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(img)], img) {
		t.Errorf("device bytes do not match image after dialog-confirmed write")
	}
	checkClean(t, tt)
}

// The keyboard shortcut reaches the same single warning (the button's
// KeyShortcuts and the window shortcut must not double-fire it).
func TestViewWriteShortcutAsksOnce(t *testing.T) {
	a, tt, _, _ := confirmDialogSetup(t)
	calls := countConfirms(a)

	tt.Key(ui.Cmd, ui.KeyEnter)
	waitFor(t, tt, "warning dialog open", func() bool { return a.confirmOpen.Peek() })
	if err := tt.Click("Write"); err != nil {
		t.Fatalf("confirm write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "write completion", func() bool { return !a.writing.Peek() && a.statusKind.Peek() == 2 })
	if got := calls.Load(); got != 1 {
		t.Errorf("warning asked %d times via shortcut, want 1", got)
	}
	checkClean(t, tt)
}

// Cancel button and Escape both dismiss the warning as a cancellation
// and write nothing.
func TestViewConfirmDialogCancelAndEscape(t *testing.T) {
	a, tt, _, devicePath := confirmDialogSetup(t)
	calls := countConfirms(a)
	sentinel := bytes.Repeat([]byte{0x5A}, 4096)
	sf, err := os.OpenFile(devicePath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sf.WriteAt(sentinel, 0); err != nil {
		t.Fatal(err)
	}
	if err := sf.Close(); err != nil {
		t.Fatal(err)
	}
	cancelled := func() bool {
		return !a.writing.Peek() && !a.confirmOpen.Peek() && a.statusKind.Peek() == 0 &&
			strings.Contains(a.status.Peek(), "Cancelled.")
	}

	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "warning dialog open", func() bool { return a.confirmOpen.Peek() })
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click cancel: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "cancelled via button", cancelled)

	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write again: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "warning dialog reopened", func() bool { return a.confirmOpen.Peek() })
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, "cancelled via Escape", cancelled)

	if got := calls.Load(); got != 2 {
		t.Errorf("warning asked %d times for two attempts, want 2 (one each)", got)
	}
	got, err := os.ReadFile(devicePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:len(sentinel)], sentinel) {
		t.Errorf("device was modified despite cancelling both warnings")
	}
	checkClean(t, tt)
}

// When the write needs administrator rights, the warning dialog itself
// collects the password: an empty submit is challenged inline, and a
// filled one runs the write elevated with no second prompt.
func TestViewConfirmDialogCollectsPassword(t *testing.T) {
	a, tt, _, _ := confirmDialogSetup(t)
	a.needsPassword = func(string) bool { return true }
	var mu sync.Mutex
	var elevatedPw []string
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		mu.Lock()
		elevatedPw = append(elevatedPw, password)
		mu.Unlock()
		if onProgress != nil {
			onProgress(1, "Writing image (DD)")
		}
		return opResult{text: "Done. Stubbed elevated write (DD mode, verified)", verified: true}, nil
	}

	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "warning dialog with password open", func() bool {
		return a.confirmOpen.Peek() && a.confirmNeedsPw.Peek()
	})
	if !tt.HasText("Administrator rights are needed for this write") {
		t.Errorf("password explanation missing; texts=%q", tt.Texts())
	}

	// Empty password: dialog stays open with an inline error.
	if err := tt.Click("Write"); err != nil {
		t.Fatalf("confirm with empty password: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "inline password error", func() bool { return a.confirmErr.Peek() != "" })
	if !a.confirmOpen.Peek() {
		t.Fatal("warning dialog closed on empty password")
	}
	mu.Lock()
	if len(elevatedPw) != 0 {
		t.Fatalf("elevated writer ran %d times on empty password, want 0", len(elevatedPw))
	}
	mu.Unlock()

	if err := tt.Click("Administrator password"); err != nil {
		t.Fatalf("focus password field: %v (texts=%q)", err, tt.Texts())
	}
	tt.Type("secret123")
	if err := tt.Click("Write"); err != nil {
		t.Fatalf("confirm write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "elevated completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2 && !a.confirmOpen.Peek() && !a.authOpen.Peek()
	})
	mu.Lock()
	defer mu.Unlock()
	if len(elevatedPw) != 1 || elevatedPw[0] != "secret123" {
		t.Errorf("elevated passwords=%v, want exactly [secret123]", elevatedPw)
	}
	checkClean(t, tt)
}

// A password rejected by the elevated attempt falls back to the separate
// password dialog (with the write still queued), which can then succeed.
func TestViewConfirmDialogWrongPasswordReopensAuthDialog(t *testing.T) {
	a, tt, _, _ := confirmDialogSetup(t)
	a.needsPassword = func(string) bool { return true }
	var mu sync.Mutex
	var passwords []string
	a.runElevated = func(req writeRequest, password string, onProgress func(frac float64, phase string)) (opResult, error) {
		mu.Lock()
		passwords = append(passwords, password)
		mu.Unlock()
		if password != "secret123" {
			return opResult{}, fmt.Errorf("%w: sudo: 1 incorrect password attempt", errAuthFailed)
		}
		return opResult{text: "Done. Stubbed elevated write (DD mode, verified)", verified: true}, nil
	}

	if err := tt.Click("Write…"); err != nil {
		t.Fatalf("click write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "warning dialog open", func() bool { return a.confirmOpen.Peek() })
	if err := tt.Click("Administrator password"); err != nil {
		t.Fatalf("focus password field: %v (texts=%q)", err, tt.Texts())
	}
	tt.Type("wrongpw")
	if err := tt.Click("Write"); err != nil {
		t.Fatalf("confirm write: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "password dialog reopened", func() bool {
		return a.authOpen.Peek() && a.pendingAuthReq != nil && !a.confirmOpen.Peek()
	})
	if !strings.Contains(a.authError.Peek(), "Incorrect password") {
		t.Errorf("auth dialog error=%q, want Incorrect password notice", a.authError.Peek())
	}

	if err := tt.Click("Administrator password"); err != nil {
		t.Fatalf("focus auth field: %v (texts=%q)", err, tt.Texts())
	}
	tt.Type("secret123")
	if err := tt.Click("Authenticate & write"); err != nil {
		t.Fatalf("authenticate: %v (texts=%q)", err, tt.Texts())
	}
	waitFor(t, tt, "elevated completion", func() bool {
		return !a.writing.Peek() && a.statusKind.Peek() == 2
	})
	mu.Lock()
	defer mu.Unlock()
	if len(passwords) != 2 || passwords[0] != "wrongpw" || passwords[1] != "secret123" {
		t.Errorf("elevated passwords=%v, want [wrongpw secret123]", passwords)
	}
	checkClean(t, tt)
}

func TestElevationPasswordNeeded(t *testing.T) {
	regular := makeSparseFile(t, 1024)
	if elevationPasswordNeeded(regular) {
		t.Errorf("regular disk image file reported as needing a password")
	}
	if elevationPasswordNeeded(filepath.Join(t.TempDir(), "missing.img")) {
		t.Errorf("nonexistent path reported as needing a password")
	}
	if elevationPasswordNeeded(t.TempDir()) {
		t.Errorf("directory reported as needing a password")
	}
}
