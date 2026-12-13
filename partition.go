package notwoe

// GPT and MBR partition table writers/readers (512-byte sectors), stdlib only.

import (
	"fmt"
	"hash/crc32"
	"io"
	"unicode/utf16"
)

const (
	gptNumEntries   = 128
	gptEntrySize    = 128
	gptHeaderSize   = 92
	sectorSizeBytes = 512
)

type PartitionSpec struct {
	Number      int // GPT entry index (1-based) / MBR slot (1-4)
	Name        string
	TypeGUID    GUID
	UniqueGUID  GUID
	TypeByte    byte // MBR type
	Bootable    bool
	StartSector uint64
	SectorCount uint64
	Attributes  uint64
}

func (p PartitionSpec) endSector() uint64 { // inclusive
	if p.SectorCount == 0 {
		return p.StartSector
	}
	return p.StartSector + p.SectorCount - 1
}

func validatePartitions(parts []PartitionSpec, totalSectors uint64) error {
	if len(parts) == 0 {
		return fmt.Errorf("no partitions")
	}
	sorted := make([]PartitionSpec, len(parts))
	copy(sorted, parts)
	for i := range len(sorted) {
		for j := i + 1; j < len(sorted); j++ {
			if sorted[j].StartSector < sorted[i].StartSector {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}
	for i, p := range sorted {
		if p.SectorCount == 0 {
			return fmt.Errorf("partition %d: zero size", p.Number)
		}
		if p.StartSector == 0 {
			return fmt.Errorf("partition %d: starts at sector 0", p.Number)
		}
		if totalSectors > 0 && p.endSector() >= totalSectors {
			return fmt.Errorf("partition %d: ends at sector %d beyond device (%d sectors)", p.Number, p.endSector(), totalSectors)
		}
		if i > 0 && p.StartSector <= sorted[i-1].endSector() {
			return fmt.Errorf("partitions %d and %d overlap", sorted[i-1].Number, p.Number)
		}
	}
	return nil
}

func writeSectors(w io.WriterAt, startSector uint64, data []byte) error {
	_, err := w.WriteAt(data, int64(startSector*sectorSizeBytes))
	return err
}

func readSectors(r io.ReaderAt, startSector uint64, n int) ([]byte, error) {
	buf := make([]byte, n*sectorSizeBytes)
	_, err := r.ReadAt(buf, int64(startSector*sectorSizeBytes))
	if err != nil {
		return nil, err
	}
	return buf, nil
}

// writeGPT writes a protective MBR, primary header+entries at LBA1..33 and
// backup entries+header at the end of the disk.
func writeGPT(w io.WriterAt, totalSectors uint64, diskGUID GUID, parts []PartitionSpec) error {
	if totalSectors < 34+33 {
		return fmt.Errorf("disk too small for GPT (%d sectors)", totalSectors)
	}
	if err := validatePartitions(parts, totalSectors); err != nil {
		return err
	}
	if len(parts) > gptNumEntries {
		return fmt.Errorf("too many GPT partitions (%d)", len(parts))
	}

	// --- protective MBR ---
	mbr := make([]byte, 512)
	off := 0x1BE
	mbr[off] = 0x00
	mbr[off+1], mbr[off+2], mbr[off+3] = 0x00, 0x02, 0x00 // CHS start (dummy)
	mbr[off+4] = 0xEE                                     // protective type
	mbr[off+5], mbr[off+6], mbr[off+7] = 0xFF, 0xFF, 0xFF
	put32le(mbr, off+8, 1)
	sz := min(totalSectors-1, uint64(0xFFFFFFFF))
	put32le(mbr, off+12, uint32(sz))
	mbr[510], mbr[511] = 0x55, 0xAA
	if err := writeSectors(w, 0, mbr); err != nil {
		return fmt.Errorf("writing protective MBR: %w", err)
	}

	// --- partition entries array (primary and backup are identical) ---
	entryBytes := gptNumEntries * gptEntrySize
	entries := make([]byte, entryBytes)
	for _, p := range parts {
		if p.Number < 1 || p.Number > gptNumEntries {
			return fmt.Errorf("GPT partition number %d out of range", p.Number)
		}
		base := (p.Number - 1) * gptEntrySize
		copy(entries[base:base+16], p.TypeGUID[:])
		copy(entries[base+16:base+32], p.UniqueGUID[:])
		put64le(entries, base+32, p.StartSector)
		put64le(entries, base+40, p.endSector())
		put64le(entries, base+48, p.Attributes)
		name := utf16.Encode([]rune(p.Name))
		if len(name) > 36 {
			name = name[:36]
		}
		for i, u := range name {
			put16le(entries, base+56+i*2, u)
		}
	}
	entriesCRC := crc32.ChecksumIEEE(entries)

	header := func(myLBA, altLBA, entriesLBA uint64) []byte {
		h := make([]byte, 512)
		copy(h[0:8], "EFI PART")
		put32le(h, 8, 0x00010000) // revision 1.0
		put32le(h, 12, gptHeaderSize)
		// CRC at 16 filled in below.
		put64le(h, 24, myLBA)
		put64le(h, 32, altLBA)
		put64le(h, 40, 34)
		put64le(h, 48, totalSectors-34)
		copy(h[56:72], diskGUID[:])
		put64le(h, 72, entriesLBA)
		put32le(h, 80, gptNumEntries)
		put32le(h, 84, gptEntrySize)
		put32le(h, 88, entriesCRC)
		crc := crc32.ChecksumIEEE(h[:gptHeaderSize])
		put32le(h, 16, crc)
		return h
	}

	backupEntriesLBA := totalSectors - 33
	if err := writeSectors(w, 2, entries); err != nil {
		return fmt.Errorf("writing GPT entries: %w", err)
	}
	if err := writeSectors(w, 1, header(1, totalSectors-1, 2)); err != nil {
		return fmt.Errorf("writing GPT header: %w", err)
	}
	if err := writeSectors(w, backupEntriesLBA, entries); err != nil {
		return fmt.Errorf("writing backup GPT entries: %w", err)
	}
	if err := writeSectors(w, totalSectors-1, header(totalSectors-1, 1, backupEntriesLBA)); err != nil {
		return fmt.Errorf("writing backup GPT header: %w", err)
	}
	return nil
}

// ReadGPT parses the primary GPT. It validates header and entries CRCs.
func ReadGPT(r io.ReaderAt, totalSectors uint64) ([]PartitionSpec, GUID, error) {
	var zero GUID
	hdr, err := readSectors(r, 1, 1)
	if err != nil {
		return nil, zero, fmt.Errorf("reading GPT header: %w", err)
	}
	if string(hdr[0:8]) != "EFI PART" {
		// Try backup header.
		if totalSectors >= 34 {
			bh, berr := readSectors(r, totalSectors-1, 1)
			if berr == nil && string(bh[0:8]) == "EFI PART" {
				hdr = bh
			} else {
				return nil, zero, fmt.Errorf("no GPT header found")
			}
		} else {
			return nil, zero, fmt.Errorf("no GPT header found")
		}
	}
	hdrSize := int(u32le(hdr, 12))
	if hdrSize < 92 || hdrSize > 512 {
		return nil, zero, fmt.Errorf("invalid GPT header size %d", hdrSize)
	}
	storedCRC := u32le(hdr, 16)
	tmp := make([]byte, hdrSize)
	copy(tmp, hdr[:hdrSize])
	put32le(tmp, 16, 0)
	if crc32.ChecksumIEEE(tmp) != storedCRC {
		return nil, zero, fmt.Errorf("GPT header CRC mismatch")
	}
	entriesLBA := u64le(hdr, 72)
	numEntries := int(u32le(hdr, 80))
	entrySize := int(u32le(hdr, 84))
	entriesCRC := u32le(hdr, 88)
	if numEntries <= 0 || entrySize < 128 || numEntries > 1024 {
		return nil, zero, fmt.Errorf("invalid GPT entry parameters num=%d size=%d", numEntries, entrySize)
	}
	total := numEntries * entrySize
	raw := make([]byte, total)
	if _, err := r.ReadAt(raw, int64(entriesLBA*512)); err != nil {
		return nil, zero, fmt.Errorf("reading GPT entries: %w", err)
	}
	if crc32.ChecksumIEEE(raw) != entriesCRC {
		return nil, zero, fmt.Errorf("GPT entries CRC mismatch")
	}
	var diskGUID GUID
	copy(diskGUID[:], hdr[56:72])
	var parts []PartitionSpec
	for i := range numEntries {
		base := i * entrySize
		var p PartitionSpec
		copy(p.TypeGUID[:], raw[base:base+16])
		if p.TypeGUID == zero {
			continue
		}
		copy(p.UniqueGUID[:], raw[base+16:base+32])
		p.Number = i + 1
		p.StartSector = u64le(raw, base+32)
		last := u64le(raw, base+40)
		if last >= p.StartSector {
			p.SectorCount = last - p.StartSector + 1
		}
		p.Attributes = u64le(raw, base+48)
		nameUnits := make([]uint16, 36)
		for j := range 36 {
			nameUnits[j] = u16le(raw, base+56+j*2)
		}
		end := 0
		for end < 36 && nameUnits[end] != 0 {
			end++
		}
		p.Name = string(utf16.Decode(nameUnits[:end]))
		parts = append(parts, p)
	}
	return parts, diskGUID, nil
}

// writeMBR writes up to 4 MBR partitions (type bytes, boot flag). Disks over
// 2TiB cannot be represented; callers must check.
func writeMBR(w io.WriterAt, parts []PartitionSpec, diskSignature uint32) error {
	return writeMBRWithCode(w, parts, diskSignature, nil)
}

// writeMBRWithCode is writeMBR with optional boot code in the first 440
// bytes (before the disk signature at offset 440).
func writeMBRWithCode(w io.WriterAt, parts []PartitionSpec, diskSignature uint32, bootCode []byte) error {
	if len(bootCode) > 440 {
		return fmt.Errorf("MBR boot code too large (%d bytes, max 440)", len(bootCode))
	}
	if len(parts) > 4 {
		return fmt.Errorf("MBR supports at most 4 partitions, got %d", len(parts))
	}
	if err := validatePartitions(parts, 0); err != nil {
		return err
	}
	mbr := make([]byte, 512)
	copy(mbr, bootCode)
	if diskSignature != 0 {
		put32le(mbr, 0x1B8, diskSignature)
		mbr[0x1BC] = 0x00
	}
	for _, p := range parts {
		if p.Number < 1 || p.Number > 4 {
			return fmt.Errorf("MBR partition number %d out of range", p.Number)
		}
		if p.SectorCount > 0xFFFFFFFF || p.StartSector > 0xFFFFFFFF {
			return fmt.Errorf("MBR partition %d exceeds 2TiB limit", p.Number)
		}
		off := 0x1BE + (p.Number-1)*16
		if p.Bootable {
			mbr[off] = 0x80
		}
		mbr[off+1], mbr[off+2], mbr[off+3] = 0x00, 0x02, 0x00
		mbr[off+4] = p.TypeByte
		mbr[off+5], mbr[off+6], mbr[off+7] = 0xFE, 0xFF, 0xFF
		put32le(mbr, off+8, uint32(p.StartSector))
		put32le(mbr, off+12, uint32(p.SectorCount))
	}
	mbr[510], mbr[511] = 0x55, 0xAA
	if err := writeSectors(w, 0, mbr); err != nil {
		return fmt.Errorf("writing MBR: %w", err)
	}
	return nil
}

func ReadMBR(r io.ReaderAt) ([]PartitionSpec, error) {
	mbr, err := readSectors(r, 0, 1)
	if err != nil {
		return nil, err
	}
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return nil, fmt.Errorf("no MBR signature")
	}
	// Refuse to mistake a GPT protective MBR for a plain MBR table.
	if mbr[0x1BE+4] == 0xEE {
		return nil, fmt.Errorf("protective MBR (GPT disk)")
	}
	var parts []PartitionSpec
	for i := range 4 {
		off := 0x1BE + i*16
		typ := mbr[off+4]
		count := u32le(mbr, off+12)
		if typ == 0 || count == 0 {
			continue
		}
		parts = append(parts, PartitionSpec{
			Number:      i + 1,
			TypeByte:    typ,
			Bootable:    mbr[off] == 0x80,
			StartSector: uint64(u32le(mbr, off+8)),
			SectorCount: uint64(count),
		})
	}
	return parts, nil
}
