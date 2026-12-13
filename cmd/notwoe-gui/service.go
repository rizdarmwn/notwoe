package main

// Write orchestration for the GUI: the same preflight the CLI performs in
// write_cmd.go (mode resolution, device sizing, mounted/system-disk safety,
// Windows layout), packaged so the view can confirm a summary and then run
// the write on a goroutine with progress callbacks.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/rizdarmwn/notwoe"
)

// permissionError marks failures caused by insufficient privileges on a
// path, so the GUI can offer to relaunch elevated instead of just failing.
type permissionError struct {
	path string
	err  error
}

func (e *permissionError) Error() string {
	return fmt.Sprintf("permission denied accessing %s: %v", e.path, e.err)
}

func (e *permissionError) Unwrap() error { return e.err }

// wrapPermission converts an fs.ErrPermission failure into a
// permissionError for path; other errors pass through unchanged.
func wrapPermission(path string, err error) error {
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	var pe *permissionError
	if errors.As(err, &pe) {
		return err
	}
	return &permissionError{path: path, err: err}
}

func isPermissionError(err error) bool {
	var pe *permissionError
	return errors.As(err, &pe)
}

type writeRequest struct {
	imagePath      string
	devicePath     string
	mode           string // auto, dd, windows
	partitionStyle string // gpt, mbr (windows mode)
	dataFormat     string // exfat (default) or fat32 (windows mode)
	label          string
	espSize        int64
	deviceSize     int64 // for a new/empty disk-image file
	force          bool
	forceSystem    bool
	verify         bool
}

type preparedWrite struct {
	req           writeRequest
	mode          string // resolved: dd or windows
	src           *notwoe.Source
	winOpts       notwoe.WindowsOptions
	layout        *notwoe.WindowsLayout
	winDeviceSize int64
	ddSize        int64
	resizeTo      int64
	targetExists  bool
	summary       string
}

func (p *preparedWrite) close() {
	if p.src != nil {
		_ = p.src.Close()
		p.src = nil
	}
}

// prepare resolves the mode, sizes the device and the Windows layout, and
// runs every safety check. It does not modify the target device; call
// execute (after confirmation) to write.
func prepareWrite(req writeRequest) (*preparedWrite, error) {
	mode := strings.ToLower(req.mode)
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "dd" && mode != "windows" {
		return nil, fmt.Errorf("invalid mode %q (want auto, dd or windows)", req.mode)
	}
	srcInfo, err := os.Stat(req.imagePath)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	if srcInfo.IsDir() {
		return nil, fmt.Errorf("image %s is a directory", req.imagePath)
	}

	tInfo, tErr := os.Stat(req.devicePath)
	targetExists := tErr == nil
	if targetExists && tInfo.IsDir() {
		return nil, fmt.Errorf("device %s is a directory", req.devicePath)
	}
	if targetExists && notwoe.IsCharDeviceInfo(tInfo) {
		return nil, fmt.Errorf("refusing to write to character device %s", req.devicePath)
	}
	isBlock := targetExists && notwoe.IsBlockDeviceInfo(tInfo)
	isRegular := !targetExists || tInfo.Mode().IsRegular()
	if targetExists && !isBlock && !tInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("device %s is not a regular file or block device", req.devicePath)
	}
	if targetExists && notwoe.SamePathFile(req.imagePath, req.devicePath) {
		return nil, fmt.Errorf("image and device are the same file (%s) — refusing", req.devicePath)
	}
	var prelimSize int64
	if targetExists {
		if isRegular {
			prelimSize = tInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(req.devicePath)
			if err != nil {
				return nil, wrapPermission(req.devicePath, fmt.Errorf("cannot determine size of %s: %w", req.devicePath, err))
			}
			prelimSize = sz
		}
	}

	prep := &preparedWrite{req: req, targetExists: targetExists}
	resolvedWindows := false
	if mode == "windows" || mode == "auto" {
		s, oerr := notwoe.OpenSource(req.imagePath)
		if oerr != nil {
			if mode == "auto" {
				// Not a readable ISO/UDF filesystem image: DD raw copy.
				prep.mode = "dd"
			} else {
				return nil, oerr
			}
		} else if mode == "windows" {
			prep.src = s
			resolvedWindows = true
			prep.mode = "windows"
		} else if s.Info().Windows.IsWindows {
			prep.src = s
			resolvedWindows = true
			prep.mode = "windows"
		} else {
			_ = s.Close()
			prep.mode = "dd"
		}
	}
	if prep.mode == "" {
		prep.mode = "dd"
	}

	winOpts := notwoe.WindowsOptions{
		PartitionStyle: req.partitionStyle,
		DataFormat:     req.dataFormat,
		Label:          req.label,
		ESPSize:        req.espSize,
		Force:          req.force,
		Verify:         req.verify,
		VolumeID:       notwoe.RandomVolumeID(),
	}
	prep.winOpts = winOpts

	if resolvedWindows {
		switch {
		case isBlock:
			// Physical device size is authoritative; the device-size
			// field (pre-filled with a suggestion for new files) is ignored.
			prep.winDeviceSize = prelimSize
		case isRegular && targetExists && prelimSize > 0:
			// An existing file's size is authoritative; the device-size
			// field (pre-filled with a suggestion) only grows it when
			// Force is on and the requested size is larger.
			if req.deviceSize > prelimSize && req.force {
				prep.winDeviceSize = req.deviceSize
				prep.resizeTo = req.deviceSize
			} else {
				prep.winDeviceSize = prelimSize
			}
		case isRegular && req.deviceSize > 0:
			prep.winDeviceSize = req.deviceSize
			prep.resizeTo = req.deviceSize
		default:
			prep.close()
			return nil, fmt.Errorf("windows mode needs a sized target: pre-create the disk image file at the desired size, or set a device size")
		}
		layout, err := notwoe.ComputeWindowsLayout(prep.src, prep.winDeviceSize, winOpts)
		if err != nil {
			prep.close()
			return nil, err
		}
		prep.layout = layout
	} else {
		var ddSize int64
		if srcInfo.Mode().IsRegular() {
			ddSize = srcInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(req.imagePath)
			if err != nil {
				return nil, wrapPermission(req.imagePath, err)
			}
			ddSize = sz
		}
		prep.ddSize = ddSize
		switch {
		case isBlock:
			if ddSize > prelimSize {
				return nil, fmt.Errorf("image (%s) is larger than device %s (%s)", notwoe.FormatBytes(ddSize), req.devicePath, notwoe.FormatBytes(prelimSize))
			}
		case isRegular && targetExists && prelimSize >= ddSize && prelimSize > 0:
			// Existing file already fits the image; its size is
			// authoritative and the device-size suggestion is ignored.
			prep.resizeTo = 0
		case isRegular && req.deviceSize > 0:
			if req.deviceSize < ddSize {
				return nil, fmt.Errorf("device size %s is smaller than the image (%s)", notwoe.FormatBytes(req.deviceSize), notwoe.FormatBytes(ddSize))
			}
			prep.resizeTo = req.deviceSize
		case isRegular:
			if targetExists && prelimSize > 0 && !req.force {
				return nil, fmt.Errorf("disk image file %s (%s) is smaller than the image (%s); enable Force to resize it", req.devicePath, notwoe.FormatBytes(prelimSize), notwoe.FormatBytes(ddSize))
			}
			prep.resizeTo = ddSize
		}
		prep.winDeviceSize = ddSize
	}

	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			prep.close()
			return nil, err
		}
	}
	prep.summary = prep.buildSummary(srcInfo.Size())
	return prep, nil
}

func (p *preparedWrite) buildSummary(imageSize int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "WARNING: ALL DATA ON %s WILL BE WIPED CLEAN.\n\n", p.req.devicePath)
	fmt.Fprintf(&b, "Image:  %s (%s)\n", p.req.imagePath, notwoe.FormatBytes(imageSize))
	fmt.Fprintf(&b, "Device: %s\n", p.req.devicePath)
	fmt.Fprintf(&b, "Mode:   %s\n", p.mode)
	if p.mode == "windows" {
		dataFmt := "exFAT"
		if p.layout.DataFormat == "fat32" {
			dataFmt = "FAT32"
		}
		fmt.Fprintf(&b, "Format: ESP FAT32 + data %s\n", dataFmt)
		fmt.Fprintf(&b, "Partitions: %s, ESP %s + data %s (device %s)\n",
			p.layout.Style, notwoe.FormatBytes(p.layout.ESPSizeBytes),
			notwoe.FormatBytes(int64(p.layout.DataSectors)*512), notwoe.FormatBytes(p.winDeviceSize))
		fmt.Fprintf(&b, "Label:  %s\n", p.layout.Label)
		if !p.src.Info().Windows.IsWindows {
			b.WriteString("WARNING: image was not detected as a Windows installation medium (forced)\n")
		}
	} else {
		b.WriteString("Format: raw image copy (no filesystem created)\n")
		fmt.Fprintf(&b, "Bytes:  %s (raw copy to start of device)\n", notwoe.FormatBytes(p.winDeviceSize))
	}
	fmt.Fprintf(&b, "Verify: %v (SHA-256 read-back)", p.req.verify)
	return b.String()
}

// execute opens the target (creating/resizing a disk-image file if the
// plan says so) and performs the write. It closes the prepared source.
func (p *preparedWrite) execute(prog *notwoe.ProgressReporter) (string, error) {
	defer p.close()
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, !p.targetExists)
	if err != nil {
		return "", wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	if dev.IsRegular() && p.resizeTo > 0 && p.resizeTo != dev.Size() {
		if err := dev.ResizeRegular(p.resizeTo); err != nil {
			return "", fmt.Errorf("resizing %s: %w", p.req.devicePath, err)
		}
	}
	if p.mode == "windows" {
		if dev.Size() != p.winDeviceSize {
			if _, err := notwoe.ComputeWindowsLayout(p.src, dev.Size(), p.winOpts); err != nil {
				return "", err
			}
		}
		p.winOpts.Progress = prog
		res, err := notwoe.WriteWindowsImage(p.src, dev, p.winOpts)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Done. Wrote Windows image to %s (%s).\n", p.req.devicePath, res.PartitionStyle)
		for _, part := range res.Partitions {
			var name string
			if res.PartitionStyle == "gpt" {
				name = fmt.Sprintf("%s (%s)", part.Name, part.TypeGUID.String())
			} else {
				name = fmt.Sprintf("%s (type 0x%02x)", part.Name, part.TypeByte)
			}
			fmt.Fprintf(&b, "Partition %d: %s, %s at LBA %d\n", part.Number, name, notwoe.FormatBytes(int64(part.SectorCount)*512), part.StartSector)
		}
		if res.InstallImage != "" {
			fmt.Fprintf(&b, "Install image: %s sha256:%s\n", res.InstallImage, res.InstallSHA256)
		}
		if res.Verified {
			b.WriteString("Verification: SHA-256 read-back OK")
		}
		return b.String(), nil
	}
	res, err := notwoe.WriteDDImage(p.req.imagePath, dev, notwoe.DDOptions{Verify: p.req.verify, Progress: prog})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Done. Wrote %s to %s (DD mode).\n", notwoe.FormatBytes(res.BytesWritten), p.req.devicePath)
	fmt.Fprintf(&b, "Source SHA-256: %s\n", res.SourceSHA256)
	if res.Verified {
		fmt.Fprintf(&b, "Device SHA-256: %s (verified)", res.DeviceSHA256)
	}
	return b.String(), nil
}
