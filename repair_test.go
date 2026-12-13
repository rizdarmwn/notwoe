package notwoe

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/rizdarmwn/notwoe/internal/testimage"
)

func TestRepairBootloader(t *testing.T) {
	isoFiles, contents := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	dev, _ := makeDeviceFile(t, 1<<30)
	if _, err := WriteWindowsImage(src, dev, WindowsOptions{PartitionStyle: "gpt", Verify: false}); err != nil {
		t.Fatalf("WriteWindowsImage: %v", err)
	}
	parts, _, err := ReadGPT(dev, uint64(dev.Size())/512)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatalf("got %d partitions", len(parts))
	}
	espOff := int64(parts[0].StartSector * 512)
	dataOff := int64(parts[1].StartSector * 512)

	// Capture the install image before corruption.
	readInstall := func() []byte {
		er, err := openEXFAT(dev, dataOff)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := er.ListFiles()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.EqualFold(e.Path, "sources/install.wim") {
				rc, _ := er.Open(e)
				b, _ := io.ReadAll(rc)
				rc.Close()
				return b
			}
		}
		t.Fatal("install.wim not found on data partition")
		return nil
	}
	wantInstall := readInstall()

	// Wreck the ESP (zero its first megabyte) and confirm FAT32 is unreadable.
	if _, err := dev.WriteAt(make([]byte, 1<<20), espOff); err != nil {
		t.Fatal(err)
	}
	if _, err := openFAT32(dev, espOff); err == nil {
		t.Fatalf("expected FAT32 open to fail after ESP corruption")
	}

	result, err := RepairBootloader(src, dev, WindowsOptions{Verify: true})
	if err != nil {
		t.Fatalf("RepairBootloader: %v", err)
	}
	if !strings.Contains(result, "Bootloader repaired") {
		t.Errorf("result=%q", result)
	}

	// ESP readable again with the right boot files.
	fr, err := openFAT32(dev, espOff)
	if err != nil {
		t.Fatalf("openFAT32 after repair: %v", err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	foundBoot := false
	for _, e := range entries {
		if strings.EqualFold(e.Path, "efi/boot/bootx64.efi") {
			foundBoot = true
			rc, _ := fr.Open(e)
			got, _ := io.ReadAll(rc)
			rc.Close()
			if !bytes.Equal(got, contents["efi/boot/bootx64.efi"]) {
				t.Errorf("repaired bootx64.efi content mismatch")
			}
		}
	}
	if !foundBoot {
		t.Errorf("bootx64.efi missing after repair")
	}
	// Data partition untouched.
	if got := readInstall(); !bytes.Equal(got, wantInstall) {
		t.Errorf("install.wim changed by repair")
	}
}

func TestRepairBootloaderRejectsLinux(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "README.TXT", Data: []byte("linux")},
	}, "LINVOL", true, false)
	isoPath := writeTempImage(t, "linux.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, _ := makeDeviceFile(t, 512<<20)
	if _, err := RepairBootloader(src, dev, WindowsOptions{}); err == nil {
		t.Fatalf("expected rejection of non-Windows source")
	} else if !strings.Contains(err.Error(), "Windows installation") {
		t.Errorf("unexpected error: %v", err)
	}
	// Sanity: the device file is still there and empty-ish for reuse.
	if _, err := os.Stat(dev.Path()); err != nil {
		t.Fatal(err)
	}
}

func TestRepairBootloaderLegacyRestoresBootCode(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, devPath := makeDeviceFile(t, 1<<30)
	if _, err := WriteWindowsImage(src, dev, WindowsOptions{PartitionStyle: "mbr", BootMode: "legacy", Verify: false}); err != nil {
		t.Fatalf("legacy write: %v", err)
	}
	raw, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the ESP boot code area (keep BPB), then repair.
	espOff := 1 << 20
	for i := espOff + 90; i < espOff+90+len(fat32BootCodeBytes); i++ {
		raw[i] = 0
	}
	if err := os.WriteFile(devPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := RepairBootloader(src, dev, WindowsOptions{Verify: true})
	if err != nil {
		t.Fatalf("RepairBootloader(legacy): %v", err)
	}
	if !strings.Contains(result, "Legacy BIOS boot code restored") {
		t.Errorf("result=%q", result)
	}
	raw2, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw2[espOff+90:espOff+90+len(fat32BootCodeBytes)], fat32BootCodeBytes) {
		t.Errorf("VBR boot code not restored by repair")
	}
	if !bytes.Equal(raw2[:len(legacyMBRBootCode)], legacyMBRBootCode) {
		t.Errorf("MBR boot code damaged by repair")
	}
}

func TestRepairBootloaderRefusesSinglePartition(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, _ := makeDeviceFile(t, 1<<30)
	if _, err := WriteWindowsImage(src, dev, WindowsOptions{Layout: "single-fat32", PartitionStyle: "gpt", Verify: false}); err != nil {
		t.Fatalf("single write: %v", err)
	}
	if _, err := RepairBootloader(src, dev, WindowsOptions{Verify: false}); err == nil {
		t.Fatalf("expected single-partition refusal")
	} else if !strings.Contains(err.Error(), "single-partition") {
		t.Errorf("unexpected error: %v", err)
	}
}
