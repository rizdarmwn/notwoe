package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rizdarmwn/notwoe/internal/testimage"
)

func TestCheckCommandOK(t *testing.T) {
	devPath := sparseDeviceFile(t, 16<<20)
	var stdout bytes.Buffer
	if code := run([]string{"check", "--device", devPath, "--passes", "2", "--yes"},
		bytes.NewReader(nil), &stdout, ioDiscard{}); code != 0 {
		t.Fatalf("check exit=%d stdout=%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Flash integrity check OK") {
		t.Errorf("stdout missing OK summary:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "2 pass(es)") {
		t.Errorf("stdout missing pass count:\n%s", stdout.String())
	}
}

func TestCheckCommandValidation(t *testing.T) {
	devPath := sparseDeviceFile(t, 1<<20)
	if code := run([]string{"check", "--device", devPath, "--passes", "99", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code != 2 {
		t.Errorf("passes=99 exit=%d want 2", code)
	}
	if code := run([]string{"check", "--yes"},
		bytes.NewReader(nil), ioDiscard{}, ioDiscard{}); code != 2 {
		t.Errorf("missing device exit=%d want 2", code)
	}
	// Without --yes, anything but YES aborts before touching the device.
	if code := run([]string{"check", "--device", devPath},
		bytes.NewReader([]byte("no\n")), ioDiscard{}, ioDiscard{}); code != 1 {
		t.Errorf("unconfirmed check exit=%d want 1", code)
	}
}

func TestWriteCheckFlashCLI(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: patternBytesCLI(81, 10_000)},
		{Path: "sources/install.wim", Data: patternBytesCLI(82, 20_000)},
	}, "FLASHCLI", true, false)
	isoPath := writeTempCLI(t, "win.iso", img)
	devPath := sparseDeviceFile(t, 512<<20)

	var stdout bytes.Buffer
	code := run([]string{"write", "--image", isoPath, "--device", devPath, "--mode", "windows",
		"--check-flash", "--yes"},
		bytes.NewReader(nil), &stdout, ioDiscard{})
	if code != 0 {
		t.Fatalf("write --check-flash exit=%d stdout=%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Flash check:") {
		t.Errorf("summary missing flash check line:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Flash integrity: OK") {
		t.Errorf("result missing flash integrity line:\n%s", stdout.String())
	}
}
