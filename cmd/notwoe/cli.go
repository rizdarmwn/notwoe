package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/rizdarmwn/notwoe"
)

func newFlagSet(name string, stderr io.Writer, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	// Usage goes to the flag set's current output, so a help request can
	// redirect it to stdout (see printFlagHelp) while errors stay on stderr.
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), usage)
		fs.PrintDefaults()
	}
	return fs
}

// helpRequested reports whether args contain a help flag token. The stdlib
// flag package answers -h/--help with flag.ErrHelp, which callers turned
// into exit code 2 on stderr — a user (or script) asking for help must
// get the usage on stdout and success instead, like the top-level --help.
func helpRequested(args []string) bool {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			return true
		}
	}
	return false
}

// printFlagHelp prints a subcommand's usage to stdout and reports success.
func printFlagHelp(fs *flag.FlagSet, stdout io.Writer) int {
	fs.SetOutput(stdout)
	fs.Usage()
	return 0
}

// parseFlagSet parses args like fs.Parse, but captures the flag package's
// own diagnostics first, so an unknown flag can be reported with a
// suggestion ("did you mean --image?") *before* the usage text instead of
// only the stock "flag provided but not defined" line buried above a usage
// wall. On success nothing is printed; on any other error the captured
// output is replayed unchanged to the set's output.
func parseFlagSet(fs *flag.FlagSet, args []string) error {
	out := fs.Output()
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	err := fs.Parse(args)
	fs.SetOutput(out)
	if err == nil {
		return nil
	}
	text := buf.String()
	if name, ok := undefinedFlagName(err); ok {
		if suggestion := suggestFlag(fs, name); suggestion != "" {
			fmt.Fprintf(out, "notwoe: unknown flag %s — did you mean %s?\n", flagDisplay(name), flagDisplay(suggestion))
			// Drop the flag package's own error line; keep the usage
			// text that followed it.
			if i := strings.IndexByte(text, '\n'); i >= 0 {
				text = text[i+1:]
			}
		}
	}
	fmt.Fprint(out, text)
	return err
}

// undefinedFlagName extracts the flag name from the flag package's
// "flag provided but not defined: -<name>" error.
func undefinedFlagName(err error) (string, bool) {
	const prefix = "flag provided but not defined: -"
	msg := err.Error()
	if !strings.HasPrefix(msg, prefix) {
		return "", false
	}
	name := strings.TrimSpace(msg[len(prefix):])
	return name, name != ""
}

// flagDisplay renders a flag name as typed on a command line: long flags
// get "--", single-letter aliases get "-".
func flagDisplay(name string) string {
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}

// suggestFlag returns the closest defined flag to name, or "" when nothing
// is close enough to be a plausible typo.
func suggestFlag(fs *flag.FlagSet, name string) string {
	var candidates []string
	fs.VisitAll(func(f *flag.Flag) { candidates = append(candidates, f.Name) })
	return suggestFlagName(name, candidates)
}

// suggestFlagName picks a correction for a mistyped flag name:
//   - an exact case-insensitive match ("--IMAGE" -> "image");
//   - otherwise a defined flag the typo is a prefix of ("--devi" ->
//     "device"), preferring the shortest such flag;
//   - otherwise the closest flag by edit distance (≤ 2, like
//     suggestCommand), preferring longer names on ties so a two-letter
//     typo does not land on a one-letter alias by accident.
//
// Single-letter typos get no suggestion: they are within distance 1 of
// every one-letter alias and of nothing in particular.
func suggestFlagName(name string, candidates []string) string {
	lower := strings.ToLower(name)
	for _, c := range candidates {
		if strings.ToLower(c) == lower {
			return c
		}
	}
	if len(lower) < 2 {
		return ""
	}
	best := ""
	for _, c := range candidates {
		if lc := strings.ToLower(c); strings.HasPrefix(lc, lower) {
			if best == "" || len(c) < len(best) || (len(c) == len(best) && c < best) {
				best = c
			}
		}
	}
	if best != "" {
		return best
	}
	best, bestDist := "", 3 // only distances ≤ 2 qualify
	for _, c := range candidates {
		d := editDistance(lower, strings.ToLower(c))
		if len(c) == 1 && (len(lower) > 2 || d > 1) {
			// A 3+ letter typo is not a mistyped one-letter alias, and
			// a 2-letter typo at distance 2 from a one-letter flag
			// ("--zz" vs "-d") is not close to anything.
			continue
		}
		if d < bestDist || (d == bestDist && best != "" && len(c) > len(best)) {
			best, bestDist = c, d
		}
	}
	return best
}

// parseErrCode maps a flag-parse error to an exit code: ErrHelp (a help
// request in a form helpRequested did not catch) is success, not an error.
func parseErrCode(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// confirmOverwrite prompts until the user types YES, gives up (EOF /
// Ctrl-C), explaining what the expected answer looks like instead of
// aborting silently on a lowercase "yes". One reader serves every retry
// so buffered piped input is not lost between prompts.
func confirmOverwrite(stdin io.Reader, stderr io.Writer) bool {
	r := bufio.NewReader(stdin)
	for {
		fmt.Fprint(stderr, "Type YES to continue: ")
		line, err := r.ReadString('\n')
		if strings.TrimSpace(line) == "YES" {
			return true
		}
		if err != nil {
			fmt.Fprintln(stderr, "aborted")
			return false
		}
		fmt.Fprintln(stderr, "notwoe: type YES (in capitals) to confirm, or Ctrl-C to abort.")
	}
}

// invalidSizeError is the shared message for an unparsable size flag: it
// names the flag and the expected format, as the GUI's field errors do.
func invalidSizeError(flagName, value string) string {
	return fmt.Sprintf("notwoe: invalid %s %q (use a size like 512MiB or 16GiB)\n", flagName, value)
}

// shellJoin joins args for display in a copy-pasteable command, quoting
// arguments that contain whitespace or shell-special characters.
func shellJoin(args []string) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n\"'\\$`!#&|;()<>*?[]{}~") {
			parts = append(parts, "'"+strings.ReplaceAll(a, "'", "'\\''")+"'")
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}

// sudoRerun renders the current command with a sudo prefix, for the
// permission-denied hint: the fastest recovery is re-running exactly what
// failed, elevated. It returns "" where sudo does not apply (Windows, or
// already running as root — there the refusal has some other cause).
func sudoRerun(sub string, origArgs []string) string {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return ""
	}
	prog := "notwoe"
	if len(os.Args) > 0 && strings.ContainsRune(os.Args[0], os.PathSeparator) {
		prog = filepath.ToSlash(os.Args[0])
	}
	invocation := prog + " " + sub
	if joined := shellJoin(origArgs); joined != "" {
		invocation += " " + joined
	}
	return "sudo " + invocation
}

// checkPhysicalWritable verifies a physical device can be opened for
// writing, so an unprivileged CLI run fails fast with the sudo hint
// instead of after the user typed YES at the destructive prompt. The
// GUI deliberately does not do this: its preflight succeeds (size from
// the unprivileged listing), the plan is confirmed, and only then does
// the administrator-password dialog appear.
func checkPhysicalWritable(path string) error {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// printPermissionHint prints the sudo re-run hint for a permission-denied
// failure, when one applies. err must wrap fs.ErrPermission.
func printPermissionHint(stderr io.Writer, err error, sub string, origArgs []string) {
	if !errors.Is(err, fs.ErrPermission) {
		return
	}
	if s := sudoRerun(sub, origArgs); s != "" {
		fmt.Fprintf(stderr, "notwoe: writing to a physical disk needs administrator rights — re-run the same command with sudo:\n  %s\n", s)
	}
}

// parseFlagsInterspersed parses flags that may appear before or after
// positional arguments (the stdlib flag package stops at the first
// positional, so we re-run it on the remainder).
func parseFlagsInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	rest := args
	for {
		if err := parseFlagSet(fs, rest); err != nil {
			return nil, err
		}
		a := fs.Args()
		if len(a) == 0 {
			break
		}
		pos = append(pos, a[0])
		rest = a[1:]
		if len(rest) == 0 {
			break
		}
	}
	return pos, nil
}

type checkUpdateJSON struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	URL             string `json:"url,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
}

func runCheckUpdate(args []string, stdout, stderr io.Writer) int {
	var asJSON bool
	fs := newFlagSet("check-update", stderr, "Usage: notwoe check-update [--json]\n")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if helpRequested(args) {
		return printFlagHelp(fs, stdout)
	}
	if err := parseFlagSet(fs, args); err != nil {
		return parseErrCode(err)
	}
	info, err := notwoe.CheckLatestRelease(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: checking for updates: %v\n", err)
		return 1
	}
	available := notwoe.UpdateAvailable(notwoe.Version, info.TagName)
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		out := checkUpdateJSON{
			CurrentVersion:  notwoe.Version,
			LatestVersion:   info.TagName,
			UpdateAvailable: available,
			URL:             info.HTMLURL,
			PublishedAt:     info.PublishedAt,
		}
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(stderr, "notwoe: writing JSON: %v\n", err)
			return 1
		}
		return 0
	}
	if available {
		if notwoe.IsAppImage() {
			fmt.Fprintf(stdout, "Update available: %s (you have %s)\nDownload the new AppImage from GitHub Releases:\n%s\n", info.TagName, notwoe.Version, info.HTMLURL)
			return 0
		}
		fmt.Fprintf(stdout, "Update available: %s (you have %s)\n%s\n", info.TagName, notwoe.Version, info.HTMLURL)
		return 0
	}
	if _, ok := notwoe.CompareVersions(notwoe.Version, info.TagName); !ok {
		fmt.Fprintf(stdout, "Current version: %s (development build)\nLatest release: %s\n%s\n", notwoe.Version, info.TagName, info.HTMLURL)
		return 0
	}
	fmt.Fprintf(stdout, "You're up to date (%s).\n", notwoe.Version)
	return 0
}

func runList(args []string, stdout, stderr io.Writer) int {
	var asJSON bool
	fs := newFlagSet("list", stderr, "Usage: notwoe list [--json]\n")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if helpRequested(args) {
		return printFlagHelp(fs, stdout)
	}
	if err := parseFlagSet(fs, args); err != nil {
		return parseErrCode(err)
	}
	devs, err := notwoe.ListDevices()
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		return 1
	}
	if devs == nil {
		devs = []notwoe.DeviceInfo{}
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(devs); err != nil {
			fmt.Fprintf(stderr, "notwoe: writing JSON: %v\n", err)
			return 1
		}
		return 0
	}
	w := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tPATH\tSIZE\tREMOVABLE\tMODEL\tSERIAL")
	anyRemovable := false
	for _, d := range devs {
		anyRemovable = anyRemovable || d.Removable
		fmt.Fprintf(w, "%s\t%s\t%s (%d)\t%v\t%s\t%s\n", d.Name, d.Path, notwoe.FormatBytes(d.Size), d.Size, d.Removable, d.Model, d.Serial)
	}
	w.Flush()
	if !anyRemovable {
		// Empty-state guidance: the table above only offered internal
		// disks, which a first-time user mistakes for "my USB is missing".
		fmt.Fprintln(stdout, "\nNo removable devices detected — plug in a USB drive, then run 'notwoe list' again.")
		fmt.Fprintln(stdout, "No USB handy? Write to a disk-image file instead (no administrator rights needed):")
		fmt.Fprintln(stdout, "  notwoe write --image <iso> --device disk.img --mode dd")
	}
	return 0
}

type fileJSON struct {
	Path  string `json:"path"`
	Size  int64  `json:"size_bytes"`
	IsDir bool   `json:"is_dir"`
}

type infoJSON struct {
	Info  notwoe.IsoInfo `json:"info"`
	Files []fileJSON     `json:"files,omitempty"`
}

func runInfo(args []string, stdout, stderr io.Writer) int {
	var image string
	var asJSON, showFiles bool
	fs := newFlagSet("info", stderr, "Usage: notwoe info <image> [--files] [--json]\n       notwoe info --image <image> [--files] [--json]\n")
	fs.StringVar(&image, "image", "", "image path")
	fs.StringVar(&image, "i", "", "image path")
	fs.BoolVar(&showFiles, "files", false, "list all files")
	fs.BoolVar(&asJSON, "json", false, "output JSON")
	if helpRequested(args) {
		return printFlagHelp(fs, stdout)
	}
	rest, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return parseErrCode(err)
	}
	if image == "" && len(rest) == 1 {
		image = rest[0]
	} else if len(rest) > 0 {
		fmt.Fprintln(stderr, "notwoe: info takes exactly one image")
		return 2
	}
	if image == "" {
		fmt.Fprintln(stderr, "notwoe: info requires an image path")
		return 2
	}
	src, err := notwoe.OpenSource(image)
	if err != nil {
		fmt.Fprintf(stderr, "notwoe: %v\n", err)
		if _, serr := os.Stat(image); serr == nil {
			// The file exists but is not a readable ISO/UDF image: most
			// often a raw .img, which info cannot inspect but write can
			// still copy byte-for-byte. Say the next step instead of
			// leaving the sector-level parse error as the whole answer.
			fmt.Fprintf(stderr, "notwoe: info reads ISO/UDF images only — a raw disk image cannot be inspected this way, but it can still be written byte-for-byte:\n  notwoe write --image %s --device <device> --mode dd\n", shellJoin([]string{image}))
		}
		return 1
	}
	defer src.Close()
	info := src.Info()

	if asJSON {
		out := infoJSON{Info: info}
		if showFiles {
			out.Files = []fileJSON{}
			for _, f := range src.Files() {
				out.Files = append(out.Files, fileJSON{Path: f.Path, Size: f.Size, IsDir: f.IsDir})
			}
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(stderr, "notwoe: writing JSON: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "Image:       %s (%s)\n", info.ImagePath, notwoe.FormatBytes(info.ImageSize))
	fmt.Fprintf(stdout, "Format:      %s\n", info.Format)
	if info.VolumeID != "" {
		fmt.Fprintf(stdout, "Volume ID:   %s\n", info.VolumeID)
	}
	if info.SystemID != "" {
		fmt.Fprintf(stdout, "System ID:   %s\n", info.SystemID)
	}
	if info.Publisher != "" {
		fmt.Fprintf(stdout, "Publisher:   %s\n", info.Publisher)
	}
	fmt.Fprintf(stdout, "Files:       %d (%d directories)\n", info.FileCount, info.DirCount)
	fmt.Fprintf(stdout, "UDF:         %v   Joliet: %v   Rock Ridge: %v\n", info.HasUDF, info.HasJoliet, info.HasRockRidge)
	if info.ElTorito != nil {
		fmt.Fprintf(stdout, "El Torito:   boot catalog at sector %d\n", info.ElTorito.CatalogLBA)
		for _, e := range info.ElTorito.Entries {
			plat := platformName(e.PlatformID)
			fmt.Fprintf(stdout, "  - %s bootable=%v media=%d system=0x%02x loadSegment=0x%04x loadLBA=%d sectors=%d default=%v\n",
				plat, e.Bootable, e.MediaType, e.SystemType, e.LoadSegment, e.LoadLBA, e.SectorCount, e.IsDefault)
		}
	}
	w := info.Windows
	if w.IsWindows || w.InstallImage != "" || w.HasUEFIBoot || w.HasBootWim {
		fmt.Fprintln(stdout, "Windows installation image:")
		fmt.Fprintf(stdout, "  Install image: %s (%s)\n", emptyDash(w.InstallImage), notwoe.FormatBytes(w.InstallImageSz))
		fmt.Fprintf(stdout, "  UEFI boot:     %s\n", emptyDash(w.UEFIBootFile))
		fmt.Fprintf(stdout, "  boot.wim:      %s\n", emptyDash(w.BootWimFile))
		fmt.Fprintf(stdout, "  Legacy bootmgr:%v\n", w.HasLegacyBoot)
		fmt.Fprintf(stdout, "  Detected as Windows install medium: %v\n", w.IsWindows)
	} else {
		fmt.Fprintln(stdout, "Windows installation image: not detected")
	}
	if showFiles {
		fmt.Fprintln(stdout, "\nFiles:")
		wtr := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
		for _, f := range src.Files() {
			kind := "file"
			if f.IsDir {
				kind = "dir"
			}
			fmt.Fprintf(wtr, "  %s\t%s\t%s\n", kind, f.Path, notwoe.FormatBytes(f.Size))
		}
		wtr.Flush()
	} else {
		largest := append([]notwoe.SourceFile(nil), src.Files()...)
		sort.Slice(largest, func(i, j int) bool { return largest[i].Size > largest[j].Size })
		fmt.Fprintln(stdout, "\nLargest files:")
		n := 0
		for _, f := range largest {
			if f.IsDir || n >= 10 {
				continue
			}
			fmt.Fprintf(stdout, "  %s (%s)\n", f.Path, notwoe.FormatBytes(f.Size))
			n++
		}
	}
	return 0
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func platformName(id byte) string {
	switch id {
	case 0x00:
		return "x86 BIOS"
	case 0x01:
		return "PowerPC"
	case 0x02:
		return "Macintosh"
	case 0xEF:
		return "UEFI"
	default:
		return fmt.Sprintf("platform 0x%02x", id)
	}
}
