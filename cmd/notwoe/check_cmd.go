package main

import (
	"fmt"
	"io"
	"os"

	"github.com/rizdarmwn/notwoe"
)

const checkUsage = `Usage: notwoe check --device <dev> [flags]
Runs a destructive bad-block/flash-integrity check: position-dependent
test patterns are written to the whole device and read back, per pass.
This overwrites everything on the device.
`

func runCheck(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var device string
	var passes int
	var force, forceSystem, yes bool
	fs := newFlagSet("check", stderr, checkUsage)
	fs.StringVar(&device, "device", "", "block device or disk-image file to check")
	fs.StringVar(&device, "d", "", "block device or disk-image file to check")
	fs.IntVar(&passes, "passes", 1, "write/read-back passes (1-8)")
	fs.BoolVar(&force, "force", false, "allow checking a mounted device")
	fs.BoolVar(&forceSystem, "force-system-disk", false, "allow checking the disk containing '/'")
	fs.BoolVar(&yes, "yes", false, "skip confirmation prompt")
	fs.BoolVar(&yes, "y", false, "skip confirmation prompt")
	if helpRequested(args) {
		return printFlagHelp(fs, stdout)
	}
	if err := parseFlagSet(fs, args); err != nil {
		return parseErrCode(err)
	}
	if device == "" {
		fmt.Fprintln(stderr, "notwoe: --device is required")
		fs.Usage()
		return 2
	}
	if passes < 1 || passes > 8 {
		fmt.Fprintf(stderr, "notwoe: invalid --passes %d (want 1-8)\n", passes)
		return 2
	}
	tInfo, err := os.Stat(device)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: device: %v\n", err)
		return 1
	}
	if tInfo.IsDir() {
		fmt.Fprintf(stderr, "notwoe: device %s is a directory\n", device)
		return 1
	}
	if notwoe.IsCharDeviceInfo(tInfo) {
		fmt.Fprintf(stderr, "notwoe: refusing to check character device %s\n", device)
		return 1
	}
	isBlock := notwoe.IsBlockDeviceInfo(tInfo)
	if !isBlock && !tInfo.Mode().IsRegular() {
		fmt.Fprintf(stderr, "notwoe: device %s is not a regular file or block device\n", device)
		return 1
	}
	size := tInfo.Size()
	if isBlock {
		if err := notwoe.CheckDeviceSafety(device, false, force, forceSystem); err != nil {
			fmt.Fprintf(stderr, "notwoe: %v\n", err)
			return 1
		}
		sz, err := notwoe.ProbeDeviceSize(device)
		if err != nil {
			fmt.Fprintf(stderr, "notwoe: cannot determine size of %s: %v\n", device, err)
			printPermissionHint(stderr, err, "check", args)
			return 1
		}
		size = sz
		if err := checkPhysicalWritable(device); err != nil {
			fmt.Fprintf(stderr, "notwoe: cannot open %s for writing: %v\n", device, err)
			printPermissionHint(stderr, err, "check", args)
			return 1
		}
	}
	if size <= 0 {
		fmt.Fprintf(stderr, "notwoe: device %s has size %d\n", device, size)
		return 1
	}

	fmt.Fprintf(stdout, "notwoe check\n")
	fmt.Fprintf(stdout, "  Device: %s (%s)\n", device, notwoe.FormatBytes(size))
	fmt.Fprintf(stdout, "  Passes: %d\n", passes)
	fmt.Fprintln(stdout, "  WARNING: THIS OVERWRITES THE ENTIRE DEVICE WITH TEST PATTERNS.")
	if !yes {
		if !confirmOverwrite(stdin, stderr) {
			return 1
		}
	}

	dev, err := notwoe.OpenBlockDevice(device, false)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		printPermissionHint(stderr, err, "check", args)
		return 1
	}
	defer dev.Close()
	tty := false
	if ef, ok := stderr.(*os.File); ok {
		tty = notwoe.IsTerminalFile(ef)
	}
	prog := notwoe.NewProgress(stderr, tty, 0)
	res, err := notwoe.CheckFlashIntegrity(dev, notwoe.IntegrityOptions{Passes: passes, Progress: prog})
	prog.Finish()
	fmt.Fprintf(stdout, "\n%s\n", res.Summary())
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	return 0
}
