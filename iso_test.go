package notwoe

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"github.com/rizdarmwn/notwoe/internal/testimage"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempImage(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func hashSourceFile(t *testing.T, src *Source, sf SourceFile) string {
	t.Helper()
	rc, err := src.Open(sf)
	if err != nil {
		t.Fatalf("open %s: %v", sf.Path, err)
	}
	defer rc.Close()
	h := sha256.New()
	if _, err := io.Copy(h, rc); err != nil {
		t.Fatalf("read %s: %v", sf.Path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestISO9660Primary(t *testing.T) {
	big := bytes.Repeat([]byte("ABCD"), 3000) // 12000 bytes, multi-extent below
	files := []testimage.File{
		{Path: "HELLO.TXT", Data: []byte("hello iso\n")},
		{Path: "SUBDIR/NESTED.TXT", Data: []byte("nested!")},
		{Path: "SUBDIR/BIG.BIN", Chunks: [][]byte{big[:5000], big[5000:]}},
		{Path: "EMPTY.TXT", Data: []byte{}},
	}
	img := testimage.Build(files, "TESTVOL", false, false)
	p := writeTempImage(t, "test.iso", img)
	src, err := OpenSource(p)
	if err != nil {
		t.Fatalf("OpenSource: %v", err)
	}
	defer src.Close()
	if src.info.VolumeID != "TESTVOL" {
		t.Errorf("VolumeID=%q want TESTVOL", src.info.VolumeID)
	}
	if src.info.HasJoliet || src.info.HasUDF {
		t.Errorf("unexpected joliet/udf flags: %+v", src.info)
	}
	byPath := map[string]SourceFile{}
	for _, f := range src.Files() {
		byPath[strings.ToLower(f.Path)] = f
	}
	for _, want := range []string{"hello.txt", "subdir/nested.txt", "subdir/big.bin", "empty.txt"} {
		if _, ok := byPath[want]; !ok {
			t.Errorf("missing file %s (have %v)", want, byPath)
		}
	}
	if got := hashSourceFile(t, src, byPath["hello.txt"]); got != shaHex([]byte("hello iso\n")) {
		t.Errorf("hello hash mismatch %s", got)
	}
	if got := hashSourceFile(t, src, byPath["subdir/big.bin"]); got != shaHex(big) {
		t.Errorf("multi-extent big.bin hash mismatch %s want %s", got, shaHex(big))
	}
	if byPath["subdir/big.bin"].Size != int64(len(big)) {
		t.Errorf("big.bin size=%d want %d", byPath["subdir/big.bin"].Size, len(big))
	}
}

func TestISO9660JolietNames(t *testing.T) {
	files := []testimage.File{
		{Path: "long file name.txt", Data: []byte("spaces")},
		{Path: "MiXeD CaSe Dir/Inner File.bin", Data: []byte{1, 2, 3}},
	}
	img := testimage.Build(files, "JOLVOL", true, false)
	p := writeTempImage(t, "joliet.iso", img)
	src, err := OpenSource(p)
	if err != nil {
		t.Fatalf("OpenSource: %v", err)
	}
	defer src.Close()
	if !src.info.HasJoliet {
		t.Fatalf("HasJoliet=false")
	}
	var names []string
	for _, f := range src.Files() {
		names = append(names, f.Path)
	}
	want := map[string]bool{"long file name.txt": true, "MiXeD CaSe Dir/Inner File.bin": true}
	for _, n := range names {
		delete(want, n)
	}
	if len(want) != 0 {
		t.Errorf("missing joliet names %v (all: %v)", want, names)
	}
}

func TestISO9660ElTorito(t *testing.T) {
	files := []testimage.File{
		{Path: "efi/boot/bootx64.efi", Data: bytes.Repeat([]byte{0xAA}, 8192)},
	}
	img := testimage.Build(files, "ELTOR", false, true)
	p := writeTempImage(t, "elt.iso", img)
	src, err := OpenSource(p)
	if err != nil {
		t.Fatalf("OpenSource: %v", err)
	}
	defer src.Close()
	et := src.info.ElTorito
	if et == nil {
		t.Fatalf("ElTorito info missing")
	}
	if len(et.Entries) < 2 {
		t.Fatalf("expected >=2 boot entries, got %+v", et.Entries)
	}
	foundDefault := false
	for _, e := range et.Entries {
		if e.IsDefault && e.Bootable {
			foundDefault = true
			if e.LoadLBA == 0 {
				t.Errorf("default entry LoadLBA=0")
			}
		}
	}
	if !foundDefault {
		t.Errorf("no bootable default El Torito entry in %+v", et.Entries)
	}
}

func TestISO9660MalformedNoPanic(t *testing.T) {
	valid := testimage.Build([]testimage.File{{Path: "A.TXT", Data: []byte("x")}}, "BADVOL", true, true)

	cases := map[string][]byte{
		"empty":     {},
		"tiny":      valid[:100],
		"truncated": valid[:len(valid)/2],
		"bad-signature": func() []byte {
			b := append([]byte(nil), valid...)
			b[16*2048+1] = 'X'
			return b
		}(),
	}
	for name, data := range cases {
		p := writeTempImage(t, name+".iso", data)
		src, err := OpenSource(p)
		if err == nil {
			src.Close()
			t.Errorf("%s: expected error, got success", name)
		}
	}

	// Random mutations must never panic (errors are acceptable).
	rng := rand.New(rand.NewSource(42))
	for range 300 {
		b := append([]byte(nil), valid...)
		for range 12 {
			b[rng.Intn(len(b))] = byte(rng.Intn(256))
		}
		p := writeTempImage(t, "fuzz.iso", b)
		src, err := OpenSource(p)
		if err != nil {
			continue
		}
		for _, f := range src.Files() {
			if f.IsDir {
				continue
			}
			rc, err := src.Open(f)
			if err == nil {
				// Read errors on mutated images are acceptable; panics are not.
				if _, cerr := io.Copy(io.Discard, rc); cerr != nil {
					t.Logf("fuzz: reading %s: %v (acceptable)", f.Path, cerr)
				}
				rc.Close()
			}
		}
		src.Close()
	}
}

func TestOpenSourceRejectsTextFile(t *testing.T) {
	p := writeTempImage(t, "notiso.iso", []byte(strings.Repeat("not an iso ", 10000)))
	if _, err := OpenSource(p); err == nil {
		t.Fatalf("expected error for text file")
	}
}
