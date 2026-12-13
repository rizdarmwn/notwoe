package notwoe

// Shared destination filesystem planning: a directory tree built from a flat
// list of PlanFiles (files and explicit directories). Used by both the FAT32
// (ESP) and exFAT (data) writers in Windows mode.

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

type planFile struct {
	Path    string // slash-separated relative path
	Size    int64
	IsDir   bool
	ModTime time.Time
	Open    func() (io.ReadCloser, error) // files only
}

type planNode struct {
	name     string // base name ("" for root)
	path     string // full path ("" for root)
	isDir    bool
	size     int64
	modTime  time.Time
	file     *planFile
	children []*planNode
	byLower  map[string]*planNode
}

func (n *planNode) lookupChild(name string) *planNode {
	if n.byLower == nil {
		return nil
	}
	return n.byLower[strings.ToLower(name)]
}

func (n *planNode) addChild(c *planNode) {
	n.children = append(n.children, c)
	if n.byLower == nil {
		n.byLower = map[string]*planNode{}
	}
	n.byLower[strings.ToLower(c.name)] = c
}

// buildPlanTree validates paths and builds the tree. Files keep input order
// within each directory; implicit parent directories are created as needed.
func buildPlanTree(files []planFile) (*planNode, error) {
	root := &planNode{isDir: true}
	// Sort a copy by path depth then path so parents precede children and
	// output is deterministic regardless of caller order. Stable within
	// equal depth keeps sibling order by name.
	sorted := make([]planFile, len(files))
	copy(sorted, files)
	sort.SliceStable(sorted, func(i, j int) bool {
		di := strings.Count(normalizeSlashPath(sorted[i].Path), "/")
		dj := strings.Count(normalizeSlashPath(sorted[j].Path), "/")
		if di != dj {
			return di < dj
		}
		return strings.ToLower(sorted[i].Path) < strings.ToLower(sorted[j].Path)
	})
	for idx := range sorted {
		pf := &sorted[idx]
		clean := normalizeSlashPath(pf.Path)
		if clean == "" {
			continue
		}
		if pf.Size < 0 {
			return nil, fmt.Errorf("%s: negative size", pf.Path)
		}
		parts := strings.Split(clean, "/")
		cur := root
		for i, part := range parts {
			isLast := i == len(parts)-1
			if part == "" || part == "." || part == ".." {
				return nil, fmt.Errorf("%s: invalid path component %q", pf.Path, part)
			}
			child := cur.lookupChild(part)
			if child == nil {
				child = &planNode{
					name:  part,
					path:  strings.Join(parts[:i+1], "/"),
					isDir: !isLast || pf.IsDir,
				}
				cur.addChild(child)
			}
			if isLast {
				if pf.IsDir {
					if !child.isDir {
						return nil, fmt.Errorf("%s: path used as both file and directory", pf.Path)
					}
					// duplicate dir entries are ignored
					if child.file != nil {
						return nil, fmt.Errorf("%s: duplicate path", pf.Path)
					}
					if child.modTime.IsZero() {
						child.modTime = pf.ModTime
					}
				} else {
					if child.isDir {
						// May be an implicitly created parent that was
						// actually a file in the source. If it already
						// has children it is a conflict.
						if len(child.children) > 0 || child.file != nil {
							return nil, fmt.Errorf("%s: path used as both file and directory", pf.Path)
						}
					}
					if child.file != nil {
						return nil, fmt.Errorf("%s: duplicate path", pf.Path)
					}
					child.isDir = false
					child.size = pf.Size
					child.modTime = pf.ModTime
					child.file = pf
				}
			} else {
				if child.file != nil {
					return nil, fmt.Errorf("%s: parent %q is a file", pf.Path, child.path)
				}
				child.isDir = true
			}
			cur = child
		}
	}
	return root, nil
}

// collectPlanFiles returns file nodes in DFS order (parents before children).
func collectPlanNodes(root *planNode) (dirs []*planNode, files []*planNode) {
	var walk func(n *planNode)
	walk = func(n *planNode) {
		for _, c := range n.children {
			if c.isDir {
				dirs = append(dirs, c)
				walk(c)
			} else {
				files = append(files, c)
			}
		}
	}
	walk(root)
	return dirs, files
}

// streamBufSize is the chunk size for the pipelined copy loops,
// streamBufferLen the number of chunks in flight (also the pooled
// buffer count — buffers are reused, never allocated per chunk).
const (
	streamBufSize   = 1 << 20
	streamBufferLen = 4
)

// streamCopy copies rc to dst through a small producer/consumer
// pipeline: the producer reads (hashing, when rc is a tracking tee)
// while the caller writes, so read+hash latency overlaps device
// writes instead of serializing with them per chunk. progress, when
// non-nil, is called with each written chunk's byte count and may
// abort the copy by returning an error (e.g. ErrCancelled).
func streamCopy(dst io.Writer, rc io.ReadCloser, progress func(int64) error) (int64, error) {
	type chunk struct {
		buf []byte
		n   int
		err error
	}
	const (
		streamBufSize   = 1 << 20
		streamBufferLen = 4
	)
	ch := make(chan chunk, streamBufferLen)
	done := make(chan struct{})
	defer close(done)
	// Fixed buffer pool: allocating a fresh chunk per read made GC
	// zeroing dominate (measured: memclr/alloc churn exceeded hashing).
	pool := make(chan []byte, streamBufferLen)
	for i := 0; i < streamBufferLen; i++ {
		pool <- make([]byte, streamBufSize)
	}
	go func() {
		defer close(ch)
		for {
			var buf []byte
			select {
			case buf = <-pool:
			case <-done:
				return
			}
			n, rerr := rc.Read(buf)
			if n > 0 {
				select {
				case ch <- chunk{buf, n, rerr}:
				case <-done:
					return
				}
				if rerr != nil {
					return
				}
				continue
			}
			pool <- buf
			if rerr != nil {
				select {
				case ch <- chunk{n: 0, err: rerr}:
				case <-done:
				}
			}
			return
		}
	}()
	var copied int64
	for c := range ch {
		if c.n > 0 {
			nw, werr := dst.Write(c.buf[:c.n])
			copied += int64(nw)
			if progress != nil {
				if perr := progress(int64(nw)); perr != nil {
					return copied, perr
				}
			}
			if werr != nil {
				return copied, fmt.Errorf("writing data: %w", werr)
			}
			if nw != c.n {
				return copied, fmt.Errorf("short write")
			}
			pool <- c.buf
		}
		if c.err != nil {
			if c.err == io.EOF {
				break
			}
			return copied, fmt.Errorf("reading source: %w", c.err)
		}
	}
	return copied, nil
}

// streamHashCopy copies rc into w (a hashing writer) through a small
// pipeline — producer reads device chunks while the consumer hashes
// them — the read/hash counterpart of streamCopy. Errors from either
// side are returned as-is; the caller's context wrap applies.
func streamHashCopy(w io.Writer, rc io.ReadCloser) error {
	type chunk struct {
		buf []byte
		n   int
		err error
	}
	ch := make(chan chunk, 4)
	done := make(chan struct{})
	defer close(done)
	pool := make(chan []byte, streamBufferLen)
	for i := 0; i < streamBufferLen; i++ {
		pool <- make([]byte, streamBufSize)
	}
	go func() {
		defer close(ch)
		for {
			var buf []byte
			select {
			case buf = <-pool:
			case <-done:
				return
			}
			n, rerr := rc.Read(buf)
			if n > 0 {
				select {
				case ch <- chunk{buf, n, rerr}:
				case <-done:
					return
				}
				if rerr != nil {
					return
				}
				continue
			}
			pool <- buf
			if rerr != nil {
				select {
				case ch <- chunk{n: 0, err: rerr}:
				case <-done:
				}
			}
			return
		}
	}()
	for c := range ch {
		if c.n > 0 {
			if _, werr := w.Write(c.buf[:c.n]); werr != nil {
				return werr
			}
			pool <- c.buf
		}
		if c.err != nil {
			if c.err == io.EOF {
				return nil
			}
			return c.err
		}
	}
	return nil
}
