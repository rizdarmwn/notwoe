package notwoe

// DD mode: raw byte-for-byte image copy (Caligula-style) with SHA-256
// verification. Works with any image (ISO9660, UDF, raw .img, ...).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

type DDOptions struct {
	Verify   bool
	Progress *ProgressReporter
	// CheckIntegrity runs the destructive bad-block/flash-integrity check
	// (see integrity.go) over the whole device before copying.
	CheckIntegrity  bool
	IntegrityPasses int // 0 = 1 pass, max 8
}

type DDResult struct {
	BytesWritten int64
	SourceSHA256 string
	DeviceSHA256 string
	Verified     bool
	// IntegrityChecked reports that the pre-write flash integrity check ran
	// (and passed, since a failure aborts the copy).
	IntegrityChecked bool
	IntegrityPasses  int
	IntegrityBytes   int64
}

type hashReader struct {
	r    io.Reader
	h    io.Writer
	prog *ProgressReporter
	err  error
}

func (hr *hashReader) Read(p []byte) (int, error) {
	if hr.err != nil {
		return 0, hr.err
	}
	if hr.prog.Cancelled() {
		hr.err = ErrCancelled
		return 0, ErrCancelled
	}
	n, err := hr.r.Read(p)
	if n > 0 {
		if _, werr := hr.h.Write(p[:n]); werr != nil {
			hr.err = werr
			return 0, werr
		}
		if hr.prog != nil {
			hr.prog.Add(int64(n))
		}
	}
	return n, err
}

func sourceFileSize(f *os.File, info os.FileInfo) (int64, error) {
	if info.Mode().IsRegular() {
		return info.Size(), nil
	}
	return determineDeviceSize(f, false)
}

// WriteDDImage copies the whole source image to the start of dev.
func WriteDDImage(srcPath string, dev *BlockDevice, opts DDOptions) (DDResult, error) {
	var res DDResult
	src, err := os.Open(srcPath)
	if err != nil {
		return res, err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return res, err
	}
	srcSize, err := sourceFileSize(src, info)
	if err != nil {
		return res, fmt.Errorf("cannot determine source size: %w", err)
	}
	if srcSize < 0 {
		return res, fmt.Errorf("invalid source size %d", srcSize)
	}
	if !dev.isRegular && srcSize > dev.Size() {
		return res, fmt.Errorf("image (%s) is larger than device %s (%s)", FormatBytes(srcSize), dev.path, FormatBytes(dev.Size()))
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	if _, err := dev.file.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	if _, err := normalizeIntegrityPasses(opts.IntegrityPasses); err != nil {
		return res, err
	}
	prog := opts.Progress
	if prog != nil {
		verifyBytes := int64(0)
		if opts.Verify {
			verifyBytes = srcSize
		}
		prog.SetTotal(srcSize + verifyBytes + integrityWorkBytes(dev.Size(), opts.IntegrityPasses, opts.CheckIntegrity))
	}
	if opts.CheckIntegrity {
		ires, ierr := maybeRunFlashIntegrityCheck(dev, true, opts.IntegrityPasses, prog)
		res.IntegrityChecked = true
		res.IntegrityPasses = ires.Passes
		res.IntegrityBytes = ires.BytesChecked
		if ierr != nil {
			return res, fmt.Errorf("not writing image: %w", ierr)
		}
	}
	if prog != nil {
		prog.StartPhase("Writing image (DD)", srcSize)
	}
	h := sha256.New()
	hr := &hashReader{r: src, h: h, prog: prog}
	buf := make([]byte, 4<<20)
	written, err := io.CopyBuffer(dev.file, hr, buf)
	if err != nil {
		return res, fmt.Errorf("writing %s: %w", dev.path, err)
	}
	if written != srcSize {
		return res, fmt.Errorf("short write: %d of %d bytes written to %s", written, srcSize, dev.path)
	}
	res.BytesWritten = written
	res.SourceSHA256 = hex.EncodeToString(h.Sum(nil))
	if prog != nil {
		prog.EndPhase()
	}
	if err := dev.Sync(); err != nil {
		return res, fmt.Errorf("syncing %s: %w", dev.path, err)
	}
	if opts.Verify {
		if prog != nil {
			prog.StartPhase("Verifying (SHA-256 read-back)", srcSize)
		}
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return res, err
		}
		if _, err := dev.file.Seek(0, io.SeekStart); err != nil {
			return res, err
		}
		dh := sha256.New()
		hr2 := &hashReader{r: io.LimitReader(dev.file, srcSize), h: dh, prog: prog}
		if _, err := io.CopyBuffer(io.Discard, hr2, buf); err != nil {
			return res, fmt.Errorf("reading back %s for verification: %w", dev.path, err)
		}
		res.DeviceSHA256 = hex.EncodeToString(dh.Sum(nil))
		if res.DeviceSHA256 != res.SourceSHA256 {
			return res, fmt.Errorf("verification failed: device SHA-256 %s != source SHA-256 %s", res.DeviceSHA256, res.SourceSHA256)
		}
		res.Verified = true
		if prog != nil {
			prog.EndPhase()
		}
	}
	rereadPartitions(dev)
	return res, nil
}
