package main

// exFAT reader used for post-write verification and tests.

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf16"
)

type exfatReader struct {
	ra           io.ReaderAt
	partitionOff int64
	bytesPerSec  uint32
	clusterSize  int64
	heapOff      int64 // absolute
	fatOff       int64 // absolute
	clusterCount uint32
	rootCluster  uint32
	fat          []uint32
	label        string
}

func openEXFAT(r io.ReaderAt, partitionOff int64) (*exfatReader, error) {
	bs := make([]byte, 512)
	if _, err := r.ReadAt(bs, partitionOff); err != nil {
		return nil, fmt.Errorf("reading exFAT boot sector: %w", err)
	}
	if string(bs[3:11]) != "EXFAT   " {
		return nil, fmt.Errorf("not an exFAT volume at offset %d (OEM %q)", partitionOff, string(bs[3:11]))
	}
	if bs[510] != 0x55 || bs[511] != 0xAA {
		return nil, fmt.Errorf("exFAT boot sector signature missing")
	}
	bpsShift := bs[108]
	spcShift := bs[109]
	if bpsShift < 9 || bpsShift > 12 {
		return nil, fmt.Errorf("invalid exFAT bytes-per-sector shift %d", bpsShift)
	}
	er := &exfatReader{
		ra:           r,
		partitionOff: partitionOff,
		bytesPerSec:  1 << bpsShift,
		clusterSize:  int64(1<<bpsShift) * int64(1<<spcShift),
		clusterCount: u32le(bs, 92),
		rootCluster:  u32le(bs, 96),
	}
	fatOffSec := u32le(bs, 80)
	fatLenSec := u32le(bs, 84)
	heapOffSec := u32le(bs, 88)
	er.fatOff = partitionOff + int64(fatOffSec)*int64(er.bytesPerSec)
	er.heapOff = partitionOff + int64(heapOffSec)*int64(er.bytesPerSec)
	if er.clusterCount == 0 || er.rootCluster < 2 {
		return nil, fmt.Errorf("invalid exFAT layout (clusters=%d root=%d)", er.clusterCount, er.rootCluster)
	}
	// Load FAT.
	fatBytes := make([]byte, (uint64(er.clusterCount)+2)*4)
	if uint64(len(fatBytes)) > uint64(fatLenSec)*uint64(er.bytesPerSec) {
		fatBytes = fatBytes[:uint64(fatLenSec)*uint64(er.bytesPerSec)]
	}
	if _, err := r.ReadAt(fatBytes, er.fatOff); err != nil {
		return nil, fmt.Errorf("reading exFAT FAT: %w", err)
	}
	n := len(fatBytes) / 4
	er.fat = make([]uint32, n)
	for i := range er.fat {
		er.fat[i] = u32le(fatBytes, i*4)
	}
	return er, nil
}

func (er *exfatReader) clusterOff(c uint32) int64 {
	return er.heapOff + int64(c-2)*er.clusterSize
}

func (er *exfatReader) fatChain(start uint32) []uint32 {
	var out []uint32
	seen := map[uint32]bool{}
	c := start
	for c >= 2 && c != 0xFFFFFFFF && int(c) < len(er.fat) {
		if seen[c] {
			break
		}
		seen[c] = true
		out = append(out, c)
		c = er.fat[c]
	}
	return out
}

func (er *exfatReader) readClusters(clusters []uint32, size int64) ([]byte, error) {
	if size < 0 {
		size = int64(len(clusters)) * er.clusterSize
	}
	buf := make([]byte, 0, size)
	for _, c := range clusters {
		if int64(len(buf)) >= size {
			break
		}
		chunk := make([]byte, er.clusterSize)
		if _, err := er.ra.ReadAt(chunk, er.clusterOff(c)); err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
	}
	if int64(len(buf)) > size {
		buf = buf[:size]
	}
	return buf, nil
}

func (er *exfatReader) readContiguous(start uint32, size int64) ([]byte, error) {
	if size < 0 {
		return nil, fmt.Errorf("negative exFAT read size")
	}
	buf := make([]byte, size)
	if size == 0 {
		return buf, nil
	}
	_, err := er.ra.ReadAt(buf, er.clusterOff(start))
	return buf, err
}

func (er *exfatReader) ListFiles() ([]fsEntry, error) {
	var out []fsEntry
	visited := map[uint32]bool{}
	var walk func(start uint32, size int64, contiguous bool, prefix string, depth int, isRoot bool) error
	walk = func(start uint32, size int64, contiguous bool, prefix string, depth int, isRoot bool) error {
		if depth > 32 {
			return fmt.Errorf("exFAT directory nesting too deep")
		}
		if visited[start] {
			return fmt.Errorf("exFAT directory cycle at cluster %d", start)
		}
		visited[start] = true
		defer delete(visited, start)
		var data []byte
		var err error
		if isRoot || !contiguous {
			data, err = er.readClusters(er.fatChain(start), size)
		} else {
			data, err = er.readContiguous(start, size)
		}
		if err != nil {
			return err
		}
		for off := 0; off+32 <= len(data); {
			e := data[off : off+32]
			typ := e[0]
			if typ == 0x00 {
				break
			}
			if typ < 0x80 {
				off += 32
				continue
			}
			switch typ {
			case 0x83: // volume label
				cnt := min(int(e[1]), 11)
				units := make([]uint16, cnt)
				for i := 0; i < cnt; i++ {
					units[i] = u16le(e, 2+i*2)
				}
				er.label = string(utf16.Decode(units))
				off += 32
			case 0x81, 0x82:
				off += 32
			case 0x85:
				numExt := int(e[1])
				if numExt < 1 || off+(numExt+1)*32 > len(data) {
					return fmt.Errorf("exFAT entry set at %d overruns directory", off)
				}
				attr := u16le(e, 4)
				s := data[off+32 : off+64]
				if s[0] != 0xC0 {
					return fmt.Errorf("exFAT stream entry missing at %d", off)
				}
				nameLen := int(s[3])
				streamFlags := s[1]
				startClu := u32le(s, 20)
				size64 := u64le(s, 24)
				units := make([]uint16, 0, nameLen)
				for i := 0; i < numExt; i++ {
					ne := data[off+64+i*32 : off+96+i*32]
					if ne[0] != 0xC1 {
						continue
					}
					for j := 0; j < 15 && len(units) < nameLen; j++ {
						units = append(units, u16le(ne, 2+j*2))
					}
				}
				name := string(utf16.Decode(units))
				isDir := attr&0x10 != 0
				p := name
				if prefix != "" {
					p = prefix + "/" + name
				}
				mt := dosToTime(u16le(e, 14), u16le(e, 12))
				entry := fsEntry{
					Path: p, Size: int64(size64), IsDir: isDir, ModTime: mt,
					startClu:   startClu,
					contiguous: streamFlags&0x02 != 0,
				}
				out = append(out, entry)
				off += (numExt + 1) * 32
				if isDir && startClu >= 2 && startClu != 0xFFFFFFFF {
					if err := walk(startClu, int64(size64), entry.contiguous, p, depth+1, false); err != nil {
						return err
					}
				}
			default:
				off += 32
			}
		}
		return nil
	}
	if err := walk(er.rootCluster, -1, false, "", 0, true); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Path) < strings.ToLower(out[j].Path) })
	return out, nil
}

type exfatFileReader struct {
	er   *exfatReader
	size int64
	pos  int64
	// contiguous
	start uint32
	// fat chain
	chain  []uint32
	idx    int
	inOff  int64
	contig bool
}

func (er *exfatReader) Open(entry fsEntry) (io.ReadCloser, error) {
	if entry.IsDir {
		return nil, fmt.Errorf("%s is a directory", entry.Path)
	}
	r := &exfatFileReader{er: er, size: entry.Size, start: entry.startClu, contig: entry.contiguous}
	if !entry.contiguous && entry.startClu >= 2 && entry.startClu != 0xFFFFFFFF {
		r.chain = er.fatChain(entry.startClu)
	}
	return r, nil
}

func (r *exfatFileReader) Read(p []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	if r.contig {
		if r.start == 0xFFFFFFFF || r.start < 2 {
			// zero-length or invalid: pad zeros up to size
			n := int64(len(p))
			if rem := r.size - r.pos; n > rem {
				n = rem
			}
			for i := int64(0); i < n; i++ {
				p[i] = 0
			}
			r.pos += n
			return int(n), nil
		}
		if rem := r.size - r.pos; int64(len(p)) > rem {
			p = p[:rem]
		}
		n, err := r.er.ra.ReadAt(p, r.er.clusterOff(r.start)+r.pos)
		r.pos += int64(n)
		return n, err
	}
	// FAT chain
	for r.idx < len(r.chain) && r.inOff >= r.er.clusterSize {
		r.idx++
		r.inOff = 0
	}
	if r.idx >= len(r.chain) {
		n := int64(len(p))
		if rem := r.size - r.pos; n > rem {
			n = rem
		}
		for i := int64(0); i < n; i++ {
			p[i] = 0
		}
		r.pos += n
		return int(n), nil
	}
	avail := r.er.clusterSize - r.inOff
	if int64(len(p)) > avail {
		p = p[:avail]
	}
	if rem := r.size - r.pos; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := r.er.ra.ReadAt(p, r.er.clusterOff(r.chain[r.idx])+r.inOff)
	r.pos += int64(n)
	r.inOff += int64(n)
	return n, err
}

func (r *exfatFileReader) Close() error { return nil }
