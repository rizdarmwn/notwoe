package main

// Windows mode (Rufus "standard installation" style):
//   - Partition 1: FAT32 EFI System Partition with the UEFI/BIOS boot files
//     extracted from the ISO (efi/, boot/, bootmgr*, sources/boot.wim).
//   - Partition 2: exFAT data partition with the full ISO contents
//     (install.wim/install.esd intact; exFAT has no 4 GiB file limit, so no
//     WIM splitting is needed the way a single-FAT32 layout would require).
//   - GPT (default, UEFI) or MBR partition table, written last.
//
// Legacy BIOS booting needs proprietary Microsoft MBR/VBR boot code which
// notwoe does not embed; Windows mode therefore targets UEFI firmware.

import (
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

type windowsOptions struct {
	PartitionStyle string // "gpt" (default) or "mbr"
	Label          string
	ESPSize        int64 // bytes; 0 = auto (min 256 MiB)
	Force          bool  // allow images that do not look like Windows install media
	Verify         bool
	Progress       *progressReporter
	VolumeID       uint32
	DiskGUID       guid
}

type windowsResult struct {
	PartitionStyle string
	Partitions     []partitionSpec
	ESPBytes       int64
	DataBytes      int64
	InstallImage   string
	InstallSHA256  string
	Verified       bool
	Label          string
}

func randomGUID() guid {
	var g guid
	if _, err := cryptorand.Read(g[:]); err != nil {
		panic(fmt.Errorf("crypto/rand: %w", err))
	}
	g[6] = (g[6] & 0x0F) | 0x40
	g[8] = (g[8] & 0x3F) | 0x80
	return g
}

func randomVolumeID() uint32 {
	var b [4]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		panic(fmt.Errorf("crypto/rand: %w", err))
	}
	return binary.LittleEndian.Uint32(b[:])
}

type fileTracker struct {
	h io.Writer // hash.Hash, set when Open is called
}

func trackedPlanFiles(src *source, files []SourceFile) ([]planFile, map[string]*fileTracker) {
	trackers := map[string]*fileTracker{}
	var out []planFile
	for _, sf := range files {
		pf := planFile{Path: sf.Path, Size: sf.Size, IsDir: sf.IsDir, ModTime: sf.ModTime}
		key := strings.ToLower(sf.Path)
		if !sf.IsDir {
			tr := &fileTracker{}
			trackers[key] = tr
			captured := sf
			capturedTr := tr
			pf.Open = func() (io.ReadCloser, error) {
				rc, err := src.Open(captured)
				if err != nil {
					return nil, err
				}
				h := sha256.New()
				capturedTr.h = h
				return &teeReadCloser{r: io.TeeReader(rc, h), c: rc}, nil
			}
		}
		out = append(out, pf)
	}
	return out, trackers
}

type teeReadCloser struct {
	r io.Reader
	c io.Closer
}

func (t *teeReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *teeReadCloser) Close() error               { return t.c.Close() }

func trackerHashes(trackers map[string]*fileTracker) map[string]string {
	out := map[string]string{}
	for k, tr := range trackers {
		if tr.h != nil {
			if hh, ok := tr.h.(interface{ Sum([]byte) []byte }); ok {
				out[k] = hex.EncodeToString(hh.Sum(nil))
			}
		}
	}
	return out
}

func sumFileSizes(files []SourceFile) int64 {
	var n int64
	for _, f := range files {
		if !f.IsDir {
			n += f.Size
		}
	}
	return n
}

// windowsLayout is a preflight computation shared by the CLI (for the
// confirmation summary / device sizing) and writeWindowsImage.
type windowsLayout struct {
	label        string
	espFiles     []SourceFile
	espSizeBytes int64
	espSectors   uint64
	dataSectors  uint64
	dataStart    uint64
	firstStart   uint64
	espRequired  int64
	dataRequired int64
	totalSectors uint64
	style        string
}

func computeWindowsLayout(src *source, deviceSize int64, opts windowsOptions) (*windowsLayout, error) {
	style := strings.ToLower(opts.PartitionStyle)
	if style == "" {
		style = "gpt"
	}
	if style != "gpt" && style != "mbr" {
		return nil, fmt.Errorf("invalid partition style %q (want gpt or mbr)", opts.PartitionStyle)
	}
	win := src.info.Windows
	if !win.IsWindows && !opts.Force {
		return nil, fmt.Errorf("image does not look like a Windows installation medium (install image: %q, UEFI boot file: %q, boot.wim: %q); pass --force to override, or use --mode dd", win.InstallImage, win.UEFIBootFile, win.BootWimFile)
	}
	label := sanitizeLabel(opts.Label, 11)
	if label == "" {
		label = sanitizeLabel(src.info.VolumeID, 11)
	}
	if label == "" {
		label = "NOTWOE"
	}
	espFiles := espFilesForWindows(src.Files())
	if len(espFiles) == 0 && !opts.Force {
		return nil, fmt.Errorf("no UEFI boot files (efi/) found in image; cannot create a bootable Windows USB in windows mode (use --mode dd)")
	}
	// Plans for sizing (readers not invoked by planners).
	espPlans, _ := trackedPlanFiles(src, espFiles)
	espPlan, err := planFAT32(espPlans, fat32Options{Label: label, VolumeID: opts.VolumeID, AllowSmall: deviceSize > 0 && deviceSize < 512<<20})
	if err != nil {
		return nil, fmt.Errorf("planning ESP: %w", err)
	}
	dataPlans, _ := trackedPlanFiles(src, src.Files())
	dataPlan, err := planEXFAT(dataPlans, exfatOptions{Label: label, VolumeID: opts.VolumeID})
	if err != nil {
		return nil, fmt.Errorf("planning data partition: %w", err)
	}
	espRequired := espPlan.requiredBytes()
	dataRequired := dataPlan.requiredBytes()

	if deviceSize <= 0 {
		return nil, fmt.Errorf("device size unknown; for a new/empty regular file pass --device-size")
	}
	totalSectors := uint64(deviceSize) / 512
	if style == "mbr" && totalSectors > 0xFFFFFFFF {
		return nil, fmt.Errorf("device larger than 2 TiB cannot use MBR; use --partition-style gpt")
	}
	const firstStart = uint64(2048) // 1 MiB alignment
	var espSize int64
	if opts.ESPSize > 0 {
		espSize = opts.ESPSize
		if espSize < espRequired {
			return nil, fmt.Errorf("--esp-size %s is too small: ESP contents need at least %s", formatBytes(espSize), formatBytes(espRequired))
		}
	} else {
		overhead := int64(40 << 20)
		availForESP := deviceSize - dataRequired - overhead
		minESP := min(int64(256<<20), availForESP)
		minESP = max(minESP, espRequired)
		espSize = alignUpInt64(maxInt64(espRequired, minESP), 1<<20)
	}
	espSectors := uint64(espSize) / 512
	espSize = int64(espSectors * 512)
	dataStart := alignUpUint64(firstStart+espSectors, 2048)
	var avail uint64
	if style == "gpt" {
		if totalSectors <= 33 {
			return nil, fmt.Errorf("device too small (%s)", formatBytes(deviceSize))
		}
		avail = (totalSectors - 33) - dataStart
	} else {
		if totalSectors <= dataStart {
			return nil, fmt.Errorf("device too small (%s)", formatBytes(deviceSize))
		}
		avail = totalSectors - dataStart
	}
	dataSectors := avail &^ 2047 // align down to 1 MiB
	if int64(dataSectors*512) < dataRequired {
		return nil, fmt.Errorf("device too small: Windows mode needs at least %s (ESP %s + data %s) but device is %s",
			formatBytes(espSize+dataRequired), formatBytes(espSize), formatBytes(dataRequired), formatBytes(deviceSize))
	}
	return &windowsLayout{
		label:        label,
		espFiles:     espFiles,
		espSizeBytes: espSize,
		espSectors:   espSectors,
		dataSectors:  dataSectors,
		dataStart:    dataStart,
		firstStart:   firstStart,
		espRequired:  espRequired,
		dataRequired: dataRequired,
		totalSectors: totalSectors,
		style:        style,
	}, nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// writeWindowsImage performs the full Windows-mode write (plans recomputed
// internally so trackers capture hashes; layout preflighted first).
func writeWindowsImage(src *source, dev *blockDevice, opts windowsOptions) (windowsResult, error) {
	var res windowsResult
	if opts.VolumeID == 0 {
		opts.VolumeID = randomVolumeID()
	}
	layout, err := computeWindowsLayout(src, dev.Size(), opts)
	if err != nil {
		return res, err
	}
	res.Label = layout.label
	res.PartitionStyle = layout.style
	res.ESPBytes = sumFileSizes(layout.espFiles)
	res.DataBytes = sumFileSizes(src.Files())

	espPlans, espTrackers := trackedPlanFiles(src, layout.espFiles)
	dataPlans, dataTrackers := trackedPlanFiles(src, src.Files())
	espPlan, err := planFAT32(espPlans, fat32Options{Label: layout.label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20})
	if err != nil {
		return res, err
	}
	dataPlan, err := planEXFAT(dataPlans, exfatOptions{Label: layout.label, VolumeID: opts.VolumeID})
	if err != nil {
		return res, err
	}
	prog := opts.Progress
	if prog != nil {
		total := res.ESPBytes + res.DataBytes
		if opts.Verify {
			total += res.ESPBytes + res.DataBytes
		}
		prog.SetTotal(total)
		prog.StartPhase("Writing EFI system partition (FAT32)", res.ESPBytes)
	}
	if err := writeFAT32(dev, int64(layout.firstStart*512), layout.espSectors, espPlan,
		fat32Options{Label: layout.label, VolumeID: opts.VolumeID, AllowSmall: dev.Size() > 0 && dev.Size() < 512<<20},
		addProgress(prog)); err != nil {
		return res, fmt.Errorf("writing ESP partition: %w", err)
	}
	if prog != nil {
		prog.EndPhase()
		prog.StartPhase("Writing data partition (exFAT)", res.DataBytes)
	}
	if err := writeEXFAT(dev, int64(layout.dataStart*512), layout.dataSectors, dataPlan,
		exfatOptions{Label: layout.label, VolumeID: opts.VolumeID}, addProgress(prog)); err != nil {
		return res, fmt.Errorf("writing data partition: %w", err)
	}
	if prog != nil {
		prog.EndPhase()
	}
	// Partition table last.
	parts := buildPartitionSpecs(layout)
	res.Partitions = parts
	if layout.style == "gpt" {
		diskGUID := opts.DiskGUID
		if diskGUID == (guid{}) {
			diskGUID = randomGUID()
		}
		if err := writeGPT(dev, layout.totalSectors, diskGUID, parts); err != nil {
			return res, err
		}
	} else {
		if err := writeMBR(dev, parts, opts.VolumeID); err != nil {
			return res, err
		}
	}
	if err := dev.Sync(); err != nil {
		return res, fmt.Errorf("syncing device: %w", err)
	}
	rereadPartitions(dev)

	espHashes := trackerHashes(espTrackers)
	dataHashes := trackerHashes(dataTrackers)
	if inst := src.info.Windows.InstallImage; inst != "" {
		res.InstallImage = inst
		res.InstallSHA256 = dataHashes[strings.ToLower(inst)]
	}

	if opts.Verify {
		if prog != nil {
			prog.StartPhase("Verifying EFI system partition", res.ESPBytes)
		}
		if err := verifyFATPartition(dev, int64(layout.firstStart*512), espHashes, prog); err != nil {
			return res, err
		}
		if prog != nil {
			prog.EndPhase()
			prog.StartPhase("Verifying data partition", res.DataBytes)
		}
		if err := verifyEXFATPartition(dev, int64(layout.dataStart*512), dataHashes, prog); err != nil {
			return res, err
		}
		if prog != nil {
			prog.EndPhase()
		}
		res.Verified = true
	}
	return res, nil
}

func addProgress(p *progressReporter) func(int64) {
	if p == nil {
		return nil
	}
	return p.Add
}

func buildPartitionSpecs(l *windowsLayout) []partitionSpec {
	var p1, p2 partitionSpec
	if l.style == "gpt" {
		p1 = partitionSpec{
			Number: 1, Name: "EFI System", TypeGUID: guidESPSys, UniqueGUID: randomGUID(),
			StartSector: l.firstStart, SectorCount: l.espSectors,
		}
		p2 = partitionSpec{
			Number: 2, Name: l.label, TypeGUID: guidBasicData, UniqueGUID: randomGUID(),
			StartSector: l.dataStart, SectorCount: l.dataSectors,
		}
	} else {
		p1 = partitionSpec{
			Number: 1, Name: "EFI System", TypeByte: 0xEF, Bootable: true,
			StartSector: l.firstStart, SectorCount: l.espSectors,
		}
		p2 = partitionSpec{
			Number: 2, Name: l.label, TypeByte: 0x07,
			StartSector: l.dataStart, SectorCount: l.dataSectors,
		}
	}
	return []partitionSpec{p1, p2}
}

func verifyFATPartition(dev *blockDevice, offset int64, expected map[string]string, prog *progressReporter) error {
	fr, err := openFAT32(dev, offset)
	if err != nil {
		return fmt.Errorf("verifying ESP: %w", err)
	}
	entries, err := fr.ListFiles()
	if err != nil {
		return fmt.Errorf("verifying ESP: %w", err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		key := strings.ToLower(e.Path)
		want, ok := expected[key]
		if !ok {
			return fmt.Errorf("verifying ESP: unexpected file %s", e.Path)
		}
		seen[key] = true
		rc, err := fr.Open(e)
		if err != nil {
			return fmt.Errorf("verifying ESP: %w", err)
		}
		h := sha256.New()
		_, err = io.CopyBuffer(&hashWriter{h: h, prog: prog}, rc, make([]byte, 1<<18))
		rc.Close()
		if err != nil {
			return fmt.Errorf("verifying ESP: reading %s: %w", e.Path, err)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != want {
			return fmt.Errorf("verifying ESP: %s hash mismatch (got %s want %s)", e.Path, got, want)
		}
	}
	for key := range expected {
		if !seen[key] {
			return fmt.Errorf("verifying ESP: missing file %s", key)
		}
	}
	return nil
}

func verifyEXFATPartition(dev *blockDevice, offset int64, expected map[string]string, prog *progressReporter) error {
	er, err := openEXFAT(dev, offset)
	if err != nil {
		return fmt.Errorf("verifying data partition: %w", err)
	}
	entries, err := er.ListFiles()
	if err != nil {
		return fmt.Errorf("verifying data partition: %w", err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir {
			continue
		}
		key := strings.ToLower(e.Path)
		want, ok := expected[key]
		if !ok {
			return fmt.Errorf("verifying data partition: unexpected file %s", e.Path)
		}
		seen[key] = true
		rc, err := er.Open(e)
		if err != nil {
			return fmt.Errorf("verifying data partition: %w", err)
		}
		h := sha256.New()
		_, err = io.CopyBuffer(&hashWriter{h: h, prog: prog}, rc, make([]byte, 1<<18))
		rc.Close()
		if err != nil {
			return fmt.Errorf("verifying data partition: reading %s: %w", e.Path, err)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != want {
			return fmt.Errorf("verifying data partition: %s hash mismatch (got %s want %s)", e.Path, got, want)
		}
	}
	for key := range expected {
		if !seen[key] {
			return fmt.Errorf("verifying data partition: missing file %s", key)
		}
	}
	return nil
}

type hashWriter struct {
	h    io.Writer
	prog *progressReporter
}

func (w *hashWriter) Write(p []byte) (int, error) {
	n, err := w.h.Write(p)
	if w.prog != nil {
		w.prog.Add(int64(n))
	}
	return n, err
}
