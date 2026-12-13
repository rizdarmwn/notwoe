package notwoe

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"testing"
)

// TestRealFixtures is gated on NOTWOE_TEST_FIXTURES=<dir with *.iso files>.
// It diagnoses backend selection against independently produced images.
func TestRealFixtures(t *testing.T) {
	dir := os.Getenv("NOTWOE_TEST_FIXTURES")
	if dir == "" {
		t.Skip("set NOTWOE_TEST_FIXTURES to a directory of fixture ISOs")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := dir + "/" + e.Name()
		f, err := os.Open(path)
		if err != nil {
			t.Logf("%s: open: %v", e.Name(), err)
			continue
		}
		ub, uerr := tryUDF(f)
		t.Logf("%s: tryUDF err=%v backend=%v", e.Name(), uerr, ub != nil)
		if ub != nil {
			if ub.rootFound {
				fe, ferr := ub.readFileEntry(ub.rootICB)
				t.Logf("  udf root icb=%+v fe=%+v err=%v", ub.rootICB, fe, ferr)
				if fe != nil {
					data, _ := ub.readSegmentRange(fe.segments, 0, 512)
					t.Logf("  udf root dir first bytes hex=%x", data[:min(len(data), 64)])
				}
			}
			files, lerr := ub.listFiles()
			t.Logf("  udf listFiles err=%v n=%d", lerr, len(files))
			for _, sf := range files {
				t.Logf("    udf: %s (%d dir=%v)", sf.Path, sf.Size, sf.IsDir)
			}
		}
		ib, ierr := tryISO(f)
		t.Logf("%s: tryISO err=%v joliet=%v rr=%v vol=%q", e.Name(), ierr, ib != nil && ib.joliet, ib != nil && ib.rockRidge, func() string {
			if ib == nil {
				return ""
			}
			return ib.info.VolumeID
		}())
		if ib != nil {
			files, lerr := ib.listFiles()
			t.Logf("  iso listFiles err=%v n=%d", lerr, len(files))
		}
		f.Close()
		src, err := OpenSource(path)
		if err != nil {
			t.Logf("%s: OpenSource err=%v", e.Name(), err)
			continue
		}
		t.Logf("%s: OpenSource format=%q usedUDF=%v hasUDF=%v files=%d", e.Name(), src.info.Format, src.info.UsedUDF, src.info.HasUDF, len(src.Files()))
		for _, sf := range src.Files() {
			t.Logf("    final: %s (%d dir=%v)", sf.Path, sf.Size, sf.IsDir)
			if !sf.IsDir {
				rc, err := src.Open(sf)
				if err != nil {
					t.Logf("      open err=%v", err)
					continue
				}
				h := sha256.New()
				n, _ := io.Copy(h, rc)
				rc.Close()
				t.Logf("      sha256=%s bytes=%d", hex.EncodeToString(h.Sum(nil)), n)
			}
		}
		src.Close()
	}
}
