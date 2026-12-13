package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

const writeUsage = `Usage: notwoe write --image <iso> --device <dev> [--mode auto|dd|windows] [flags]
`

type writeFlags struct {
	image, device, mode, partitionStyle, label string
	espSizeStr, deviceSizeStr                  string
	force, forceSystem, yes, skipVerify        bool
	allowNonWindows                            bool
}

func runWrite(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var fl writeFlags
	fs := newFlagSet("write", stderr, writeUsage)
	fs.StringVar(&fl.image, "image", "", "source ISO/image path")
	fs.StringVar(&fl.image, "i", "", "source ISO/image path")
	fs.StringVar(&fl.device, "device", "", "target block device or disk image file")
	fs.StringVar(&fl.device, "d", "", "target block device or disk image file")
	fs.StringVar(&fl.mode, "mode", "auto", "auto|dd|windows")
	fs.StringVar(&fl.partitionStyle, "partition-style", "gpt", "gpt|mbr (windows mode)")
	fs.StringVar(&fl.partitionStyle, "partition", "gpt", "gpt|mbr (windows mode)")
	fs.StringVar(&fl.label, "label", "", "volume label")
	fs.StringVar(&fl.espSizeStr, "esp-size", "", "EFI system partition size, e.g. 512MiB")
	fs.StringVar(&fl.deviceSizeStr, "device-size", "", "size for a new/empty disk image file, e.g. 16GiB")
	fs.BoolVar(&fl.force, "force", false, "allow mounted devices / resizing / non-Windows images")
	fs.BoolVar(&fl.forceSystem, "force-system-disk", false, "allow overwriting the system disk")
	fs.BoolVar(&fl.yes, "yes", false, "skip confirmation prompt")
	fs.BoolVar(&fl.yes, "y", false, "skip confirmation prompt")
	fs.BoolVar(&fl.skipVerify, "skip-verify", false, "skip SHA-256 verification")
	fs.BoolVar(&fl.allowNonWindows, "allow-non-windows", false, "windows mode: allow images that are not Windows install media")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fl.image == "" || fl.device == "" {
		fmt.Fprintln(stderr, "notwoe: --image and --device are required")
		fs.Usage()
		return 2
	}
	mode := strings.ToLower(fl.mode)
	if mode != "auto" && mode != "dd" && mode != "windows" {
		fmt.Fprintf(stderr, "notwoe: invalid --mode %q (want auto, dd or windows)\n", fl.mode)
		return 2
	}
	var espSize, deviceSizeFlag int64
	if fl.espSizeStr != "" {
		v, err := parseSize(fl.espSizeStr)
		if err != nil || v <= 0 {
			fmt.Fprintf(stderr, "notwoe: invalid --esp-size %q\n", fl.espSizeStr)
			return 2
		}
		espSize = v
	}
	if fl.deviceSizeStr != "" {
		v, err := parseSize(fl.deviceSizeStr)
		if err != nil || v <= 0 {
			fmt.Fprintf(stderr, "notwoe: invalid --device-size %q\n", fl.deviceSizeStr)
			return 2
		}
		deviceSizeFlag = v
	}

	// --- source preflight ---
	srcInfo, err := os.Stat(fl.image)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: image: %v\n", err)
		return 1
	}
	if srcInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: image %s is a directory\n", fl.image)
		return 1
	}

	// --- target preflight (no writes yet) ---
	tInfo, tErr := os.Stat(fl.device)
	targetExists := tErr == nil
	if targetExists && tInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: device %s is a directory\n", fl.device)
		return 1
	}
	if targetExists && isCharDeviceInfo(tInfo) {
		fmt.Fprintf(stderr, "notwoe: refusing to write to character device %s\n", fl.device)
		return 1
	}
	isBlock := targetExists && isBlockDeviceInfo(tInfo)
	isRegular := !targetExists || tInfo.Mode().IsRegular()
	if targetExists && !isBlock && !tInfo.Mode().IsRegular() {
		fmt.Fprintf(stderr, "notwoe: device %s is not a regular file or block device\n", fl.device)
		return 1
	}
	if targetExists && samePathFile(fl.image, fl.device) {
		fmt.Fprintf(stderr, "notwoe: image and device are the same file (%s) — refusing", fl.device)
		return 1
	}
	var prelimSize int64
	if targetExists {
		if isRegular {
			prelimSize = tInfo.Size()
		} else {
			sz, err := probeDeviceSize(fl.device)
			if err != nil {
				fmt.Fprintf(stderr, "notwoe: cannot determine size of %s: %v\n", fl.device, err)
				return 1
			}
			prelimSize = sz
		}
	}

	// --- resolve mode ---
	resolved := mode
	var src *source
	resolvedWindows := false
	if mode == "windows" || mode == "auto" {
		s, oerr := openSource(fl.image)
		if oerr != nil {
			if mode == "auto" {
				// Not a readable ISO/UDF filesystem image: DD raw copy
				// (e.g. a raw .img) is the Caligula behaviour.
				resolved = "dd"
			} else {
				fmt.Fprintf(stderr, "notwoe: %v\n", oerr)
				return 1
			}
		} else if mode == "windows" {
			src = s
			resolvedWindows = true
			resolved = "windows"
		} else if s.info.Windows.IsWindows {
			src = s
			resolvedWindows = true
			resolved = "windows"
		} else {
			// auto + non-Windows ISO => DD mode.
			s.Close()
			resolved = "dd"
		}
	}
	if src != nil {
		defer src.Close()
	}

	verify := !fl.skipVerify
	winOpts := windowsOptions{
		PartitionStyle: fl.partitionStyle,
		Label:          fl.label,
		ESPSize:        espSize,
		Force:          fl.force || fl.allowNonWindows,
		Verify:         verify,
		VolumeID:       randomVolumeID(),
	}
	var layout *windowsLayout
	var resizeTo int64
	var winDeviceSize int64

	if resolvedWindows {
		// Determine device size for layout.
		switch {
		case isBlock:
			if deviceSizeFlag > 0 {
				fmt.Fprintln(stderr, "notwoe: --device-size does not apply to block devices")
				return 2
			}
			winDeviceSize = prelimSize
		case isRegular && targetExists && prelimSize > 0:
			if deviceSizeFlag > 0 && deviceSizeFlag != prelimSize {
				if deviceSizeFlag > prelimSize && fl.force {
					winDeviceSize = deviceSizeFlag
					resizeTo = deviceSizeFlag
				} else {
					fmt.Fprintf(stderr, "notwoe: --device-size %s differs from existing file size %s (pass --force to resize up)\n", formatBytes(deviceSizeFlag), formatBytes(prelimSize))
					return 1
				}
			} else {
				winDeviceSize = prelimSize
			}
		case isRegular && deviceSizeFlag > 0:
			winDeviceSize = deviceSizeFlag
			resizeTo = deviceSizeFlag
		default:
			fmt.Fprintln(stderr, "notwoe: windows mode needs a sized target: pre-create the disk image file at the desired size, or pass --device-size")
			return 1
		}
		l, err := computeWindowsLayout(src, winDeviceSize, winOpts)
		if err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		layout = l
	} else {
		// DD mode sizing.
		var ddSize int64
		if srcInfo.Mode().IsRegular() {
			ddSize = srcInfo.Size()
		} else {
			sz, err := probeDeviceSize(fl.image)
			if err != nil {
				fmt.Fprintf(stderr, "notwoe: cannot determine image size: %v\n", err)
				return 1
			}
			ddSize = sz
		}
		switch {
		case isBlock:
			if deviceSizeFlag > 0 {
				fmt.Fprintln(stderr, "notwoe: --device-size does not apply to block devices")
				return 2
			}
			if ddSize > prelimSize {
				fmt.Fprintf(stderr, "notwoe: image (%s) is larger than device %s (%s)\n", formatBytes(ddSize), fl.device, formatBytes(prelimSize))
				return 1
			}
		case isRegular && targetExists && prelimSize >= ddSize && prelimSize > 0:
			if deviceSizeFlag > 0 && deviceSizeFlag != prelimSize {
				fmt.Fprintf(stderr, "notwoe: --device-size %s differs from existing file size %s\n", formatBytes(deviceSizeFlag), formatBytes(prelimSize))
				return 1
			}
		case isRegular && deviceSizeFlag > 0:
			if deviceSizeFlag < ddSize {
				fmt.Fprintf(stderr, "notwoe: --device-size %s is smaller than the image (%s)\n", formatBytes(deviceSizeFlag), formatBytes(ddSize))
				return 1
			}
			resizeTo = deviceSizeFlag
		case isRegular:
			if targetExists && prelimSize > 0 && !fl.force {
				fmt.Fprintf(stderr, "notwoe: disk image file %s (%s) is smaller than the image (%s); pass --force to resize it\n", fl.device, formatBytes(prelimSize), formatBytes(ddSize))
				return 1
			}
			resizeTo = ddSize
		}
		winDeviceSize = ddSize
	}

	// --- mounted / system-disk safety ---
	if isBlock {
		if err := checkDeviceSafety(fl.device, false, fl.force, fl.forceSystem); err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
	}

	// --- confirmation summary ---
	fmt.Fprintf(stdout, "notwoe write\n")
	fmt.Fprintf(stdout, "  Image:  %s (%s)\n", fl.image, formatBytes(srcInfo.Size()))
	fmt.Fprintf(stdout, "  Device: %s%s\n", fl.device, map[bool]string{true: " (new disk image file)", false: ""}[!targetExists])
	fmt.Fprintf(stdout, "  Mode:   %s\n", resolved)
	if resolvedWindows {
		fmt.Fprintf(stdout, "  Partitions: %s, ESP %s + data %s (device %s)\n", layout.style, formatBytes(layout.espSizeBytes), formatBytes(int64(layout.dataSectors)*512), formatBytes(winDeviceSize))
		fmt.Fprintf(stdout, "  Label:  %s\n", layout.label)
		if !src.info.Windows.IsWindows {
			fmt.Fprintln(stdout, "  WARNING: image was not detected as a Windows installation medium (forced)")
		}
	} else {
		fmt.Fprintf(stdout, "  Bytes:  %s (raw copy to start of device)\n", formatBytes(winDeviceSize))
	}
	fmt.Fprintf(stdout, "  Verify: %v (SHA-256 read-back)\n", verify)
	fmt.Fprintln(stdout, "  WARNING: all data on the target device will be overwritten.")
	if !fl.yes {
		fmt.Fprint(stderr, "Type YES to continue: ")
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		if strings.TrimSpace(line) != "YES" {
			fmt.Fprintln(stderr, "aborted")
			return 1
		}
	}

	// --- open target ---
	dev, err := openBlockDevice(fl.device, !targetExists)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	defer dev.Close()
	if dev.isRegular && resizeTo > 0 && resizeTo != dev.Size() {
		if err := dev.resizeRegular(resizeTo); err != nil {
			fmt.Fprintf(stderr, "notwoe: resizing %s: %v\n", fl.device, err)
			return 1
		}
	}
	tty := false
	if ef, ok := stderr.(*os.File); ok {
		tty = isTerminalFile(ef)
	}
	prog := newProgress(stderr, tty, 0)

	if resolvedWindows {
		// Re-validate the layout against the authoritative opened size.
		// writeWindowsImage recomputes its own plan; this preflight fails
		// early with a clear error if the probed size was wrong.
		if dev.Size() != winDeviceSize {
			if _, err := computeWindowsLayout(src, dev.Size(), winOpts); err != nil {
				fmt.Fprintf(stderr, "notwoe: %v\n", err)
				return 1
			}
		}
		winOpts.Progress = prog
		res, err := writeWindowsImage(src, dev, winOpts)
		prog.Finish()
		if err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "\nDone. Wrote %s image to %s in windows mode (%s).\n", formatBytes(res.DataBytes), fl.device, res.PartitionStyle)
		for _, p := range res.Partitions {
			var tname string
			if res.PartitionStyle == "gpt" {
				tname = fmt.Sprintf("%s (%s)", p.Name, p.TypeGUID.String())
			} else {
				tname = fmt.Sprintf("%s (type 0x%02x)", p.Name, p.TypeByte)
			}
			fmt.Fprintf(stdout, "  Partition %d: %s, %s at LBA %d\n", p.Number, tname, formatBytes(int64(p.SectorCount)*512), p.StartSector)
		}
		if res.InstallImage != "" {
			fmt.Fprintf(stdout, "  Install image: %s sha256:%s\n", res.InstallImage, res.InstallSHA256)
		}
		if res.Verified {
			fmt.Fprintln(stdout, "  Verification: SHA-256 read-back OK")
		}
		return 0
	}

	res, err := writeDDImage(fl.image, dev, ddOptions{Verify: verify, Progress: prog})
	prog.Finish()
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "\nDone. Wrote %s to %s (DD mode).\n", formatBytes(res.BytesWritten), fl.device)
	fmt.Fprintf(stdout, "  Source SHA-256: %s\n", res.SourceSHA256)
	if res.Verified {
		fmt.Fprintf(stdout, "  Device SHA-256: %s (verified)\n", res.DeviceSHA256)
	}
	return 0
}
