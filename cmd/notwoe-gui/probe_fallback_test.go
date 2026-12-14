package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rizdarmwn/notwoe"
)

// An unprivileged user must be able to preflight a physical device:
// ProbeDeviceSize falls back to the unprivileged device listing when the
// read-only open is refused, so prepareWrite succeeds, the destructive
// plan is shown and confirmed, and only the execute step hits the
// permission error that opens the administrator-password dialog.
// Before the fallback, prepare failed at the probe and the password
// dialog appeared with no plan ever confirmed.
func TestPrepareWritePhysicalDeviceUnprivileged(t *testing.T) {
	devs, err := notwoe.ListDevices()
	if err != nil {
		t.Skipf("cannot list devices: %v", err)
	}
	var dev string
	for _, d := range devs {
		if d.Path == "" || d.Size <= 0 {
			continue
		}
		// Raw devices (macOS /dev/rdiskN) are character devices that
		// prepareWrite refuses by design; probe a block device.
		info, err := os.Stat(d.Path)
		if err != nil || notwoe.IsCharDeviceInfo(info) {
			continue
		}
		dev = d.Path
		break
	}
	if dev == "" {
		t.Skip("no listed block device to probe")
	}
	img := filepath.Join(t.TempDir(), "tiny.img")
	if err := os.WriteFile(img, []byte("notwoe probe fallback test"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Safety checks are forced off so the test does not depend on which
	// disk the host happens to have; prepareWrite never writes, and
	// execute is deliberately not called (as root it would write).
	prep, err := prepareWrite(writeRequest{
		imagePath: img, devicePath: dev, mode: "dd",
		force: true, forceSystem: true, verify: true,
	})
	if err != nil {
		t.Fatalf("prepareWrite(%s) as euid %d: %v", dev, os.Geteuid(), err)
	}
	defer prep.close()
	if prep.summary == "" {
		t.Errorf("prepared write has empty confirmation summary")
	}
}
