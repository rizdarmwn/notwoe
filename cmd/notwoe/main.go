package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rizdarmwn/notwoe"
)

// notwoe — cross-platform ISO writer (CLI).
//
// Modes:
//   dd      raw sector copy (like Caligula), with SHA-256 verification
//   windows partitioned: GPT/MBR + FAT32 EFI system partition + exFAT data
//           partition containing the full Windows installation image

const usageText = `notwoe - ISO writer (cross-platform, CLI)

Usage:
  notwoe <command> [flags]

Commands:
  list                 List block devices
  info <image>         Inspect an ISO/UDF image
  write                Write an image to a device
  check                Bad-block/flash-integrity check of a device (destructive)
  repair               Rewrite a device's EFI System Partition from an image
  version              Print version
  check-update         Check GitHub for the latest stable release

Write flags:
  --image <path>        Source ISO/image (required)
  --device <path>       Target device or disk image file (required)
  --mode auto|dd|windows
                        auto (default): windows mode for Windows install
                        ISOs, DD otherwise. dd = raw copy. windows =
                        partitioned USB (UEFI).
  --partition-style gpt|mbr
                        Partition table for windows mode (default gpt)
  --layout standard|single-fat32
                        Windows mode layout (default standard)
  --boot-mode uefi|legacy
                        Boot firmware for windows mode (default uefi;
                        legacy requires --partition-style mbr)
  --data-format exfat|fat32
                        Data partition format in windows mode (default
                        exfat; fat32 cannot hold files over 4 GiB)
  --split-part-size <size>
                        Max install.swm part in single-fat32 layout
                        (default: FAT32 4 GiB-1)
  --allow-non-windows   Allow windows mode for an image that is not Windows media
  --label <text>       Volume label (default: from ISO volume id)
  --esp-size <size>     EFI system partition size e.g. 512MiB (auto by default)
  --esp-cluster-size <size>
                        ESP FAT32 cluster size e.g. 4KiB (auto by default)
  --data-cluster-size <size>
                        Data partition cluster size e.g. 32KiB (auto)
  --device-size <size>  Size for a new/empty disk image file (windows mode)
  --yes                 Skip the confirmation prompt
  --force               Allow mounted devices, resizing an existing disk
                        image file, and (windows mode) images that are not Windows media
  --force-system-disk   Allow writing to the disk containing '/'
  --skip-verify         Skip SHA-256 read-back verification
  --check-flash         Run a bad-block/flash-integrity check of the whole
                        device before writing (slow; overwrites the device,
                        then the image is written)
  --integrity-passes N  Flash check passes (default 1, max 8)

Examples:
  notwoe list
  notwoe info ubuntu.iso --files
  sudo notwoe write --image ubuntu.iso --device /dev/sdb --mode dd
  sudo notwoe write --image Win11.iso --device /dev/sdb --mode windows --yes
  notwoe write --image Win11.iso --device disk.img --mode windows --device-size 16GiB
  sudo notwoe write --image ubuntu.iso --device /dev/sdb --device /dev/sdc --mode dd --yes

Physical disks need administrator rights: prefix write, check and repair
with sudo (Linux/macOS) or use an elevated prompt (Windows). Writing to a
disk image file instead (third example) needs no USB drive and no
administrator rights. It is a good way to try the flow first.

Run 'notwoe help <command>' or 'notwoe <command> --help' for command flags.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		if len(args) > 1 {
			// `notwoe help write` prints that command's flags: the
			// discoverable spelling a first-time user reaches for.
			switch args[1] {
			case "list", "ls", "devices":
				return runList([]string{"--help"}, stdout, stderr)
			case "info":
				return runInfo([]string{"--help"}, stdout, stderr)
			case "write":
				return runWrite([]string{"--help"}, stdin, stdout, stderr)
			case "check":
				return runCheck([]string{"--help"}, stdin, stdout, stderr)
			case "repair":
				return runRepair([]string{"--help"}, stdin, stdout, stderr)
			case "check-update", "update-check":
				return runCheckUpdate([]string{"--help"}, stdout, stderr)
			case "version", "-v", "--version":
				fmt.Fprintf(stdout, "notwoe %s\n", notwoe.Version)
				return 0
			default:
				fmt.Fprintf(stderr, "notwoe: unknown command %q\n\n%s", args[1], usageText)
				return 2
			}
		}
		fmt.Fprint(stdout, usageText)
		return 0
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "notwoe %s\n", notwoe.Version)
		return 0
	case "list", "ls", "devices":
		return runList(args[1:], stdout, stderr)
	case "check-update", "update-check":
		return runCheckUpdate(args[1:], stdout, stderr)
	case "info":
		return runInfo(args[1:], stdout, stderr)
	case "check":
		return runCheck(args[1:], stdin, stdout, stderr)
	case "repair":
		return runRepair(args[1:], stdin, stdout, stderr)
	case "write":
		return runWrite(args[1:], stdin, stdout, stderr)
	default:
		if suggestion := suggestCommand(args[0]); suggestion != "" {
			fmt.Fprintf(stderr, "notwoe: unknown command %q: did you mean %q?\n\n%s", args[0], suggestion, usageText)
		} else {
			fmt.Fprintf(stderr, "notwoe: unknown command %q\n\n%s", args[0], usageText)
		}
		return 2
	}
}

// suggestCommand returns the closest known command to name (edit distance
// ≤ 2, case-insensitive), or "" when nothing is close. A typo should cost
// a second, not a full usage wall to re-read.
func suggestCommand(name string) string {
	candidates := []string{"list", "info", "write", "check", "repair", "version", "check-update"}
	lower := strings.ToLower(name)
	best, bestDist := "", 3 // only distances ≤ 2 qualify
	for _, c := range candidates {
		if d := editDistance(lower, c); d < bestDist {
			best, bestDist = c, d
		}
	}
	return best
}

// editDistance is the Levenshtein distance between a and b (byte-wise;
// command names are ASCII).
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}
