package testimage

// Package testimage builds synthetic ISO9660 (+Joliet, El Torito) images
// for tests. It follows the ECMA-119 directory record layout (fixed part
// 33 bytes, identifier at byte 33, pad when the identifier length is even)
// so readers are exercised against the spec layout.

import (
	"bytes"
	"encoding/binary"
	"sort"
	"strings"
	"unicode/utf16"
)

type extent struct {
	lba    uint32
	length int64
}

func u16le(b []byte, off int) uint16 {
	return uint16(b[off]) | uint16(b[off+1])<<8
}

func utf16UnitsOf(s string) []uint16 {
	return utf16.Encode([]rune(s))
}

func put16le(b []byte, off int, v uint16) {
	b[off] = byte(v)
	b[off+1] = byte(v >> 8)
}

func put32le(b []byte, off int, v uint32) {
	b[off] = byte(v)
	b[off+1] = byte(v >> 8)
	b[off+2] = byte(v >> 16)
	b[off+3] = byte(v >> 24)
}

// File is one file (or explicit directory) in a synthetic image.
type File struct {
	Path   string // e.g. "sources/install.wim"
	Data   []byte
	IsDir  bool
	Chunks [][]byte // if set, file data is split into these extents (multi-extent)
}

type node struct {
	name     string
	isDir    bool
	data     []byte
	chunks   [][]byte
	children []*node
	// allocated extents (file data, shared between trees)
	extents []extent
	// per-tree directory extents
	priLBA  uint32
	priSize int64
	jolLBA  uint32
	jolSize int64
}

func (n *node) findChild(name string) *node {
	for _, c := range n.children {
		if strings.EqualFold(c.name, name) {
			return c
		}
	}
	return nil
}

// Build constructs a synthetic ISO9660 image with optional Joliet tree
// and El Torito boot catalog. File paths use slashes ("sources/install.wim").
func Build(files []File, volID string, joliet, eltorito bool) []byte {
	root := &node{name: "", isDir: true}
	var fileNodes []*node
	for _, f := range files {
		parts := strings.Split(strings.Trim(f.Path, "/"), "/")
		cur := root
		for i, p := range parts {
			isLast := i == len(parts)-1
			child := cur.findChild(p)
			if child == nil {
				child = &node{name: p, isDir: !isLast || f.IsDir}
				cur.children = append(cur.children, child)
			}
			if isLast {
				child.isDir = f.IsDir
				child.data = f.Data
				child.chunks = f.Chunks
				if !f.IsDir {
					fileNodes = append(fileNodes, child)
				}
			}
			cur = child
		}
	}
	sortDirChildren(root)

	// --- layout ---
	cursor := uint32(16)
	pvdSector := cursor
	cursor++
	var jolSector uint32
	if joliet {
		jolSector = cursor
		cursor++
	}
	var bootSector uint32
	if eltorito {
		bootSector = cursor
		cursor++
	}
	termSector := cursor
	cursor++
	pathTableL := cursor
	cursor++
	pathTableM := cursor
	cursor++
	var catalogSector uint32
	if eltorito {
		catalogSector = cursor
		cursor++
	}
	// file extents
	for _, fn := range fileNodes {
		chunks := fn.chunks
		if chunks == nil {
			chunks = [][]byte{fn.data}
		}
		for _, ch := range chunks {
			// A zero-length chunk needs no sectors: the formula advances
			// the cursor by zero and the extent stays at the cursor.
			fn.extents = append(fn.extents, extent{lba: cursor, length: int64(len(ch))})
			cursor += uint32((len(ch) + 2047) / 2048)
		}
	}
	// directory sizes first (depend only on names), then LBAs
	computeDirSizes(root, joliet)
	assignDirLBAs(root, &cursor, true)
	if joliet {
		assignDirLBAs(root, &cursor, false)
	}
	totalSectors := cursor

	img := bytes.NewBuffer(make([]byte, int(totalSectors)*2048))
	writeSector := func(sec uint32, data []byte) {
		b := img.Bytes()
		copy(b[int(sec)*2048:], data)
	}
	// file data
	for _, fn := range fileNodes {
		chunks := fn.chunks
		if chunks == nil {
			chunks = [][]byte{fn.data}
		}
		for i, ch := range chunks {
			writeSector(fn.extents[i].lba, ch)
		}
	}

	// path tables: minimal root-only table (reader does not use it)
	pt := make([]byte, 10)
	pt[0] = 1 // LEN_DI
	// extent of root (primary)
	put32le(pt, 2, root.priLBA)
	put16le(pt, 6, 1) // parent = root (index 1)
	pt[8] = 0x00      // identifier
	writeSector(pathTableL, pt)
	ptM := make([]byte, 10)
	ptM[0] = 1
	binary.BigEndian.PutUint32(ptM[2:6], root.priLBA)
	binary.BigEndian.PutUint16(ptM[6:8], 1)
	writeSector(pathTableM, ptM)

	writePVD := func(sec uint32, isJoliet bool) {
		buf := make([]byte, 2048)
		buf[0] = 1
		if isJoliet {
			buf[0] = 2
		}
		copy(buf[1:6], "CD001")
		buf[6] = 1
		copy(buf[8:40], "TESTSYS")
		if isJoliet {
			v := utf16BEBytes(volID)
			copy(buf[40:40+len(v)], v)
			esc := []byte{0x25, 0x2F, 0x43}
			copy(buf[88:91], esc)
		} else {
			copy(buf[40:72], volID)
		}
		// volume space size both endian at 80
		put32le(buf, 80, totalSectors)
		binary.BigEndian.PutUint32(buf[84:88], totalSectors)
		put16le(buf, 120, 1)
		binary.BigEndian.PutUint16(buf[122:124], 1)
		put16le(buf, 124, 1)
		put16le(buf, 128, 2048)
		binary.BigEndian.PutUint16(buf[130:132], 2048)
		put32le(buf, 132, 10)
		binary.BigEndian.PutUint32(buf[136:140], 10)
		put32le(buf, 140, pathTableL)
		put32le(buf, 144, 0)
		binary.BigEndian.PutUint32(buf[148:152], pathTableM)
		binary.BigEndian.PutUint32(buf[152:156], 0)
		rootLBA := root.priLBA
		rootSize := root.priSize
		if isJoliet {
			rootLBA = root.jolLBA
			rootSize = root.jolSize
		}
		rec := makeDirRecord(rootLBA, rootSize, true, false, []byte{0x00})
		copy(buf[156:156+len(rec)], rec)
		copy(buf[318:446], "TEST PUBLISHER")
		buf[881] = 1
		writeSector(sec, buf)
	}
	writePVD(pvdSector, false)
	if joliet {
		writePVD(jolSector, true)
	}
	if eltorito {
		buf := make([]byte, 2048)
		buf[0] = 0
		copy(buf[1:6], "CD001")
		buf[6] = 1
		copy(buf[7:40], "EL TORITO SPECIFICATION\x00\x00\x00\x00\x00\x00\x00\x00")
		put32le(buf, 0x47, catalogSector)
		writeSector(bootSector, buf)
		// boot catalog
		cat := make([]byte, 2048)
		cat[0] = 1
		cat[1] = 0xEF // UEFI platform validation entry
		copy(cat[8:32], "notwoe test catalog\x00\x00\x00\x00\x00")
		// checksum bytes 28-29 (two's complement so sum is 0) - reader ignores, set properly:
		put16le(cat, 28, 0)
		cat[30], cat[31] = 0x55, 0xAA
		var sum uint32
		for i := range 16 {
			sum += uint32(u16le(cat, i*2))
		}
		put16le(cat, 28, uint16(-int16(sum)))
		// default entry
		e := cat[32:64]
		e[0] = 0x88
		e[1] = 0 // no emulation
		put16le(e, 2, 0)
		e[4] = 0 // system type byte in default entry is reserved-ish; keep 0
		put16le(e, 6, 4)
		var bootLBA uint32
		if fn := findNode(root, "efi/boot/bootx64.efi"); fn != nil && len(fn.extents) > 0 {
			bootLBA = fn.extents[0].lba
		}
		put32le(e, 8, bootLBA)
		// section header: last (0x90), UEFI platform, 1 entry
		h := cat[64:96]
		h[0] = 0x90
		h[1] = 0xEF
		put16le(h, 2, 1)
		copy(h[4:32], "UEFI-DATA")
		sec := cat[96:128]
		sec[0] = 0x88
		sec[1] = 0
		put16le(sec, 6, 4)
		put32le(sec, 8, bootLBA)
		writeSector(catalogSector, cat)
	}
	term := make([]byte, 2048)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1
	writeSector(termSector, term)

	// directories (primary & joliet)
	var writeDirs func(n *node, jol bool, parentLBA uint32, parentSize int64)
	writeDirs = func(n *node, jol bool, parentLBA uint32, parentSize int64) {
		data := buildDirData(n, jol, parentLBA, parentSize)
		lba := n.priLBA
		sz := n.priSize
		if jol {
			lba = n.jolLBA
			sz = n.jolSize
		}
		writeSector(lba, data)
		for _, c := range n.children {
			if c.isDir {
				writeDirs(c, jol, lba, sz)
			}
		}
	}
	writeDirs(root, false, root.priLBA, root.priSize)
	if joliet {
		writeDirs(root, true, root.jolLBA, root.jolSize)
	}
	return img.Bytes()
}

func findNode(root *node, p string) *node {
	cur := root
	for part := range strings.SplitSeq(p, "/") {
		cur = cur.findChild(part)
		if cur == nil {
			return nil
		}
	}
	return cur
}

func sortDirChildren(n *node) {
	sort.Slice(n.children, func(i, j int) bool {
		return strings.ToLower(n.children[i].name) < strings.ToLower(n.children[j].name)
	})
	for _, c := range n.children {
		sortDirChildren(c)
	}
}

func isoIdent(name string, isDir bool, joliet bool) []byte {
	if joliet {
		s := name
		if !isDir {
			s += ";1"
		}
		return utf16BEBytes(s)
	}
	s := strings.ToUpper(name)
	if !isDir {
		s += ";1"
	}
	return []byte(s)
}

func utf16BEBytes(s string) []byte {
	var out []byte
	for _, u := range utf16UnitsOf(s) {
		out = append(out, byte(u>>8), byte(u))
	}
	return out
}

func makeDirRecord(lba uint32, size int64, isDir, multiNext bool, ident []byte) []byte {
	idLen := len(ident)
	total := 33 + idLen
	if idLen%2 == 0 {
		total++
	}
	rec := make([]byte, total)
	rec[0] = byte(total)
	put32le(rec, 2, lba)
	binary.BigEndian.PutUint32(rec[6:10], lba)
	put32le(rec, 10, uint32(size))
	binary.BigEndian.PutUint32(rec[14:18], uint32(size))
	// date 2024-01-02 03:04:05 tz=0
	rec[18] = 124
	rec[19] = 1
	rec[20] = 2
	rec[21] = 3
	rec[22] = 4
	rec[23] = 5
	rec[24] = 0
	if isDir {
		rec[25] |= 0x02
	}
	if multiNext {
		rec[25] |= 0x80
	}
	put16le(rec, 28, 1)
	binary.BigEndian.PutUint16(rec[30:32], 1)
	rec[32] = byte(idLen)
	copy(rec[33:33+idLen], ident)
	return rec
}

func dirDataSize(n *node, jol bool) int64 {
	var size int64
	// . and ..
	size += int64(len(makeDirRecord(0, 0, true, false, []byte{0x00})))
	size += int64(len(makeDirRecord(0, 0, true, false, []byte{0x01})))
	for _, c := range n.children {
		chunks := 1
		if !c.isDir && len(c.chunks) > 0 {
			chunks = len(c.chunks)
		}
		for i := 0; i < chunks; i++ {
			ident := isoIdent(c.name, c.isDir, jol)
			size += int64(len(makeDirRecord(0, 0, c.isDir, i < chunks-1, ident)))
		}
	}
	if size%2048 != 0 {
		size += 2048 - (size % 2048)
	}
	return size
}

func computeDirSizes(n *node, jolietPresent bool) {
	n.priSize = dirDataSize(n, false)
	if jolietPresent {
		n.jolSize = dirDataSize(n, true)
	}
	for _, c := range n.children {
		if c.isDir {
			computeDirSizes(c, jolietPresent)
		}
	}
}

func assignDirLBAs(n *node, cursor *uint32, primary bool) {
	sectors := uint32(0)
	if primary {
		n.priLBA = *cursor
		sectors = uint32((n.priSize + 2047) / 2048)
	} else {
		n.jolLBA = *cursor
		sectors = uint32((n.jolSize + 2047) / 2048)
	}
	*cursor += sectors
	if sectors == 0 {
		*cursor += 1
	}
	for _, c := range n.children {
		if c.isDir {
			assignDirLBAs(c, cursor, primary)
		}
	}
}

func buildDirData(n *node, jol bool, parentLBA uint32, parentSize int64) []byte {
	var buf bytes.Buffer
	selfLBA, selfSize := n.priLBA, n.priSize
	if jol {
		selfLBA, selfSize = n.jolLBA, n.jolSize
	}
	buf.Write(makeDirRecord(selfLBA, selfSize, true, false, []byte{0x00}))
	buf.Write(makeDirRecord(parentLBA, parentSize, true, false, []byte{0x01}))
	for _, c := range n.children {
		ident := isoIdent(c.name, c.isDir, jol)
		if c.isDir {
			lba, sz := c.priLBA, c.priSize
			if jol {
				lba, sz = c.jolLBA, c.jolSize
			}
			buf.Write(makeDirRecord(lba, sz, true, false, ident))
		} else {
			for i, e := range c.extents {
				buf.Write(makeDirRecord(e.lba, e.length, false, i < len(c.extents)-1, ident))
			}
		}
	}
	out := buf.Bytes()
	// pad to sector with zeros (already zero-filled image)
	padded := make([]byte, ((len(out)+2047)/2048)*2048)
	copy(padded, out)
	return padded
}
