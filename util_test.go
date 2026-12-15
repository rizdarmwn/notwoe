package notwoe

import (
	"strings"
	"testing"
	"time"
)

func TestParseSize(t *testing.T) {
	cases := map[string]int64{
		"1024":    1024,
		"512MiB":  512 << 20,
		"512M":    512 << 20,
		"2G":      2 << 30,
		"2GiB":    2 << 30,
		"16GiB":   16 << 30,
		"1.5GiB":  3 << 29,
		"4096K":   4096 << 10,
		"1T":      1 << 40,
		"100B":    100,
		" 3 MiB ": 3 << 20,
		// Localized digits normalize to ASCII (Arabic-Indic,
		// Extended Arabic-Indic, fullwidth), Arabic decimal separator.
		"٥١٢MiB":   512 << 20,
		"۵۱۲MiB":   512 << 20,
		"１６GiB":    16 << 30,
		"1٫5GiB":   3 << 29,
		"١٬٠٢٤KiB": 1 << 20,
	}
	for in, want := range cases {
		got, err := ParseSize(in)
		if err != nil {
			t.Errorf("ParseSize(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseSize(%q)=%d want %d", in, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "12X", "MiB", "- 5", "1.2.3G"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{
		0:       "0 B",
		512:     "512 B",
		1024:    "1.0 KiB",
		1536:    "1.5 KiB",
		1 << 20: "1.0 MiB",
		3 << 30: "3.0 GiB",
	}
	for in, want := range cases {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%d)=%q want %q", in, got, want)
		}
	}
}

func TestProgressBar(t *testing.T) {
	if got := progressBar(0, 10); got != "[----------]" {
		t.Errorf("bar0=%q", got)
	}
	if got := progressBar(100, 10); got != "[##########]" {
		t.Errorf("bar100=%q", got)
	}
	if got := progressBar(50, 10); got != "[#####-----]" {
		t.Errorf("bar50=%q", got)
	}
}

func TestSanitizeLabel(t *testing.T) {
	if got := sanitizeLabel("My Volume: 1", 11); got != "My Volume_" {
		t.Errorf("got %q", got)
	}
	if got := sanitizeLabel("averyverylonglabelname", 11); got != "averyverylo" {
		t.Errorf("got %q", got)
	}
	if got := sanitizeLabel("  ", 11); got != "" {
		t.Errorf("got %q want empty", got)
	}
}

func TestDOSDateTimeRoundTrip(t *testing.T) {
	tm := time.Date(2024, 5, 4, 3, 2, 4, 0, time.UTC)
	d, tt := dosDateTime(tm)
	back := dosToTime(d, tt)
	if !back.Equal(tm) {
		t.Errorf("roundtrip got %v want %v", back, tm)
	}
	// Pre-1980 clamps.
	d2, _ := dosDateTime(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC))
	if got := dosToTime(d2, 0).Year(); got != 1980 {
		t.Errorf("clamp year=%d want 1980", got)
	}
}

func TestDetectWindowsAndESPSelection(t *testing.T) {
	mk := func(p string, isDir bool) SourceFile {
		return SourceFile{Path: p, IsDir: isDir, Size: 100}
	}
	files := []SourceFile{
		mk("efi", true), mk("efi/boot", true), mk("efi/boot/bootx64.efi", false),
		mk("efi/microsoft/boot", true), mk("efi/microsoft/boot/bcd", false),
		mk("boot", true), mk("boot/bcd", false),
		mk("sources", true), mk("sources/boot.wim", false), mk("sources/boot.sdi", false),
		mk("sources/install.wim", false), mk("sources/other.txt", false),
		mk("bootmgr.efi", false), mk("setup.exe", false),
	}
	w := detectWindows(files)
	if !w.IsWindows {
		t.Fatalf("not detected as windows: %+v", w)
	}
	if w.InstallImage != "sources/install.wim" {
		t.Errorf("install image=%q", w.InstallImage)
	}
	esp := espFilesForWindows(files)
	espPaths := map[string]bool{}
	for _, f := range esp {
		espPaths[strings.ToLower(f.Path)] = true
	}
	for _, want := range []string{"efi/boot/bootx64.efi", "sources/boot.wim", "bootmgr.efi", "boot/bcd", "efi/microsoft/boot/bcd", "sources/boot.sdi"} {
		if !espPaths[want] {
			t.Errorf("ESP missing %s (have %v)", want, espPaths)
		}
	}
	for _, notWant := range []string{"sources/install.wim", "setup.exe"} {
		if espPaths[notWant] {
			t.Errorf("ESP should not contain %s", notWant)
		}
	}
	// Non-windows list.
	w2 := detectWindows([]SourceFile{mk("README.TXT", false)})
	if w2.IsWindows {
		t.Errorf("false positive windows detection")
	}
}

func TestIsPartitionOfDevice(t *testing.T) {
	cases := []struct {
		dev, src string
		want     bool
	}{
		{"/dev/sdb", "/dev/sdb", true},
		{"/dev/sdb", "/dev/sdb1", true},
		{"/dev/sdb", "/dev/sdb2", true},
		{"/dev/nvme0n1", "/dev/nvme0n1p2", true},
		{"/dev/sdb", "/dev/sda1", false},
		{"/dev/sdb", "/dev/sdbx", false},
		{"/dev/sda", "/dev/sdaa1", false},
	}
	for _, c := range cases {
		if got := isPartitionOfDevice(c.dev, c.src); got != c.want {
			t.Errorf("isPartitionOfDevice(%q,%q)=%v want %v", c.dev, c.src, got, c.want)
		}
	}
}

func TestNormalizeSlashPath(t *testing.T) {
	if got := normalizeSlashPath("/a/b/../c.txt"); got != "a/c.txt" {
		t.Errorf("got %q", got)
	}
	if got := normalizeSlashPath(`a\b\c`); got != "a/b/c" {
		t.Errorf("got %q", got)
	}
}
