package notwoe

import (
	"bytes"
	"github.com/rizdarmwn/notwoe/internal/testimage"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func windowsISOFiles() ([]testimage.File, map[string][]byte) {
	contents := map[string][]byte{
		"efi/boot/bootx64.efi":   patternBytes(31, 20_000),
		"efi/microsoft/boot/bcd": []byte("BCD-STORE"),
		"bootmgr.efi":            []byte("BOOTMGR-EFI"),
		"bootmgr":                []byte("BOOTMGR"),
		"sources/boot.wim":       patternBytes(32, 50_000),
		"sources/install.wim":    patternBytes(33, 80_000),
		"sources/setup.exe":      []byte("SETUP"),
		"setup.exe":              []byte("SETUP-ROOT"),
		"boot/boot.sdi":          patternBytes(34, 3000),
	}
	var files []testimage.File
	for p, data := range contents {
		files = append(files, testimage.File{Path: p, Data: data})
	}
	return files, contents
}

func makeDeviceFile(t *testing.T, size int64) (*BlockDevice, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.img")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	dev, err := OpenBlockDevice(p, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dev.Close() })
	return dev, p
}

func TestWindowsModeGPT(t *testing.T) {
	isoFiles, contents := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, true)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if !src.info.Windows.IsWindows {
		t.Fatalf("windows detection failed: %+v", src.info.Windows)
	}
	dev, devPath := makeDeviceFile(t, 2<<30)
	res, err := WriteWindowsImage(src, dev, WindowsOptions{
		PartitionStyle: "gpt",
		Verify:         true,
		VolumeID:       0x11112222,
	})
	if err != nil {
		t.Fatalf("WriteWindowsImage: %v", err)
	}
	if !res.Verified {
		t.Fatalf("expected verification to pass")
	}
	if res.InstallSHA256 != shaHex(contents["sources/install.wim"]) {
		// contents map keys are lower-case paths as written; install image path
		// detection uses source paths (Joliet case preserved).
		t.Errorf("install hash %s want %s", res.InstallSHA256, shaHex(contents["sources/install.wim"]))
	}
	// Read the GPT back from the device file independently.
	raw, err := os.Open(devPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	parts, _, err := ReadGPT(raw, uint64(2<<30)/512)
	if err != nil {
		t.Fatalf("ReadGPT: %v", err)
	}
	if len(parts) != 2 {
		t.Fatalf("got %d partitions", len(parts))
	}
	if parts[0].TypeGUID != guidESPSys {
		t.Errorf("p1 type %s want ESP", parts[0].TypeGUID.String())
	}
	if parts[1].TypeGUID != guidBasicData {
		t.Errorf("p2 type %s want basic data", parts[1].TypeGUID.String())
	}
	// ESP contents via FAT32 reader.
	esp, err := openFAT32(raw, int64(parts[0].StartSector*512))
	if err != nil {
		t.Fatalf("openFAT32 ESP: %v", err)
	}
	espEntries, err := esp.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	espByPath := map[string]fsEntry{}
	for _, e := range espEntries {
		espByPath[strings.ToLower(e.Path)] = e
	}
	for _, want := range []string{"efi/boot/bootx64.efi", "sources/boot.wim", "bootmgr.efi", "efi/microsoft/boot/bcd"} {
		e, ok := espByPath[want]
		if !ok {
			t.Errorf("ESP missing %s (have %v)", want, espByPath)
			continue
		}
		rc, _ := esp.Open(e)
		got, _ := io.ReadAll(rc)
		rc.Close()
		wantData, ok := contents[want]
		if !ok {
			// Joliet case: find case-insensitively
			for k, v := range contents {
				if strings.EqualFold(k, want) {
					wantData, ok = v, true
				}
			}
		}
		if !bytes.Equal(got, wantData) {
			t.Errorf("ESP %s content mismatch", want)
		}
	}
	if _, ok := espByPath["sources/install.wim"]; ok {
		t.Errorf("ESP should not contain install.wim (it belongs on the data partition)")
	}
	// Data partition via exFAT reader: full tree must match the ISO files.
	data, err := openEXFAT(raw, int64(parts[1].StartSector*512))
	if err != nil {
		t.Fatalf("openEXFAT: %v", err)
	}
	dataEntries, err := data.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	dataByPath := map[string]fsEntry{}
	for _, e := range dataEntries {
		dataByPath[strings.ToLower(e.Path)] = e
	}
	for p, want := range contents {
		e, ok := dataByPath[strings.ToLower(p)]
		if !ok {
			t.Errorf("data partition missing %s", p)
			continue
		}
		rc, _ := data.Open(e)
		got, _ := io.ReadAll(rc)
		rc.Close()
		if !bytes.Equal(got, want) {
			t.Errorf("data %s content mismatch", p)
		}
	}
}

func TestWindowsModeMBR(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, devPath := makeDeviceFile(t, 1<<30)
	res, err := WriteWindowsImage(src, dev, WindowsOptions{
		PartitionStyle: "mbr",
		ESPSize:        128 << 20,
		Verify:         true,
		VolumeID:       0x33334444,
	})
	if err != nil {
		t.Fatalf("WriteWindowsImage MBR: %v", err)
	}
	if len(res.Partitions) != 2 || res.Partitions[0].TypeByte != 0xEF || !res.Partitions[0].Bootable {
		t.Errorf("MBR p1 mismatch: %+v", res.Partitions)
	}
	raw, err := os.Open(devPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	parts, err := ReadMBR(raw)
	if err != nil {
		t.Fatalf("ReadMBR: %v", err)
	}
	if len(parts) != 2 || parts[0].TypeByte != 0xEF || parts[1].TypeByte != 0x07 {
		t.Fatalf("MBR readback mismatch %+v", parts)
	}
}

func TestWindowsModeRejectsNonWindows(t *testing.T) {
	img := testimage.Build([]testimage.File{{Path: "README.TXT", Data: []byte("hello linux")}}, "LINUXVOL", true, false)
	isoPath := writeTempImage(t, "linux.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, devPath := makeDeviceFile(t, 512<<20)
	// Sentinel pattern at the start of the device.
	if _, err := dev.file.WriteAt(bytes.Repeat([]byte{0xAB}, 4096), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteWindowsImage(src, dev, WindowsOptions{PartitionStyle: "gpt", Verify: false}); err == nil {
		t.Fatalf("expected rejection of non-Windows image")
	}
	raw, _ := os.ReadFile(devPath)
	if !bytes.Equal(raw[:4096], bytes.Repeat([]byte{0xAB}, 4096)) {
		t.Errorf("device was modified despite rejection")
	}
	// With Force it should succeed (ESP will be minimal).
	if _, err := WriteWindowsImage(src, dev, WindowsOptions{PartitionStyle: "gpt", Verify: false, Force: true}); err != nil {
		t.Fatalf("forced non-windows write failed: %v", err)
	}
}

func TestWindowsModeDeviceTooSmall(t *testing.T) {
	// A 20 MiB install.wim cannot fit on a 16 MiB device in windows mode.
	isoFiles := []testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: []byte("BOOTWIM")},
		{Path: "sources/install.wim", Data: patternBytes(77, 20<<20)},
	}
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, devPath := makeDeviceFile(t, 16<<20)
	if _, err := dev.file.WriteAt(bytes.Repeat([]byte{0xCD}, 2048), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteWindowsImage(src, dev, WindowsOptions{PartitionStyle: "gpt"}); err == nil {
		t.Fatalf("expected device-too-small error")
	}
	raw, _ := os.ReadFile(devPath)
	if !bytes.Equal(raw[:2048], bytes.Repeat([]byte{0xCD}, 2048)) {
		t.Errorf("device modified despite too-small rejection")
	}
}

func TestWindowsModeFAT32Data(t *testing.T) {
	isoFiles, contents := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, devPath := makeDeviceFile(t, 1<<30)
	res, err := WriteWindowsImage(src, dev, WindowsOptions{
		PartitionStyle: "gpt",
		DataFormat:     "fat32",
		Verify:         true,
		VolumeID:       0x55556666,
	})
	if err != nil {
		t.Fatalf("WriteWindowsImage(fat32): %v", err)
	}
	if res.DataFormat != "fat32" {
		t.Errorf("DataFormat=%q want fat32", res.DataFormat)
	}
	raw, err := os.Open(devPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	parts, _, err := ReadGPT(raw, uint64(1<<30)/512)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatalf("got %d partitions", len(parts))
	}
	fr, err := openFAT32(raw, int64(parts[1].StartSector*512))
	if err != nil {
		t.Fatalf("openFAT32 data partition: %v", err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if strings.EqualFold(e.Path, "sources/install.wim") {
			found = true
			rc, _ := fr.Open(e)
			got, _ := io.ReadAll(rc)
			rc.Close()
			if !bytes.Equal(got, contents["sources/install.wim"]) {
				t.Errorf("install.wim content mismatch on FAT32 data partition")
			}
		}
	}
	if !found {
		t.Errorf("install.wim not found on FAT32 data partition")
	}
}

func TestWindowsLayoutInvalidDataFormat(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := ComputeWindowsLayout(src, 1<<30, WindowsOptions{DataFormat: "ntfs"}); err == nil {
		t.Fatalf("expected invalid data format error")
	} else if !strings.Contains(err.Error(), "invalid data format") {
		t.Errorf("unexpected error: %v", err)
	}
	// Default (empty) must normalize to exFAT.
	layout, err := ComputeWindowsLayout(src, 1<<30, WindowsOptions{})
	if err != nil {
		t.Fatalf("ComputeWindowsLayout(default): %v", err)
	}
	if layout.DataFormat != "exfat" {
		t.Errorf("DataFormat=%q want exfat default", layout.DataFormat)
	}
}
