package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sort"
	"text/tabwriter"

	"github.com/rizdarmwn/notwoe"
)

func newFlagSet(name string, stderr io.Writer, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, usage)
		fs.PrintDefaults()
	}
	return fs
}

// parseFlagsInterspersed parses flags that may appear before or after
// positional arguments (the stdlib flag package stops at the first
// positional, so we re-run it on the remainder).
func parseFlagsInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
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
	if err := fs.Parse(args); err != nil {
		return 2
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
	if err := fs.Parse(args); err != nil {
		return 2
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
	for _, d := range devs {
		fmt.Fprintf(w, "%s\t%s\t%s (%d)\t%v\t%s\t%s\n", d.Name, d.Path, notwoe.FormatBytes(d.Size), d.Size, d.Removable, d.Model, d.Serial)
	}
	w.Flush()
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
	rest, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return 2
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
