package notwoe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGUIDRoundTrip(t *testing.T) {
	for _, s := range []string{
		"C12A7328-F81F-11D2-BA4B-00A0C93EC93B",
		"EBD0A0A2-B9E5-4433-87C0-68B6B6B673A6",
		"00112233-4455-6677-8899-AABBCCDDEEFF",
	} {
		g, err := parseGUID(s)
		if err != nil {
			t.Fatalf("parseGUID(%s): %v", s, err)
		}
		if g.String() != s {
			t.Errorf("roundtrip: got %s want %s", g.String(), s)
		}
	}
	for _, bad := range []string{"", "xyz", "C12A7328-F81F-11D2-BA4B", "ZZZZZZZZ-F81F-11D2-BA4B-00A0C93EC93B"} {
		if _, err := parseGUID(bad); err == nil {
			t.Errorf("parseGUID(%q) unexpectedly succeeded", bad)
		}
	}
	// The ESP constant must keep its canonical string form (firmware checks this).
	if guidESPSys.String() != "C12A7328-F81F-11D2-BA4B-00A0C93EC93B" {
		t.Errorf("ESP GUID = %s", guidESPSys.String())
	}
	if guidBasicData.String() != "EBD0A0A2-B9E5-4433-87C0-68B6B6B673A6" {
		t.Errorf("basic data GUID = %s", guidBasicData.String())
	}
}

func tempDiskFile(t *testing.T, sectors int64) (*os.File, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "disk.img")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := f.Truncate(sectors * 512); err != nil {
		t.Fatal(err)
	}
	return f, p
}

func TestGPTRoundTrip(t *testing.T) {
	const total = uint64(2048 * 500)
	f, _ := tempDiskFile(t, int64(total))
	u1 := randomGUID()
	u2 := randomGUID()
	diskGUID := randomGUID()
	parts := []PartitionSpec{
		{Number: 1, Name: "EFI System", TypeGUID: guidESPSys, UniqueGUID: u1, StartSector: 2048, SectorCount: 2048 * 100},
		{Number: 2, Name: "Data Vol", TypeGUID: guidBasicData, UniqueGUID: u2, StartSector: 2048 * 200, SectorCount: 2048 * 200},
	}
	if err := writeGPT(f, total, diskGUID, parts); err != nil {
		t.Fatalf("writeGPT: %v", err)
	}
	// Protective MBR at sector 0.
	mbr, err := readSectors(f, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if mbr[0x1BE+4] != 0xEE {
		t.Errorf("protective MBR type = %02x want EE", mbr[0x1BE+4])
	}
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		t.Errorf("protective MBR signature missing")
	}
	got, dg, err := ReadGPT(f, total)
	if err != nil {
		t.Fatalf("ReadGPT: %v", err)
	}
	if dg != diskGUID {
		t.Errorf("disk GUID mismatch %s vs %s", dg.String(), diskGUID.String())
	}
	if len(got) != 2 {
		t.Fatalf("got %d partitions want 2", len(got))
	}
	if got[0].TypeGUID != guidESPSys || got[0].Name != "EFI System" || got[0].StartSector != 2048 || got[0].SectorCount != 2048*100 {
		t.Errorf("partition1 mismatch: %+v", got[0])
	}
	if got[1].TypeGUID != guidBasicData || got[1].UniqueGUID != u2 {
		t.Errorf("partition2 mismatch: %+v", got[1])
	}
	// CRC corruption must be detected.
	bad := make([]byte, 512)
	if _, err := f.ReadAt(bad, 512); err != nil {
		t.Fatal(err)
	}
	bad[50] ^= 0xFF // inside the 92-byte GPT header (covered by its CRC)
	if _, err := f.WriteAt(bad[50:51], 512+50); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadGPT(f, total); err == nil {
		t.Errorf("expected CRC error after corrupting GPT header")
	}
}

func TestMBRRoundTrip(t *testing.T) {
	f, _ := tempDiskFile(t, 2048*200)
	parts := []PartitionSpec{
		{Number: 1, Name: "ESP", TypeByte: 0xEF, Bootable: true, StartSector: 2048, SectorCount: 2048 * 50},
		{Number: 2, Name: "DATA", TypeByte: 0x07, StartSector: 2048 * 100, SectorCount: 2048 * 50},
	}
	if err := writeMBR(f, parts, 0xDEADBEEF); err != nil {
		t.Fatalf("writeMBR: %v", err)
	}
	got, err := ReadMBR(f)
	if err != nil {
		t.Fatalf("ReadMBR: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d partitions", len(got))
	}
	if !got[0].Bootable || got[0].TypeByte != 0xEF {
		t.Errorf("p1 mismatch %+v", got[0])
	}
	if got[1].TypeByte != 0x07 || got[1].StartSector != 2048*100 {
		t.Errorf("p2 mismatch %+v", got[1])
	}
	// GPT protective detection.
	const total = uint64(2048 * 200)
	if err := writeGPT(f, total, randomGUID(), []PartitionSpec{
		{Number: 1, Name: "EFI System", TypeGUID: guidESPSys, UniqueGUID: randomGUID(), StartSector: 2048, SectorCount: 2048},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMBR(f); err == nil {
		t.Errorf("ReadMBR should reject protective MBR")
	}
}

func TestValidatePartitions(t *testing.T) {
	overlap := []PartitionSpec{
		{Number: 1, StartSector: 100, SectorCount: 100},
		{Number: 2, StartSector: 150, SectorCount: 100},
	}
	if err := validatePartitions(overlap, 100000); err == nil {
		t.Errorf("overlap not detected")
	}
	beyond := []PartitionSpec{{Number: 1, StartSector: 99990, SectorCount: 100}}
	if err := validatePartitions(beyond, 100000); err == nil {
		t.Errorf("out-of-range not detected")
	}
	ok := []PartitionSpec{{Number: 1, StartSector: 100, SectorCount: 100}}
	if err := validatePartitions(ok, 100000); err != nil {
		t.Errorf("valid partition rejected: %v", err)
	}
}
