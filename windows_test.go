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

func TestWindowsLayoutClusterSizes(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	layout, err := ComputeWindowsLayout(src, 1<<30, WindowsOptions{ESPClusterSize: 4096, DataClusterSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if layout.ESPClusterBytes != 4096 {
		t.Errorf("ESPClusterBytes=%d want 4096", layout.ESPClusterBytes)
	}
	if layout.DataClusterBytes != 1<<20 {
		t.Errorf("DataClusterBytes=%d want %d", layout.DataClusterBytes, int64(1<<20))
	}
	if _, err := ComputeWindowsLayout(src, 1<<30, WindowsOptions{ESPClusterSize: 1000}); err == nil {
		t.Errorf("expected invalid ESP cluster size error")
	} else if !strings.Contains(err.Error(), "cluster") {
		t.Errorf("unexpected error: %v", err)
	}
}

// syntheticInstallWIM builds a small valid WIM (1 metadata blob + 4 data
// blobs) for single-FAT32 split tests.
func syntheticInstallWIM() ([]byte, []wimTestBlob) {
	blobs := []wimTestBlob{
		{metadata: true, stored: patternBytes(71, 200)},
		{stored: patternBytes(72, 1000)},
		{stored: patternBytes(73, 900)},
		{stored: patternBytes(74, 1000)},
		{stored: patternBytes(75, 900)},
	}
	xml := []byte("<WIM><TOTALBYTES>1</TOTALBYTES></WIM>")
	for len(xml) < 100 {
		xml = append(xml, ' ')
	}
	return buildWIMForTest(blobs, []int{0, 1, 2, 3, 4}, xml, 1), blobs
}

func TestWindowsSingleFAT32SplitsInstall(t *testing.T) {
	wim, blobs := syntheticInstallWIM()
	isoFiles := []testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: patternBytes(76, 5000)},
		{Path: "bootmgr", Data: []byte("BOOTMGR")},
		{Path: "sources/boot.wim", Data: patternBytes(77, 4000)},
		{Path: "sources/install.wim", Data: wim},
		{Path: "setup.exe", Data: []byte("SETUP")},
	}
	img := testimage.Build(isoFiles, "SINGLE", true, false)
	isoPath := writeTempImage(t, "single.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	opts := WindowsOptions{Layout: "single-fat32", PartitionStyle: "gpt", SplitPartSize: 2000, Verify: true, VolumeID: 0x77778888}
	layout, err := ComputeWindowsLayout(src, 1<<30, opts)
	if err != nil {
		t.Fatalf("ComputeWindowsLayout(single): %v", err)
	}
	if layout.Layout != "single-fat32" || layout.ESPSizeBytes != 0 {
		t.Errorf("layout=%+v", layout)
	}
	if layout.InstallSplitParts != 4 {
		t.Errorf("InstallSplitParts=%d want 4", layout.InstallSplitParts)
	}
	dev, devPath := makeDeviceFile(t, 1<<30)
	res, err := WriteWindowsImage(src, dev, opts)
	if err != nil {
		t.Fatalf("WriteWindowsImage(single): %v", err)
	}
	if !res.Verified || res.InstallSplitParts != 4 {
		t.Errorf("res=%+v", res)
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
	if len(parts) != 1 || parts[0].TypeGUID != guidESPSys {
		t.Fatalf("GPT=%+v want one ESP partition", parts)
	}
	fr, err := openFAT32(raw, int64(parts[0].StartSector*512))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]fsEntry{}
	for _, e := range entries {
		byPath[strings.ToLower(e.Path)] = e
	}
	if _, ok := byPath["sources/install.wim"]; ok {
		t.Fatalf("single-FAT32 volume must not contain install.wim")
	}
	wantParts := splitWIMPartNames("sources/install.wim", 4)
	seenHashes := map[[20]byte]int{}
	for _, name := range wantParts {
		e, ok := byPath[strings.ToLower(name)]
		if !ok {
			t.Fatalf("missing split part %s (have %v)", name, byPath)
		}
		if e.Size > 2000 {
			t.Errorf("%s size %d exceeds split cap 2000", name, e.Size)
		}
		rc, _ := fr.Open(e)
		content, _ := io.ReadAll(rc)
		rc.Close()
		pw, err := parseWIM(bytes.NewReader(content), int64(len(content)))
		if err != nil {
			t.Fatalf("%s reparse: %v", name, err)
		}
		if pw.partNumber != uint16(len(seenHashes)+1) {
			t.Errorf("%s part_number=%d", name, pw.partNumber)
		}
		for _, be := range pw.data {
			seenHashes[be.hash]++
			got, err := readEntryBytes(bytes.NewReader(content), be)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, orig := range blobs {
				if be.hash == orig.hash() && bytes.Equal(got, orig.stored) {
					found = true
				}
			}
			if !found {
				t.Errorf("%s blob %x content mismatch", name, be.hash[:4])
			}
		}
	}
	for _, b := range blobs[1:] {
		h := b.hash()
		if seenHashes[h] != 1 {
			t.Errorf("blob %x seen %d times want 1", h[:4], seenHashes[h])
		}
	}
	if _, ok := byPath["efi/boot/bootx64.efi"]; !ok {
		t.Errorf("boot file missing from single partition")
	}
	// UEFI mode: no legacy boot code in the VBR.
	bs := make([]byte, 512)
	if _, err := raw.ReadAt(bs, int64(parts[0].StartSector*512)); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(bs[90:110], fat32BootCodeBytes[:20]) {
		t.Errorf("UEFI single-FAT32 volume unexpectedly carries legacy boot code")
	}
}

func TestWindowsSingleFAT32OversizedBlobRejected(t *testing.T) {
	blobs := []wimTestBlob{
		{metadata: true, stored: patternBytes(81, 100)},
		{stored: patternBytes(82, 5000)},
	}
	wim := buildWIMForTest(blobs, []int{0, 1}, []byte("<WIM/>"), 1)
	isoFiles := []testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: []byte("BOOTWIM")},
		{Path: "sources/install.wim", Data: wim},
	}
	img := testimage.Build(isoFiles, "SINGLE", true, false)
	isoPath := writeTempImage(t, "single.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := ComputeWindowsLayout(src, 1<<30, WindowsOptions{Layout: "single-fat32", SplitPartSize: 2000}); err == nil {
		t.Fatalf("expected oversized-blob rejection")
	} else if !strings.Contains(err.Error(), "cannot fit") && !strings.Contains(err.Error(), "needs") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestWindowsLegacyMBRBootCode(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := ComputeWindowsLayout(src, 1<<30, WindowsOptions{BootMode: "legacy", PartitionStyle: "gpt"}); err == nil {
		t.Fatalf("legacy+GPT accepted")
	} else if !strings.Contains(err.Error(), "legacy") {
		t.Errorf("unexpected error: %v", err)
	}
	dev, devPath := makeDeviceFile(t, 1<<30)
	res, err := WriteWindowsImage(src, dev, WindowsOptions{PartitionStyle: "mbr", BootMode: "legacy", Verify: true, VolumeID: 0x9999aaaa})
	if err != nil {
		t.Fatalf("WriteWindowsImage(legacy): %v", err)
	}
	if res.BootMode != "legacy" || len(res.Partitions) != 2 || res.Partitions[0].TypeByte != 0x0C || !res.Partitions[0].Bootable {
		t.Fatalf("res=%+v", res)
	}
	rawBytes, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rawBytes[:len(legacyMBRBootCode)], legacyMBRBootCode) {
		t.Errorf("MBR boot code not installed")
	}
	if rawBytes[510] != 0x55 || rawBytes[511] != 0xAA {
		t.Errorf("MBR signature missing")
	}
	espOff := int(res.Partitions[0].StartSector * 512)
	bs := rawBytes[espOff : espOff+512]
	if bs[510] != 0x55 || bs[511] != 0xAA {
		t.Fatalf("ESP boot sector signature missing")
	}
	if !bytes.Equal(bs[90:90+len(fat32BootCodeBytes)], fat32BootCodeBytes) {
		t.Errorf("ESP VBR boot code not installed")
	}
	if bs[11] != 0x00 || bs[12] != 0x02 {
		t.Errorf("BPB bytes/sector damaged by boot code: %v", bs[11:13])
	}
	if len(legacyMBRBootCode) == 0 || len(legacyMBRBootCode) > 440 {
		t.Errorf("MBR boot code size %d", len(legacyMBRBootCode))
	}
	if len(fat32BootCodeBytes) == 0 || len(fat32BootCodeBytes) > 420 {
		t.Errorf("FAT32 boot code size %d", len(fat32BootCodeBytes))
	}
	if legacyFAT32BootCode("uefi") != nil {
		t.Errorf("UEFI boot code must be nil")
	}
}

// TestExtractSingleFAT32Fixture copies install.swm parts out of a
// single-FAT32 device image (NOTWOE_TEST_SINGLE_IMG) into
// NOTWOE_TEST_SINGLE_OUT, for validation with wimlib-imagex.
func TestExtractSingleFAT32Fixture(t *testing.T) {
	imgPath := os.Getenv("NOTWOE_TEST_SINGLE_IMG")
	outDir := os.Getenv("NOTWOE_TEST_SINGLE_OUT")
	if imgPath == "" || outDir == "" {
		t.Skip("set NOTWOE_TEST_SINGLE_IMG and NOTWOE_TEST_SINGLE_OUT")
	}
	f, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	parts, _, err := ReadGPT(f, uint64(st.Size())/512)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 1 {
		t.Fatalf("want 1 partition, got %d", len(parts))
	}
	fr, err := openFAT32(f, int64(parts[0].StartSector*512))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.IsDir || !isWIMSplitPartOf(e.Path, "sources/install.swm") {
			continue
		}
		rc, err := fr.Open(e)
		if err != nil {
			t.Fatal(err)
		}
		base := e.Path[strings.LastIndex(e.Path, "/")+1:]
		out, err := os.Create(filepath.Join(outDir, base))
		if err != nil {
			rc.Close()
			t.Fatal(err)
		}
		written, err := io.Copy(out, rc)
		rc.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
		n++
		t.Logf("wrote %s (%d bytes)", base, written)
	}
	if n == 0 {
		t.Fatalf("no install.swm parts found")
	}
}

func TestWindowsSingleLegacyMBR(t *testing.T) {
	isoFiles, _ := windowsISOFiles()
	img := testimage.Build(isoFiles, "WINTEST", true, false)
	isoPath := writeTempImage(t, "win.iso", img)
	src, err := OpenSource(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dev, devPath := makeDeviceFile(t, 1<<30)
	res, err := WriteWindowsImage(src, dev, WindowsOptions{Layout: "single-fat32", PartitionStyle: "mbr", BootMode: "legacy", Verify: true, VolumeID: 0xbbbbcccc})
	if err != nil {
		t.Fatalf("WriteWindowsImage(single legacy): %v", err)
	}
	if len(res.Partitions) != 1 || res.Partitions[0].TypeByte != 0x0C || !res.Partitions[0].Bootable {
		t.Fatalf("res=%+v", res)
	}
	rawBytes, err := os.ReadFile(devPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rawBytes[:len(legacyMBRBootCode)], legacyMBRBootCode) {
		t.Errorf("MBR boot code not installed (single legacy)")
	}
	off := int(res.Partitions[0].StartSector * 512)
	if !bytes.Equal(rawBytes[off+90:off+90+len(fat32BootCodeBytes)], fat32BootCodeBytes) {
		t.Errorf("VBR boot code not installed (single legacy)")
	}
}
