package notwoe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rizdarmwn/notwoe/internal/testimage"
)

func TestPreferISOOverUDF(t *testing.T) {
	win := []SourceFile{
		{Path: "sources/install.wim"},
		{Path: "efi/boot/bootx64.efi"},
	}
	partial := []SourceFile{
		{Path: "efi/boot/bootx64.efi"},
		{Path: "bootmgr.efi"},
	}
	plain := []SourceFile{{Path: "readme.txt"}}

	cases := []struct {
		name string
		udf  []SourceFile
		iso  []SourceFile
		want bool
	}{
		{"iso detects windows, udf partial", partial, win, true},
		{"udf detects windows", win, partial, false},
		{"both detect windows", win, win, false},
		{"neither detects windows", plain, plain, false},
		{"udf empty", nil, win, true},
		{"udf empty, iso plain", nil, plain, true},
	}
	for _, c := range cases {
		if got := preferISOOverUDF(c.udf, c.iso); got != c.want {
			t.Errorf("%s: preferISOOverUDF=%v want %v", c.name, got, c.want)
		}
	}
}

func TestSuggestedSizesWindows(t *testing.T) {
	img := testimage.Build([]testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: []byte("EFI")},
		{Path: "sources/boot.wim", Data: []byte("BOOTWIM")},
		{Path: "sources/install.wim", Data: []byte("INSTALLWIM")},
	}, "SUGGESTVOL", true, false)
	p := writeTempImage(t, "suggest.iso", img)
	src, err := OpenSource(p)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	esp, dev, err := SuggestedSizes(src)
	if err != nil {
		t.Fatalf("SuggestedSizes: %v", err)
	}
	// Small contents: ESP floors at 256 MiB, device rounds up to 1 GiB.
	if esp != 256<<20 {
		t.Errorf("esp=%d want %d (256MiB floor)", esp, int64(256<<20))
	}
	if dev != 1<<30 {
		t.Errorf("device=%d want %d (1GiB round-up)", dev, int64(1<<30))
	}
}

// TestCorruptUDFInstallFallsBackToISO is gated on
// NOTWOE_TEST_WINBIG_UDF=<path to a UDF+ISO bridge image containing
// sources/install.wim>. It corrupts the install.wim FileEntry so the UDF
// walk fails, and checks OpenSource falls back to the ISO listing (which
// still detects Windows) instead of returning a partial UDF listing
// without the install image — the failure mode that made Auto pick DD.
func TestCorruptUDFInstallFallsBackToISO(t *testing.T) {
	path := os.Getenv("NOTWOE_TEST_WINBIG_UDF")
	if path == "" {
		t.Skip("set NOTWOE_TEST_WINBIG_UDF to a bridge ISO with sources/install.wim")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	udfb, err := tryUDF(f)
	if err != nil {
		f.Close()
		t.Fatalf("tryUDF: %v", err)
	}
	files, err := udfb.listFiles()
	if err != nil {
		f.Close()
		t.Fatalf("listFiles: %v", err)
	}
	var icb lbAddr
	found := false
	for _, sf := range files {
		if strings.EqualFold(sf.Path, "sources/install.wim") {
			icb = sf.ref.(lbAddr)
			found = true
			break
		}
	}
	part := udfb.partByRef[icb.ref]
	absLBA := int64(part.start+icb.block) * 2048
	f.Close()
	if !found {
		t.Fatalf("install.wim not in UDF listing")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[absLBA] ^= 0xFF // break the FileEntry tag
	copyPath := filepath.Join(t.TempDir(), "corrupt-udf.iso")
	if err := os.WriteFile(copyPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	src, err := OpenSource(copyPath)
	if err != nil {
		t.Fatalf("OpenSource after UDF corruption: %v", err)
	}
	defer src.Close()
	if src.Info().UsedUDF {
		t.Errorf("expected ISO fallback, but UDF backend was used")
	}
	if !src.Info().Windows.IsWindows {
		t.Errorf("Windows media not detected after UDF fallback: %+v", src.Info().Windows)
	}
}
