package notwoe

// FAT32 formatter/writer (for the Windows-mode ESP partition) and the
// planning logic used to size it. All chains are allocated contiguously
// (files/dirs written once, sequentially), but proper FAT chains are emitted.

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
)

type fat32Options struct {
	Label             string
	VolumeID          uint32
	AllowSmall        bool   // permit FAT32 volumes below the 65525-cluster spec minimum (tests)
	SectorsPerCluster uint32 // 0 = auto; else a power of two, 1..128
	// BootCode, when set, is placed in the boot sector at offset 90 (after
	// the BPB) in both the main and backup boot sectors (legacy BIOS boot).
	BootCode []byte
}

type fatInfo struct {
	shortName       [11]byte
	needLFN         bool
	lfmCount        int
	startCluster    uint32
	clusterCount    uint32
	dirBytes        int64 // directories only
	entriesInParent int
}

type fat32Plan struct {
	root              *planNode
	parent            map[*planNode]*planNode
	info              map[*planNode]*fatInfo
	sectorsPerCluster uint32
	clusterBytes      int64
	contentClusters   uint32
	requiredSectors   uint64
	label             string
}

func fatLabel11(label string) [11]byte {
	var out [11]byte
	for i := range out {
		out[i] = ' '
	}
	s := sanitizeLabel(label, 11)
	if s == "" {
		s = "NO NAME"
	}
	// Volume labels are conventionally upper-case ASCII.
	bs := []byte(strings.ToUpper(s))
	for i := 0; i < 11 && i < len(bs); i++ {
		c := bs[i]
		if c < 0x20 || c >= 0x7F {
			c = '_'
		}
		out[i] = c
	}
	return out
}

const sfnAllowedSpecials = "$%'-_@~`!(){}^#&"

func cleanSFNPart(s string) (string, bool) {
	var b strings.Builder
	changed := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 32)
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case strings.ContainsRune(sfnAllowedSpecials, r):
			b.WriteRune(r)
		case r == ' ' || r == '.':
			changed = true // removed
		default:
			b.WriteByte('_')
			changed = true
		}
	}
	return b.String(), changed
}

func splitNameExt(name string) (base, ext string) {
	if strings.HasPrefix(name, ".") && len(name) > 1 && strings.Count(name, ".") == 1 {
		return name[1:], ""
	}
	if i := strings.LastIndex(name, "."); i > 0 {
		return name[:i], name[i+1:]
	}
	return name, ""
}

func sfnDisplay(sfn [11]byte) string {
	base := strings.TrimRight(string(sfn[0:8]), " ")
	ext := strings.TrimRight(string(sfn[8:11]), " ")
	if ext != "" {
		return base + "." + ext
	}
	return base
}

func assignShortNames(plan *fat32Plan, dir *planNode) {
	used := map[[11]byte]bool{}
	for _, child := range dir.children {
		info := &fatInfo{}
		plan.info[child] = info
		rawBase, rawExt := splitNameExt(child.name)
		cleanBase, changedBase := cleanSFNPart(rawBase)
		cleanExt, changedExt := cleanSFNPart(rawExt)
		if cleanBase == "" {
			cleanBase = "_"
			changedBase = true
		}
		fits := len(cleanBase) <= 8 && len(cleanExt) <= 3 && !changedBase && !changedExt
		var chosen [11]byte
		chosenOK := false
		if fits {
			cand := padSFN(cleanBase, cleanExt)
			if !used[cand] {
				chosen, chosenOK = cand, true
			}
		}
		needTail := !chosenOK
		for n := 1; !chosenOK && n < 10000; n++ {
			tail := fmt.Sprintf("~%d", n)
			bl := 8 - len(tail)
			if bl < 1 {
				break
			}
			b := cleanBase
			if len(b) > bl {
				b = b[:bl]
			}
			cand := padSFN(b+tail, cleanExt)
			if !used[cand] {
				chosen, chosenOK = cand, true
				needTail = true
			}
		}
		if !chosenOK {
			// Extremely unlikely; fall back to truncated name.
			b := cleanBase
			if len(b) > 8 {
				b = b[:8]
			}
			e := cleanExt
			if len(e) > 3 {
				e = e[:3]
			}
			chosen = padSFN(b, e)
			needTail = true
		}
		used[chosen] = true
		info.shortName = chosen
		display := sfnDisplay(chosen)
		info.needLFN = needTail || display != child.name
		if info.needLFN {
			units := len(utf16.Encode([]rune(child.name)))
			info.lfmCount = (units + 12) / 13
			info.lfmCount = max(info.lfmCount, 1)
		}
		info.entriesInParent = info.lfmCount + 1
		if child.isDir {
			assignShortNames(plan, child)
		}
	}
}

func padSFN(base, ext string) [11]byte {
	var out [11]byte
	for i := range out {
		out[i] = ' '
	}
	b := base
	if len(b) > 8 {
		b = b[:8]
	}
	e := ext
	if len(e) > 3 {
		e = e[:3]
	}
	copy(out[0:8], b)
	copy(out[8:11], e)
	return out
}

func buildParentMap(plan *fat32Plan, n *planNode) {
	for _, c := range n.children {
		plan.parent[c] = n
		buildParentMap(plan, c)
	}
}

func dirEntryCount(plan *fat32Plan, dir *planNode, isRoot bool) int {
	n := 0
	if isRoot {
		n += 1 // volume label
	} else {
		n += 2 // . and ..
	}
	for _, c := range dir.children {
		n += plan.info[c].entriesInParent
	}
	return n
}

func ceilDivInt64(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// planFAT32 builds the plan and returns the minimum FAT32 volume size.
func planFAT32(files []planFile, opts fat32Options) (*fat32Plan, error) {
	root, err := buildPlanTree(files)
	if err != nil {
		return nil, err
	}
	// FAT32 directory entries store file sizes in 32 bits.
	{
		_, fNodes := collectPlanNodes(root)
		for _, n := range fNodes {
			if n.size > 0xFFFFFFFF {
				return nil, fmt.Errorf("%s: file size %d exceeds FAT32 maximum (4 GiB - 1 byte)", n.path, n.size)
			}
		}
	}
	plan := &fat32Plan{
		root:   root,
		parent: map[*planNode]*planNode{},
		info:   map[*planNode]*fatInfo{},
		label:  opts.Label,
	}
	plan.info[root] = &fatInfo{}
	assignShortNames(plan, root)
	buildParentMap(plan, root)

	// Choose sectors/cluster: an explicit request wins, otherwise the
	// smallest that keeps the cluster count sane.
	if opts.SectorsPerCluster != 0 {
		v := opts.SectorsPerCluster
		if v > 128 || (v&(v-1)) != 0 {
			return nil, fmt.Errorf("invalid FAT32 sectors-per-cluster %d (want a power of two, 1-128)", v)
		}
	}
	candidates := []uint32{1, 2, 4, 8, 16, 32, 64, 128}
	spc := uint32(128)
	var contentClusters uint32
	if opts.SectorsPerCluster != 0 {
		candidates = []uint32{opts.SectorsPerCluster}
	}
	for _, cand := range candidates {
		plan.sectorsPerCluster = cand
		plan.clusterBytes = int64(cand) * 512
		contentClusters = plan.computeContentClusters()
		if contentClusters <= 2_000_000 {
			spc = cand
			break
		}
		spc = cand
	}
	plan.sectorsPerCluster = spc
	plan.clusterBytes = int64(spc) * 512
	contentClusters = plan.computeContentClusters()
	plan.contentClusters = contentClusters

	targetClusters := contentClusters
	if !opts.AllowSmall && targetClusters < 65525 {
		targetClusters = 65525
	}
	fatSectors := uint64((uint64(targetClusters)+2)*4+511) / 512
	plan.requiredSectors = uint64(32) + 2*fatSectors + uint64(targetClusters)*uint64(spc)

	// Assign clusters in DFS order: root dir first.
	plan.assignClusters()
	return plan, nil
}

func (plan *fat32Plan) computeContentClusters() uint32 {
	var total uint32
	var walk func(n *planNode, isRoot bool)
	walk = func(n *planNode, isRoot bool) {
		if n.isDir {
			entries := dirEntryCount(plan, n, isRoot)
			plan.info[n].dirBytes = int64(entries) * 32
			c := max(uint32(ceilDivInt64(plan.info[n].dirBytes, plan.clusterBytes)), 1)
			plan.info[n].clusterCount = c
			total += c
			for _, ch := range n.children {
				walk(ch, false)
			}
		} else {
			c := uint32(ceilDivInt64(n.size, plan.clusterBytes))
			plan.info[n].clusterCount = c
			total += c
		}
	}
	walk(plan.root, true)
	return total
}

func (plan *fat32Plan) assignClusters() {
	next := uint32(2)
	var walk func(n *planNode)
	walk = func(n *planNode) {
		info := plan.info[n]
		if info.clusterCount > 0 {
			info.startCluster = next
			next += info.clusterCount
		} else {
			info.startCluster = 0
		}
		if n.isDir {
			for _, c := range n.children {
				walk(c)
			}
		}
	}
	walk(plan.root)
}

// requiredBytes is the plan's minimum volume size in bytes.
func (plan *fat32Plan) requiredBytes() int64 {
	return int64(plan.requiredSectors) * 512
}

type writerAtOffset struct {
	w   io.WriterAt
	off int64
}

func (w *writerAtOffset) Write(p []byte) (int, error) {
	n, err := w.w.WriteAt(p, w.off)
	w.off += int64(n)
	return n, err
}

func writeAllAt(w io.WriterAt, off int64, data []byte) error {
	ww := &writerAtOffset{w: w, off: off}
	_, err := ww.Write(data)
	return err
}

func zeroFillAt(w io.WriterAt, off int64, n int64, progress func(int64) error) error {
	buf := make([]byte, 1<<20)
	for n > 0 {
		chunk := min(int64(len(buf)), n)
		if _, err := w.WriteAt(buf[:chunk], off); err != nil {
			return err
		}
		off += chunk
		n -= chunk
		if progress != nil {
			if err := progress(chunk); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeFAT32 writes a complete FAT32 volume into the partition at offset.
func writeFAT32(w io.WriterAt, partitionOffset int64, partitionSectors uint64, plan *fat32Plan, opts fat32Options, progress func(int64) error) error {
	spc := plan.sectorsPerCluster
	// Iterate FAT size / cluster count for the actual partition size.
	fatSectors := uint64(1)
	var clusters uint64
	for range 16 {
		if partitionSectors < 32+2*fatSectors {
			return fmt.Errorf("FAT32 partition too small (%d sectors)", partitionSectors)
		}
		clusters = (partitionSectors - 32 - 2*fatSectors) / uint64(spc)
		newFat := (clusters + 2) * 4
		newFat = (newFat + 511) / 512
		if newFat == fatSectors {
			break
		}
		fatSectors = newFat
	}
	if !opts.AllowSmall && clusters < 65525 {
		return fmt.Errorf("partition too small for FAT32 (only %d clusters, need 65525): use a larger partition or --esp-size", clusters)
	}
	if uint64(plan.contentClusters) > clusters {
		return fmt.Errorf("FAT32 contents need %d clusters but partition has only %d", plan.contentClusters, clusters)
	}
	clusterBytes := plan.clusterBytes
	dataStartSector := uint64(32) + 2*fatSectors
	clusterOffset := func(c uint32) int64 {
		return partitionOffset + int64(dataStartSector*512) + int64(c-2)*clusterBytes
	}
	label11 := fatLabel11(opts.Label)
	media := byte(0xF8)

	// --- boot sector ---
	bs := make([]byte, 512)
	bs[0], bs[1], bs[2] = 0xEB, 0x58, 0x90
	copy(bs[3:11], "MSDOS5.0")
	put16le(bs, 11, 512)
	bs[13] = byte(spc)
	put16le(bs, 14, 32) // reserved sectors
	bs[16] = 2          // FATs
	put16le(bs, 17, 0)  // root entry count (0 for FAT32)
	if partitionSectors < 65536 {
		put16le(bs, 19, uint16(partitionSectors))
	} else {
		put32le(bs, 32, uint32(partitionSectors))
	}
	bs[21] = media
	put16le(bs, 22, 0) // FAT size 16-bit (0 for FAT32)
	put16le(bs, 24, 63)
	put16le(bs, 26, 255)
	put32le(bs, 28, uint32(partitionOffset/512)) // hidden sectors
	put32le(bs, 36, uint32(fatSectors))
	put16le(bs, 40, 0) // ext flags: both FATs active/mirrored
	put16le(bs, 42, 0) // FS version
	put32le(bs, 44, 2) // root cluster
	put16le(bs, 48, 1) // FSInfo sector
	put16le(bs, 50, 6) // backup boot sector
	bs[64] = 0x80      // drive number
	bs[66] = 0x29      // extended boot signature
	put32le(bs, 67, opts.VolumeID)
	copy(bs[71:82], label11[:])
	copy(bs[82:90], "FAT32   ")
	if len(opts.BootCode) > 0 {
		if len(opts.BootCode) > 420 {
			return fmt.Errorf("FAT32 boot code too large (%d bytes, max 420)", len(opts.BootCode))
		}
		copy(bs[90:], opts.BootCode)
	}
	bs[510], bs[511] = 0x55, 0xAA

	freeClusters := uint32(clusters) - plan.contentClusters
	nextFree := plan.contentClusters + 2
	if nextFree > uint32(clusters)+1 {
		nextFree = 0xFFFFFFFF
	}
	fsinfo := make([]byte, 512)
	put32le(fsinfo, 0, 0x41615252)
	put32le(fsinfo, 484, 0x61417272)
	put32le(fsinfo, 488, freeClusters)
	put32le(fsinfo, 492, nextFree)
	put32le(fsinfo, 508, 0xAA550000)

	for _, s := range []struct {
		data []byte
		off  int64
	}{
		{bs, partitionOffset},
		{fsinfo, partitionOffset + 512},
		{bs, partitionOffset + 6*512},
		{fsinfo, partitionOffset + 7*512},
	} {
		if err := writeAllAt(w, s.off, s.data); err != nil {
			return fmt.Errorf("writing FAT32 boot sector: %w", err)
		}
	}
	// Zero the rest of the reserved area (sectors 2-5, 8-31) so stale data
	// from a previous filesystem is not mistaken for metadata.
	for sec := int64(2); sec < 32; sec++ {
		if sec == 6 || sec == 7 {
			continue
		}
		if err := writeAllAt(w, partitionOffset+sec*512, make([]byte, 512)); err != nil {
			return err
		}
	}

	// --- FAT ---
	fat := make([]uint32, clusters+2)
	fat[0] = 0x0FFFFF00 | uint32(media)
	fat[1] = 0xFFFFFFFF
	var fillChains func(n *planNode)
	fillChains = func(n *planNode) {
		info := plan.info[n]
		for i := uint32(0); i < info.clusterCount; i++ {
			c := info.startCluster + i
			if i+1 < info.clusterCount {
				fat[c] = c + 1
			} else {
				fat[c] = 0x0FFFFFFF
			}
		}
		if n.isDir {
			for _, ch := range n.children {
				fillChains(ch)
			}
		}
	}
	fillChains(plan.root)
	fatBytes := make([]byte, len(fat)*4)
	for i, v := range fat {
		put32le(fatBytes, i*4, v)
	}
	// Pad FAT to fatSectors*512.
	fatPadded := make([]byte, fatSectors*512)
	copy(fatPadded, fatBytes)
	for f := range 2 {
		off := partitionOffset + int64((32+uint64(f)*fatSectors)*512)
		if err := writeAllAt(w, off, fatPadded); err != nil {
			return fmt.Errorf("writing FAT32 FAT: %w", err)
		}
	}

	// --- file data ---
	_, fileNodes := collectPlanNodes(plan.root)
	for _, node := range fileNodes {
		if node.size == 0 {
			continue
		}
		info := plan.info[node]
		if node.file == nil || node.file.Open == nil {
			return fmt.Errorf("%s: no reader for file data", node.path)
		}
		rc, err := node.file.Open()
		if err != nil {
			return fmt.Errorf("%s: %w", node.path, err)
		}
		dst := &writerAtOffset{w: w, off: clusterOffset(info.startCluster)}
		buf := make([]byte, 1<<18)
		var copied int64
		for {
			nr, er := rc.Read(buf)
			if nr > 0 {
				nw, ew := dst.Write(buf[:nr])
				copied += int64(nw)
				if progress != nil {
					if perr := progress(int64(nw)); perr != nil {
						rc.Close()
						return perr
					}
				}
				if ew != nil {
					rc.Close()
					return fmt.Errorf("%s: writing data: %w", node.path, ew)
				}
				if nw != nr {
					rc.Close()
					return fmt.Errorf("%s: short write", node.path)
				}
			}
			if er == io.EOF {
				break
			}
			if er != nil {
				rc.Close()
				return fmt.Errorf("%s: reading source: %w", node.path, er)
			}
		}
		rc.Close()
		if copied != node.size {
			return fmt.Errorf("%s: source changed size during write (%d of %d bytes)", node.path, copied, node.size)
		}
		// Zero the tail of the final cluster.
		rem := int64(info.clusterCount)*clusterBytes - node.size
		if rem > 0 {
			if err := zeroFillAt(w, clusterOffset(info.startCluster)+node.size, rem, nil); err != nil {
				return err
			}
		}
	}

	// --- directories ---
	rootInfo := plan.info[plan.root]
	if err := plan.writeFATDir(w, plan.root, rootInfo, clusterOffset, label11); err != nil {
		return err
	}
	var writeDir func(n *planNode) error
	writeDir = func(n *planNode) error {
		for _, ch := range n.children {
			if ch.isDir {
				if err := plan.writeFATDir(w, ch, plan.info[ch], clusterOffset, label11); err != nil {
					return err
				}
				if err := writeDir(ch); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := writeDir(plan.root); err != nil {
		return err
	}
	return nil
}

func sfnChecksum(sfn [11]byte) byte {
	var sum byte
	for _, c := range sfn {
		sum = (sum&1)<<7 | sum>>1
		sum += c
	}
	return sum
}

func (plan *fat32Plan) writeFATDir(w io.WriterAt, dir *planNode, info *fatInfo, clusterOffset func(uint32) int64, label11 [11]byte) error {
	buf := make([]byte, int64(info.clusterCount)*plan.clusterBytes)
	pos := 0
	putEntry := func(e [32]byte) {
		copy(buf[pos:pos+32], e[:])
		pos += 32
	}
	isRoot := dir == plan.root
	if isRoot {
		var e [32]byte
		copy(e[0:11], label11[:])
		e[11] = 0x08 // volume label
		putEntry(e)
	} else {
		// "."
		var e [32]byte
		e[0] = '.'
		for i := 1; i < 11; i++ {
			e[i] = ' '
		}
		e[11] = 0x10
		d, t := dosDateTime(dir.modTime)
		put16le(e[:], 14, t)
		put16le(e[:], 16, d)
		put16le(e[:], 18, d) // access date
		put16le(e[:], 20, uint16(info.startCluster>>16))
		put16le(e[:], 22, t)
		put16le(e[:], 24, d)
		put16le(e[:], 26, uint16(info.startCluster&0xFFFF))
		putEntry(e)
		// ".."
		var e2 [32]byte
		e2[0], e2[1] = '.', '.'
		for i := 2; i < 11; i++ {
			e2[i] = ' '
		}
		e2[11] = 0x10
		parent := plan.parent[dir]
		// Per the FAT spec, a ".." entry whose parent is the root
		// directory uses cluster 0 (also on FAT32); drivers map 0 to root.
		var pc uint32
		if parent != nil && parent != plan.root {
			pc = plan.info[parent].startCluster
		}
		put16le(e2[:], 14, t)
		put16le(e2[:], 16, d)
		put16le(e2[:], 18, d)
		put16le(e2[:], 20, uint16(pc>>16))
		put16le(e2[:], 22, t)
		put16le(e2[:], 24, d)
		put16le(e2[:], 26, uint16(pc&0xFFFF))
		putEntry(e2)
	}
	for _, child := range dir.children {
		ci := plan.info[child]
		if ci.needLFN {
			units := utf16.Encode([]rune(child.name))
			chunks := (len(units) + 12) / 13
			sum := sfnChecksum(ci.shortName)
			for chunk := chunks - 1; chunk >= 0; chunk-- {
				var e [32]byte
				seq := byte(chunk + 1)
				if chunk == chunks-1 {
					seq |= 0x40
				}
				e[0] = seq
				e[11] = 0x0F
				e[12] = 0
				e[13] = sum
				offsets := []int{1, 14, 28}
				counts := []int{5, 6, 2}
				ui := 0
				for seg, off := range offsets {
					for j := 0; j < counts[seg]; j++ {
						p := chunk*13 + ui
						var v uint16 = 0xFFFF
						if p < len(units) {
							v = units[p]
						} else if p == len(units) {
							v = 0x0000
						}
						put16le(e[:], off+j*2, v)
						ui++
					}
				}
				putEntry(e)
			}
		}
		var e [32]byte
		copy(e[0:11], ci.shortName[:])
		if child.isDir {
			e[11] = 0x10
		} else {
			e[11] = 0x20 // archive
		}
		d, t := dosDateTime(child.modTime)
		put16le(e[:], 14, t)
		put16le(e[:], 16, d)
		put16le(e[:], 18, d) // access date
		put16le(e[:], 20, uint16(ci.startCluster>>16))
		put16le(e[:], 22, t)
		put16le(e[:], 24, d)
		if !child.isDir {
			put32le(e[:], 28, uint32(child.size))
		}
		put16le(e[:], 26, uint16(ci.startCluster&0xFFFF))
		putEntry(e)
	}
	if pos > len(buf) {
		return fmt.Errorf("directory %q overflows its allocation", dir.path)
	}
	return writeAllAt(w, clusterOffset(info.startCluster), buf)
}
