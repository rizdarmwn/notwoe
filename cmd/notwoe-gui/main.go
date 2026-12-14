// Command notwoe-gui is the native-ui frontend for notwoe, built with
// MyGo (https://mygo.run/): views in Go drawn by the OS renderer, backed
// by the same library the CLI uses (github.com/rizdarmwn/notwoe).
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/rizdarmwn/notwoe"
)

var (
	pageStyle       = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(20), s.Gap(16))
	compactPage     = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12), s.Gap(12))
	titleStyle      = s.Of(s.FontSize(26), s.FontWeight(s.Bold))
	smallTitle      = s.Of(s.FontSize(20), s.FontWeight(s.Bold))
	sectionStyle    = s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(s.Palette.TextMuted))
	fieldLabelStyle = s.Of(s.FontSize(13), s.FontWeight(s.Bold))
	mutedStyle      = s.TextColor(s.Palette.TextMuted)
	formRow         = s.Of(s.Gap(8), s.Wrap(true))
	optionsStyle    = s.Of(s.Gap(10), s.Padding(12), s.Background(s.Palette.Surface), s.Radius(10))
	// Danger treatment (F8): a red border sets the overrides apart from
	// the benign options card, which shares the surface/radius.
	overridesStyle = s.Of(s.Gap(10), s.Padding(12), s.Background(s.Palette.Surface), s.Radius(10), s.BorderWidth(1), s.BorderColor(s.Palette.Danger))
	// footerStyle anchors the update-check row as a status bar: a tonal
	// surface with a hairline top border, both theme tokens so the bar
	// follows light/dark automatically.
	footerStyle = s.Of(s.Background(s.Palette.Surface), s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border), s.Padding(8, 10), s.Radius(8))
)

// mygoJSON is this app's MyGo manifest, embedded so the GUI binary
// knows its packaged version: MyGo packaging stamps the GUI from
// mygo.json's version, but nothing sets notwoe.Version (the CLI's
// -X ldflag) in a GUI build, so without this the GUI would report
// "dev" and never offer an update.
//
//go:embed mygo.json
var mygoJSON []byte

// guiVersion is the version the GUI reports for update checks: the
// link-time version when one was stamped, else mygo.json's version.
func guiVersion(current string, manifest []byte) string {
	if current != "" && current != "dev" {
		return current
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(manifest, &cfg) != nil || cfg.Version == "" {
		return current
	}
	return "v" + strings.TrimPrefix(cfg.Version, "v")
}

// Lucide icons (ISC license, see icons/LICENSE.lucide.txt), embedded and
// parsed once at startup.
var (
	//go:embed icons/usb.svg
	usbSVG []byte
	//go:embed icons/disc-3.svg
	discSVG []byte
	//go:embed icons/hard-drive.svg
	hardDriveSVG []byte
	//go:embed icons/sliders-horizontal.svg
	slidersSVG []byte
	//go:embed icons/refresh-cw.svg
	refreshSVG []byte
	//go:embed icons/folder-open.svg
	folderOpenSVG []byte
	//go:embed icons/download.svg
	downloadSVG []byte
	//go:embed icons/siren.svg
	sirenSVG []byte
	//go:embed icons/wrench.svg
	wrenchSVG []byte
	//go:embed icons/shield-check.svg
	shieldCheckSVG []byte

	iconUSB      = ui.MustParseSVG(usbSVG)
	iconDisc     = ui.MustParseSVG(discSVG)
	iconDrive    = ui.MustParseSVG(hardDriveSVG)
	iconSliders  = ui.MustParseSVG(slidersSVG)
	iconRefresh  = ui.MustParseSVG(refreshSVG)
	iconFolder   = ui.MustParseSVG(folderOpenSVG)
	iconWrite    = ui.MustParseSVG(downloadSVG)
	iconWarning  = ui.MustParseSVG(sirenSVG)
	iconWrench   = ui.MustParseSVG(wrenchSVG)
	iconShieldOK = ui.MustParseSVG(shieldCheckSVG)
)

// sectionHeading renders a small bold section label with its icon.
func sectionHeading(icon *ui.SVG, title string) {
	ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
		ui.Icon(icon).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.TextMuted))
		ui.Text(title).Style(sectionStyle).Role(ui.RoleHeading).Level(2)
	})
}

type imageSummary struct {
	text          string // first-line summary (format, volume, files, size)
	kindLine      string // bold identification line: Windows / Linux / unknown
	isWindows     bool
	installSize   int64 // install image size when detected (0 = none)
	hasBoot       bool  // any bootable El Torito entry (BIOS or UEFI)
	empty         bool
	espDefault    string // suggested ESP size text (Windows images)
	deviceDefault string // suggested device size text for a new disk image file
}

// formatSizeInput renders a byte count the way the size fields expect it
// (integer MiB/GiB when exact, otherwise the shared human format, which
// ParseSize also accepts).
func formatSizeInput(n int64) string {
	if n%(1<<30) == 0 {
		return fmt.Sprintf("%dGiB", n/(1<<30))
	}
	if n%(1<<20) == 0 {
		return fmt.Sprintf("%dMiB", n/(1<<20))
	}
	return notwoe.FormatBytes(n)
}

type guiApp struct {
	win            *mygo.Window
	pendingAuthReq *writeRequest // set while the auth dialog is open (main thread only)
	pendingBulk    *bulkPending  // bulk devices awaiting elevation (main thread only)

	// Injectable dependencies (tests replace these).
	listDevices func() ([]notwoe.DeviceInfo, error)
	checkUpdate func(ctx context.Context) (notwoe.ReleaseInfo, error)
	pickImage   func() (string, error)
	// confirm shows the destructive-action warning in an in-app MyGo
	// dialog and returns the administrator password typed into it (when
	// needsPassword) plus whether the user confirmed.
	confirm       func(ctx *ui.Context, kind, summary string, needsPassword bool) (password string, ok bool)
	copyText      func(string)
	runElevated   func(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error)
	needsPassword func(path string) bool

	imagePath     *ui.Signal[string]
	devicePath    *ui.Signal[string]
	deviceChoice  *ui.Signal[string]
	deviceManual  bool            // user picked from the selector at least once (main thread only)
	modeIdx       *ui.Signal[int] // 0 DD, 1 Windows (auto-selected on image load)
	modeIsAuto    *ui.Signal[bool]
	partStyleIdx  *ui.Signal[int] // 0 gpt, 1 mbr
	bootIdx       *ui.Signal[int] // 0 UEFI (default), 1 legacy BIOS
	dataFormatIdx *ui.Signal[int] // 0 exFAT (default), 1 FAT32 (data partition), 2 single FAT32
	installSize   *ui.Signal[int64]
	authOpen      *ui.Signal[bool]
	authError     *ui.Signal[string]
	authPassword  *ui.Signal[string]
	// Confirmation warning dialog (in-app MyGo dialog, replacing the
	// native message dialog): headline/verb derive from the pending
	// action kind, the summary is the preflighted plan, and the
	// password field shows when the write will need elevation, so a
	// physical-device write is asked about exactly once.
	confirmOpen     *ui.Signal[bool]
	confirmHeadline *ui.Signal[string]
	confirmVerb     *ui.Signal[string]
	confirmSummary  *ui.Signal[string]
	confirmNeedsPw  *ui.Signal[bool]
	confirmPw       *ui.Signal[string]
	confirmErr      *ui.Signal[string]
	confirmCh       chan confirmResult // pending warning answer (main thread only)
	confirmActive   atomic.Bool        // single-flight guard for the warning
	label           *ui.Signal[string]
	espSize         *ui.Signal[string]
	espCluster      *ui.Signal[string]
	dataCluster     *ui.Signal[string]
	deviceSize      *ui.Signal[string]
	verify          *ui.Signal[bool]
	checkFlash      *ui.Signal[bool]
	force           *ui.Signal[bool]
	forceSystem     *ui.Signal[bool]
	isWindows       *ui.Signal[bool]
	imageLoaded     *ui.Signal[bool]
	imageHasBoot    *ui.Signal[bool]

	writing    *ui.Signal[bool]
	progress   *ui.Signal[float64]
	phase      *ui.Signal[string]
	status     *ui.Signal[string]
	statusKind *ui.Signal[int] // 0 neutral, 1 error, 2 success

	// Per-field validation errors ("" = valid), shown under the size
	// fields and used to focus the first offending field.
	advancedOpen   *ui.Signal[bool] // "Advanced options" spoiler, closed by default
	bulkMode       *ui.Signal[bool]
	bulkTargets    *ui.Signal[[]string] // checked bulk-write device paths, in order
	bulkManual     *ui.Signal[string]   // typed disk image path staging in bulk mode
	bulkChecks     map[string]*ui.Signal[bool]
	helpOpen       *ui.Signal[bool] // footer Help dialog
	espSizeErr     *ui.Signal[string]
	espClusterErr  *ui.Signal[string]
	dataClusterErr *ui.Signal[string]
	deviceSizeErr  *ui.Signal[string]
	updateURL      *ui.Signal[string] // release page when an update is available
	resultCopied   *ui.Signal[bool]   // success panel copy feedback

	// Size-field elements, captured by the view so a validation error
	// can focus (and scroll to) the offending field.
	espSizeEl     ui.Element
	espClusterEl  ui.Element
	dataClusterEl ui.Element
	deviceSizeEl  ui.Element

	// Operation bookkeeping (main thread, except cancelOp which the
	// worker goroutines poll through the progress reporter's
	// cancellation hook).
	cancelOp         atomic.Bool // set by the Cancel write button
	appImage         bool        // running as an AppImage (update wording)
	modeManual       bool        // user picked the write mode themselves
	espSizeDirty     bool        // user edited the ESP size field
	deviceSizeDirty  bool        // user edited the device size field
	applyingDefaults bool        // image-load watch is filling size fields
}

func newApp() *guiApp {
	a := &guiApp{
		listDevices:     notwoe.ListDevices,
		checkUpdate:     notwoe.CheckLatestRelease,
		imagePath:       ui.NewSignal(""),
		devicePath:      ui.NewSignal(""),
		deviceChoice:    ui.NewSignal(""),
		modeIdx:         ui.NewSignal(0),
		modeIsAuto:      ui.NewSignal(false),
		partStyleIdx:    ui.NewSignal(0),
		bootIdx:         ui.NewSignal(0),
		dataFormatIdx:   ui.NewSignal(0),
		installSize:     ui.NewSignal(int64(0)),
		authOpen:        ui.NewSignal(false),
		authError:       ui.NewSignal(""),
		authPassword:    ui.NewSignal(""),
		confirmOpen:     ui.NewSignal(false),
		confirmHeadline: ui.NewSignal(""),
		confirmVerb:     ui.NewSignal(""),
		confirmSummary:  ui.NewSignal(""),
		confirmNeedsPw:  ui.NewSignal(false),
		confirmPw:       ui.NewSignal(""),
		confirmErr:      ui.NewSignal(""),
		label:           ui.NewSignal(""),
		espSize:         ui.NewSignal(""),
		espCluster:      ui.NewSignal(""),
		dataCluster:     ui.NewSignal(""),
		deviceSize:      ui.NewSignal(""),
		verify:          ui.NewSignal(true),
		checkFlash:      ui.NewSignal(false),
		force:           ui.NewSignal(false),
		forceSystem:     ui.NewSignal(false),
		isWindows:       ui.NewSignal(false),
		imageLoaded:     ui.NewSignal(false),
		imageHasBoot:    ui.NewSignal(false),
		writing:         ui.NewSignal(false),
		progress:        ui.NewSignal(0.0),
		phase:           ui.NewSignal(""),
		status:          ui.NewSignal(""), // readiness line leads at rest; status carries operation outcomes
		statusKind:      ui.NewSignal(0),
		advancedOpen:    ui.NewSignal(false),
		bulkMode:        ui.NewSignal(false),
		bulkManual:      ui.NewSignal(""),
		bulkChecks:      make(map[string]*ui.Signal[bool]),
		bulkTargets:     ui.NewSignalFunc[[]string](nil, slices.Equal),
		helpOpen:        ui.NewSignal(false),
		espSizeErr:      ui.NewSignal(""),
		espClusterErr:   ui.NewSignal(""),
		dataClusterErr:  ui.NewSignal(""),
		deviceSizeErr:   ui.NewSignal(""),
		updateURL:       ui.NewSignal(""),
		resultCopied:    ui.NewSignal(false),
	}
	a.appImage = notwoe.IsAppImage()
	a.copyText = func(s string) { mygo.Clipboard.WriteText(s) }
	a.pickImage = a.dialogPickImage
	a.confirm = a.dialogConfirm
	a.needsPassword = elevationPasswordNeeded
	a.runElevated = a.runElevatedHelper
	return a
}

// noDevicePlaceholder is shown in the device selector while no removable
// device exists (the single Select has no placeholder API, so the choice
// signal itself holds this sentinel; it matches no device label).
const noDevicePlaceholder = "Select device here"

// windows11DownloadURL is Microsoft's official Windows 11 download
// page, linked subtly from the image section for users who still need
// the ISO itself.
const windows11DownloadURL = "https://www.microsoft.com/en-us/software-download/windows11"

// deviceLabel is the Select option text. It shows model and size (and
// serial when available) exactly once; the path itself is shown once, in
// the device-path field the selection fills.
func deviceLabel(d notwoe.DeviceInfo) string {
	model := d.Model
	if model == "" {
		model = "Disk"
	}
	label := fmt.Sprintf("%s · %s", model, notwoe.FormatBytes(d.Size))
	if d.Serial != "" {
		label += " · " + d.Serial
	}
	return label
}

// autoModeText describes who chose the current mode: the image inspection
// (auto) or the user (manual). modeIdx 0 is DD, 1 is Windows.
func autoModeText(modeIsAuto, isWindows, loaded bool) string {
	switch {
	case !loaded:
		return "Choose an image. The write mode is selected automatically from its contents."
	case !modeIsAuto:
		return "Write mode selected manually."
	case isWindows:
		return "Automatic: Windows mode (Windows media detected in the ISO contents)."
	default:
		return "Automatic: DD mode (not Windows media, copied byte for byte)."
	}
}

// forceHintText names, in plain words, what the Force checkbox would
// currently allow. modeIdx 0 is DD, 1 is Windows.
func forceHintText(modeIdx int, isWindows, loaded bool) string {
	switch {
	case !loaded:
		return "Allows using a mounted device, resizing a disk image file, or (in Windows mode) using an image that is not Windows media."
	case modeIdx == 1 && !isWindows:
		return "Currently allows using an image that is not Windows media in Windows mode (it will not boot as Windows Setup), a mounted device, and resizing a disk image file."
	case modeIdx == 1:
		return "Currently allows a mounted device and resizing an existing disk image file."
	default:
		return "Currently allows a mounted device and resizing a disk image file that is smaller than the image."
	}
}

// windowsOptionsSummary is the effective Windows layout shown outside
// the "Advanced options" spoiler, so the current choices stay visible
// while their controls are collapsed. Empty size fields read as the
// automatic recommendation the backend will apply.
func windowsOptionsSummary(partStyleIdx, bootIdx, dataFormatIdx int, espSize string, verify bool) string {
	parts := []string{
		[]string{"GPT", "MBR"}[partStyleIdx],
		[]string{"UEFI boot", "legacy BIOS boot"}[bootIdx],
		[]string{"exFAT data", "FAT32 data", "single FAT32"}[dataFormatIdx],
	}
	if dataFormatIdx != 2 {
		if v := strings.TrimSpace(espSize); v != "" {
			parts = append(parts, "ESP "+v)
		} else {
			parts = append(parts, "ESP auto")
		}
	}
	if verify {
		parts = append(parts, "verify on")
	} else {
		parts = append(parts, "verify off")
	}
	return "Layout: " + strings.Join(parts, " · ")
}

// parseSizeOr parses a size field, falling back when empty/invalid.
func parseSizeOr(value string, fallback int64) int64 {
	if n, err := notwoe.ParseSize(strings.TrimSpace(value)); err == nil && n > 0 {
		return n
	}
	return fallback
}

// partitionFrac is the ESP segment's share of the device for the
// layout bar, clamped to [0, 1].
func partitionFrac(espBytes, totalBytes int64) float64 {
	if totalBytes <= 0 {
		return 0
	}
	if espBytes >= totalBytes {
		return 1
	}
	if espBytes <= 0 {
		return 0
	}
	return float64(espBytes) / float64(totalBytes)
}

// readinessText is the one-line summary above the Write button: what is
// still needed, or what will be written where once the destructive
// confirm is passed.
func readinessText(imagePath, devicePath string, modeIdx int, loaded bool) string {
	if !loaded || strings.TrimSpace(imagePath) == "" {
		return "Step 1: choose an image. Step 2: choose a device. Step 3: click Write."
	}
	if strings.TrimSpace(devicePath) == "" {
		return "Step 2: choose a device. Plug in a USB drive, or type a disk image file path."
	}
	mode := "DD"
	if modeIdx == 1 {
		mode = "Windows"
	}
	return fmt.Sprintf("Ready: %s → %s (%s mode)", filepath.Base(imagePath), devicePath, mode)
}

// bulkPending carries a bulk write paused for administrator auth: the
// devices already finished (results/errs aligned with targets) and the
// privileged ones still to run elevated, in order.
type bulkPending struct {
	targets     []string
	results     []string
	errs        []error
	elevatedIdx []int
	reqs        []writeRequest // parallel to elevatedIdx
}

// checkSignal returns the checked-state signal for a device row in
// bulk mode, creating it from current target membership on first use.
func (a *guiApp) checkSignal(path string) *ui.Signal[bool] {
	if s, ok := a.bulkChecks[path]; ok {
		return s
	}
	s := ui.NewSignal(slices.Contains(a.bulkTargets.Peek(), path))
	if a.bulkChecks == nil {
		a.bulkChecks = make(map[string]*ui.Signal[bool])
	}
	a.bulkChecks[path] = s
	return s
}

// errBulkNotAttempted marks a bulk device the batch never started
// (cancelled before its turn), distinct from one cancelled mid-write.
var errBulkNotAttempted = errors.New("not attempted (batch cancelled before this device)")

func (a *guiApp) addBulkTarget(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	cur := a.bulkTargets.Peek()
	added := false
	if !slices.Contains(cur, path) {
		a.bulkTargets.Set(append(slices.Clone(cur), path))
		added = true
	}
	if s, ok := a.bulkChecks[path]; ok {
		s.Set(true)
	}
	return added
}

func (a *guiApp) removeBulkTarget(path string) {
	cur := a.bulkTargets.Peek()
	out := make([]string, 0, len(cur))
	for _, p := range cur {
		if p != path {
			out = append(out, p)
		}
	}
	a.bulkTargets.Set(out)
	if s, ok := a.bulkChecks[path]; ok {
		s.Set(false)
	}
}

// bulkReadinessText is readinessText's bulk counterpart, used while
// bulk mode is on.
func bulkReadinessText(imagePath string, targets []string, modeIdx int, loaded bool) string {
	if !loaded || strings.TrimSpace(imagePath) == "" {
		return "Step 1: choose an image. Step 2: add devices. Step 3: click Write."
	}
	if len(targets) == 0 {
		return "Step 2: tick at least one device to write to."
	}
	mode := "DD"
	if modeIdx == 1 {
		mode = "Windows"
	}
	return fmt.Sprintf("Ready: %s → %d devices (%s mode)", filepath.Base(imagePath), len(targets), mode)
}

// bulkSummary renders the per-device outcomes of a bulk write.
func bulkSummary(targets, results []string, errs []error) (string, int) {
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Bulk write complete: %d of %d devices succeeded.", ok, len(targets))
	for i, t := range targets {
		if errs[i] != nil {
			switch {
			case errors.Is(errs[i], errBulkNotAttempted):
				fmt.Fprintf(&b, "\n✗ %s: not attempted", t)
			case errors.Is(errs[i], notwoe.ErrCancelled):
				fmt.Fprintf(&b, "\n✗ %s: cancelled during the write (device may be partial)", t)
			default:
				fmt.Fprintf(&b, "\n✗ %s: %v", t, errs[i])
			}
		} else {
			note := "done"
			if strings.Contains(results[i], "SHA-256 read-back OK") || strings.Contains(results[i], "(verified)") {
				note = "done, verified"
			}
			fmt.Fprintf(&b, "\n✓ %s: %s", t, note)
		}
	}
	kind := 1
	if ok == len(targets) {
		kind = 2
	}
	return b.String(), kind
}

// cancelledStatus is shown when an operation is stopped mid-write: the
// device is left partially written and must be rewritten to be usable.
const cancelledStatus = "Cancelled. The device may be partially written. Run the write again to finish it."

// removableOnly filters a device list to removable devices (the picker
// never offers fixed/internal disks; a disk image file can still be typed
// into the device-path field).
func removableOnly(devs []notwoe.DeviceInfo) []notwoe.DeviceInfo {
	var out []notwoe.DeviceInfo
	for _, d := range devs {
		if d.Removable {
			out = append(out, d)
		}
	}
	return out
}

func (a *guiApp) setStatus(text string, kind int) {
	a.status.Set(text)
	a.statusKind.Set(kind)
	if a.resultCopied != nil {
		a.resultCopied.Set(false)
	}
}

// sizeFieldError is the plain-language message shown under a size field
// that failed to parse, with the next step.
func sizeFieldError(label, value string) string {
	return fmt.Sprintf("Invalid %s %q. Use a size like 512MiB or 1GiB, or leave it empty for the automatic recommendation.", label, value)
}

// focusFirstInvalidField moves keyboard focus (and scroll) to the first
// size field carrying a validation error, in tab order. The size fields
// live in the "Advanced options" spoiler: if it is closed, open it
// first and focus once the panel has mounted.
// firstInvalidEl returns the stored element of the first size field
// carrying a validation error, in tab order (zero if none).
func (a *guiApp) firstInvalidEl() ui.Element {
	for _, f := range []struct {
		err *ui.Signal[string]
		el  ui.Element
	}{
		{a.espSizeErr, a.espSizeEl},
		{a.deviceSizeErr, a.deviceSizeEl},
		{a.espClusterErr, a.espClusterEl},
		{a.dataClusterErr, a.dataClusterEl},
	} {
		if f.err.Peek() != "" {
			return f.el
		}
	}
	return ui.Element{}
}

func (a *guiApp) focusFirstInvalidField(ctx *ui.Context) {
	if !a.advancedOpen.Peek() {
		a.advancedOpen.Set(true)
		if ctx != nil {
			// The panel mounts on the next frame (refreshing the
			// stored elements); focus once it is up.
			ctx.After(80*time.Millisecond, func() {
				if el := a.firstInvalidEl(); el.Valid() {
					el.Focus()
				}
			})
		}
		return
	}
	if el := a.firstInvalidEl(); el.Valid() {
		el.Focus()
	}
}

// successLead turns a raw operation result into the plain reassurance
// line shown at the top of the success panel. The full result text
// stays below it as detail.
func successLead(result string) string {
	switch {
	case strings.HasPrefix(result, "Bootloader repaired"):
		if strings.Contains(result, "Verification: SHA-256 read-back OK") {
			return "Bootloader repaired. The EFI System Partition was rewritten and verified."
		}
		return "Bootloader repaired. The EFI System Partition was rewritten."
	case strings.Contains(result, "Flash integrity check OK"):
		return "Flash check passed. No bad blocks were found."
	case strings.Contains(result, "Wrote Windows image"):
		if strings.Contains(result, "Verification: SHA-256 read-back OK") {
			return "Done. Written and verified by SHA-256 read-back. Bootable Windows media."
		}
		return "Done. Windows image written (verification was off)."
	case strings.Contains(result, "DD mode"):
		if strings.Contains(result, "(verified)") {
			return "Done. Copied byte for byte and verified by SHA-256 read-back."
		}
		return "Done. Copied byte for byte (verification was off)."
	default:
		if i := strings.Index(result, "\n"); i >= 0 {
			return result[:i]
		}
		return result
	}
}

// warningFor returns the contextual warning for the current mode/image
// combination, or "" when there is nothing to warn about. modeIdx is
// 0 for DD and 1 for Windows (the GUI has no Auto button; the mode is
// auto-selected on image load and can then be overridden manually).
// It is a pure function, so it can be unit-tested without a window.
func warningFor(modeIdx int, isWindows, hasBoot, loaded bool) string {
	if !loaded {
		return ""
	}
	if modeIdx == 1 { // Windows mode
		if !isWindows {
			return "Windows mode is for Windows installation media. This image was not detected as one: the write will be refused unless Force is enabled, and forced Windows mode writes of images that are not Windows media will not boot as Windows Setup."
		}
		return ""
	}
	// DD mode (0)
	if isWindows {
		return "DD mode copies this Windows image byte for byte with no EFI System Partition, so UEFI Setup may fail to boot, especially when install.wim exceeds 4 GiB. Use Windows mode for Windows media."
	}
	if hasBoot {
		return "DD mode copies this image byte for byte and overwrites the entire target device. That works for hybrid bootable ISOs (such as most Linux installers, verified with Alpine Linux and CachyOS); an ISO without a hybrid boot layout may not boot from USB."
	}
	return "DD mode copies this image byte for byte and overwrites the entire target device. No bootable El Torito entry (the boot marker some ISOs carry) was detected in this image, so it may not boot from USB at all."
}

// warningText reads the current signals (in a binding) and returns the
// warning to show, or "" for none.
func (a *guiApp) warningText() string {
	return warningFor(a.modeIdx.Get(), a.isWindows.Get(), a.imageHasBoot.Get(), a.imageLoaded.Get())
}

// warningLeadFor is the one plain sentence shown large above the
// warning detail: the consequence a first-time user needs, without the
// paragraph behind it. It mirrors warningFor's cases.
func warningLeadFor(modeIdx int, isWindows, hasBoot, loaded bool) string {
	if !loaded {
		return ""
	}
	if modeIdx == 1 {
		if !isWindows {
			return "This image will not boot as Windows Setup in Windows mode."
		}
		return ""
	}
	switch {
	case isWindows:
		return "Windows Setup may not boot from USB in DD mode."
	case hasBoot:
		return "The whole device will be overwritten. That is expected for a DD copy."
	default:
		return "This image may not boot from USB at all."
	}
}

func (a *guiApp) warningLead() string {
	return warningLeadFor(a.modeIdx.Get(), a.isWindows.Get(), a.imageHasBoot.Get(), a.imageLoaded.Get())
}

func (a *guiApp) dialogPickImage() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: a.win,
		Title:  "Select image",
		Filters: []mygo.FileFilter{
			{Name: "Disk images", Extensions: []string{"iso", "img", "bin"}},
		},
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// authenticateAuth runs the pending write elevated with the password
// typed into the auth dialog. It runs on the main thread (button handler);
// the elevated helper itself runs on a goroutine.
// finishBulk posts the aggregate bulk outcome: success panel when
// every device succeeded, error status otherwise.
func (a *guiApp) finishBulk(ctx *ui.Context, bulk *bulkPending) {
	text, kind := bulkSummary(bulk.targets, bulk.results, bulk.errs)
	ctx.Post(func() {
		a.writing.Set(false)
		a.clearTaskbarProgress()
		if kind == 2 {
			a.progress.Set(1)
		} else {
			a.progress.Set(0)
		}
		a.phase.Set("")
		a.setStatus(text, kind)
	})
}

// runBulkElevated runs the privileged remainder of a bulk write after
// one password prompt, then finishes the batch. A wrong password
// reopens the dialog with the remaining devices still queued.
func (a *guiApp) runBulkElevated(ctx *ui.Context, bulk *bulkPending, pw string) {
	total := len(bulk.targets)
	base := total - len(bulk.reqs) // devices already resolved pre-auth
	for pos, req := range bulk.reqs {
		idx := bulk.elevatedIdx[pos]
		onProg := func(frac float64, phase string) {
			overall := (float64(base+pos) + frac) / float64(total)
			ctx.Post(func() {
				a.progress.Set(overall)
				a.phase.Set(fmt.Sprintf("Device %d of %d: %s", idx+1, total, phase))
				if a.win != nil {
					a.win.SetProgressBar(mygo.ProgressBar{Value: overall})
				}
			})
		}
		res, rerr := a.runElevated(req, pw, onProg)
		if rerr != nil && (a.cancelOp.Load() || errors.Is(rerr, notwoe.ErrCancelled)) {
			bulk.errs[idx] = notwoe.ErrCancelled
			for _, rem := range bulk.elevatedIdx[pos+1:] {
				bulk.errs[rem] = errBulkNotAttempted
			}
			a.finishBulk(ctx, bulk)
			return
		}
		if rerr != nil && errors.Is(rerr, errAuthFailed) {
			bulk.reqs = bulk.reqs[pos:]
			bulk.elevatedIdx = bulk.elevatedIdx[pos:]
			ctx.Post(func() {
				a.pendingBulk = bulk
				a.authPassword.Set("")
				a.authError.Set("Incorrect password. Please try again.")
				a.progress.Set(float64(total-len(bulk.reqs)) / float64(total))
				a.phase.Set("Waiting for administrator password…")
				a.setStatus("Incorrect password. Please try again.", 1)
				if a.win != nil {
					a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
				}
				a.authOpen.Set(true)
			})
			return
		}
		bulk.results[idx] = res
		bulk.errs[idx] = rerr
	}
	a.finishBulk(ctx, bulk)
}

func (a *guiApp) authenticateAuth() {
	if a.pendingBulk != nil {
		bulk := a.pendingBulk
		a.pendingBulk = nil
		a.authError.Set("")
		pw := a.authPassword.Peek()
		a.authPassword.Set("")
		a.authOpen.Set(false)
		ctx := ui.Current()
		go a.runBulkElevated(ctx, bulk, pw)
		return
	}
	req := a.pendingAuthReq
	if req == nil {
		a.authOpen.Set(false)
		return
	}
	a.pendingAuthReq = nil
	a.authError.Set("")
	pw := a.authPassword.Peek()
	a.authPassword.Set("")
	a.authOpen.Set(false)
	ctx := ui.Current()
	go func() {
		onProg := func(frac float64, phase string) {
			ctx.Post(func() {
				a.progress.Set(frac)
				a.phase.Set(phase)
				if a.win != nil {
					a.win.SetProgressBar(mygo.ProgressBar{Value: frac})
				}
			})
		}
		result, rerr := a.runElevated(*req, pw, onProg)
		ctx.Post(func() {
			if rerr != nil && (a.cancelOp.Load() || errors.Is(rerr, notwoe.ErrCancelled)) {
				a.writing.Set(false)
				a.progress.Set(0)
				a.phase.Set("")
				a.setStatus(cancelledStatus, 1)
				a.clearTaskbarProgress()
				return
			}
			if rerr != nil && errors.Is(rerr, errAuthFailed) {
				// Wrong password: reopen the dialog for another
				// attempt instead of failing the write outright.
				a.pendingAuthReq = req
				a.authPassword.Set("")
				a.authError.Set("Incorrect password. Please try again.")
				a.progress.Set(0)
				a.phase.Set("Waiting for administrator password…")
				a.setStatus("Incorrect password. Please try again.", 1)
				if a.win != nil {
					a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
				}
				a.authOpen.Set(true)
				return
			}
			a.writing.Set(false)
			a.clearTaskbarProgress()
			if rerr != nil {
				a.progress.Set(0)
				a.phase.Set("")
				a.setStatus(rerr.Error(), 1)
			} else {
				a.setStatus(result, 2)
			}
		})
	}()
}

// requestCancel is the Cancel write button beside the progress bar. It
// flags the running operation: in-process writes poll the flag through
// their progress reporter, and the elevated helper sees it as a cancel
// file next to its progress file (see runElevatedHelper/runWriteHelper).
// The operation's own failure path then reports the cancelled state.
func (a *guiApp) requestCancel() {
	if !a.writing.Peek() {
		return
	}
	a.cancelOp.Store(true)
	a.phase.Set("Cancelling…")
	a.setStatus("Cancelling… the device may be partially written.", 1)
}

// authDialogTargetText names what the password will be used to write:
// the single device, or every queued device of a bulk batch (the
// single-mode devicePath is hidden and stale while bulk mode is on).
func (a *guiApp) authDialogTargetText() string {
	if a.pendingBulk != nil {
		names := make([]string, 0, len(a.pendingBulk.elevatedIdx))
		for _, idx := range a.pendingBulk.elevatedIdx {
			names = append(names, deviceDisplayName(a.pendingBulk.targets[idx]))
		}
		return fmt.Sprintf("You don't have permission to write to %s. Enter your administrator password. Only the writing steps run elevated, and notwoe stays open.", strings.Join(names, ", "))
	}
	return fmt.Sprintf("You don't have permission to write to %s. Enter your administrator password. Only the writing step runs elevated, and notwoe stays open.", a.devicePath.Get())
}

// cancelAuth aborts the pending elevated write (dialog Cancel button, or
// Escape/outside-click closing the dialog, detected by the auth Watch).
func (a *guiApp) cancelAuth() {
	if a.pendingBulk != nil {
		// A cancelled bulk batch keeps the devices already finished
		// and reports the queued ones as cancelled.
		bulk := a.pendingBulk
		a.pendingBulk = nil
		for _, idx := range bulk.elevatedIdx {
			// Results are empty for every queued device; errs may hold
			// the in-process permission placeholder, which the cancel
			// outcome replaces.
			if bulk.results[idx] == "" {
				bulk.errs[idx] = errors.New("cancelled while waiting for administrator password")
			}
		}
		text, kind := bulkSummary(bulk.targets, bulk.results, bulk.errs)
		a.authPassword.Set("")
		a.authOpen.Set(false)
		a.writing.Set(false)
		a.progress.Set(0)
		a.phase.Set("")
		a.setStatus(text, kind)
		a.clearTaskbarProgress()
		return
	}
	a.pendingAuthReq = nil
	a.authPassword.Set("")
	a.authOpen.Set(false)
	a.writing.Set(false)
	a.progress.Set(0)
	a.phase.Set("")
	a.setStatus("Cancelled. Nothing was written.", 0)
	a.clearTaskbarProgress()
}

// confirmText gives each destructive action its own headline and verb,
// so the confirm says what will actually happen ("Repair", not
// "Write", for a bootloader repair that leaves data untouched).
func confirmText(kind string) (headline, verb string) {
	switch kind {
	case "bulk":
		return "Wipe these devices clean and write the image to each?", "Write all"
	case "repair":
		return "Rewrite only the EFI System Partition?", "Repair"
	case "check":
		return "Overwrite the whole device with test patterns?", "Check flash"
	default:
		return "Wipe this device clean and write the image?", "Write"
	}
}

// confirmResult is the answer given in the warning dialog: the
// administrator password typed into it (empty when none was needed) and
// whether the user confirmed the destructive action.
type confirmResult struct {
	password string
	ok       bool
}

// dialogConfirm shows the destructive-action warning as an in-app MyGo
// dialog (the same ui.Dialog layer as the password and help dialogs, so
// it looks like the app itself instead of a native OS dialog) and blocks
// the worker goroutine until the user answers. When the write will need
// administrator rights, the dialog collects the password too, so the
// user is asked once. Escape or a press outside resolves as cancel (see
// the confirmOpen watch in view).
func (a *guiApp) dialogConfirm(ctx *ui.Context, kind, summary string, needsPassword bool) (string, bool) {
	if !a.confirmActive.CompareAndSwap(false, true) {
		// A warning is already showing. Never stack a second one; the
		// duplicate start is refused here as a safety net behind the
		// re-entry guards in the start* functions.
		return "", false
	}
	defer a.confirmActive.Store(false)
	headline, verb := confirmText(kind)
	ch := make(chan confirmResult, 1)
	ctx.Post(func() {
		a.confirmCh = ch
		a.confirmHeadline.Set(headline)
		a.confirmVerb.Set(verb)
		a.confirmSummary.Set(summary)
		a.confirmNeedsPw.Set(needsPassword)
		a.confirmPw.Set("")
		a.confirmErr.Set("")
		a.confirmOpen.Set(true)
	})
	res := <-ch
	return res.password, res.ok
}

// resolveConfirm answers the pending warning (main thread only, from
// the dialog's buttons or its dismissal watch) and closes the dialog.
func (a *guiApp) resolveConfirm(password string, ok bool) {
	if a.confirmCh == nil {
		return
	}
	select {
	case a.confirmCh <- confirmResult{password: password, ok: ok}:
	default:
	}
	a.confirmCh = nil
	a.confirmOpen.Set(false)
}

// submitConfirm is the warning dialog's confirm button and password
// field submission. An empty password when one is needed keeps the
// dialog open with an inline error instead of resolving.
func (a *guiApp) submitConfirm() {
	pw := a.confirmPw.Peek()
	if a.confirmNeedsPw.Peek() && pw == "" {
		a.confirmErr.Set("Enter your administrator password to continue, or cancel.")
		return
	}
	a.resolveConfirm(pw, true)
}

// view makes the window's interface. It runs once, as the window opens;
// signals carry every later change.
func (a *guiApp) view() {
	ctx := ui.Current()
	size := ctx.Size() // window size signal, for the responsive layout

	// Devices (removable only), fetched off the main thread on open and
	// then re-checked automatically every 10 seconds — no Refresh button.
	devicesAsync := ui.NewAsync[struct{}, []notwoe.DeviceInfo](nil, func(_ context.Context, _ struct{}) ([]notwoe.DeviceInfo, error) {
		devs, err := a.listDevices()
		if err != nil {
			return nil, err
		}
		return removableOnly(devs), nil
	})
	var pollDevices func()
	pollDevices = func() {
		ui.Refresh(devicesAsync)
		ctx.After(10*time.Second, pollDevices)
	}
	ctx.After(10*time.Second, pollDevices)
	// Update check: fetched once on open, re-checked manually.
	updateAsync := ui.NewAsync[struct{}, updateInfo](nil, func(ctx context.Context, _ struct{}) (updateInfo, error) {
		return a.updateStatusText(ctx)
	})

	deviceLabels := ui.NewMemoFunc(func() []string {
		devs := devicesAsync.Get()
		labels := make([]string, 0, len(devs))
		for _, d := range devs {
			labels = append(labels, deviceLabel(d))
		}
		return labels
	}, slices.Equal)
	// Bulk-mode checklist rows: listed removable devices plus any
	// manually added disk image targets not currently listed.
	bulkDevicePaths := ui.NewMemoFunc(func() []string {
		var out []string
		present := make(map[string]bool)
		for _, d := range devicesAsync.Get() {
			out = append(out, d.Path)
			present[d.Path] = true
		}
		for _, p := range a.bulkTargets.Get() {
			if !present[p] {
				out = append(out, p)
			}
		}
		return out
	}, slices.Equal)

	// Image summary, fetched whenever the path signal changes.
	imageAsync := ui.NewAsync[string, imageSummary](a.imagePath.Get, func(_ context.Context, path string) (imageSummary, error) {
		if strings.TrimSpace(path) == "" {
			return imageSummary{empty: true}, nil
		}
		src, err := notwoe.OpenSource(path)
		if err != nil {
			return imageSummary{}, err
		}
		defer src.Close()
		info := src.Info()
		var b strings.Builder
		fmt.Fprintf(&b, "%s", info.Format)
		if info.VolumeID != "" {
			fmt.Fprintf(&b, " • %s", info.VolumeID)
		}
		fmt.Fprintf(&b, " • %d files • %s", info.FileCount, notwoe.FormatBytes(info.ImageSize))
		hasBoot := false
		if info.ElTorito != nil {
			for _, e := range info.ElTorito.Entries {
				if e.Bootable {
					hasBoot = true
					break
				}
			}
		}
		// Bold identification line (shown separately from the summary).
		var kindLine string
		switch {
		case info.Windows.IsWindows:
			kindLine = fmt.Sprintf("Windows installation media: %s (%s)", info.Windows.InstallImage, notwoe.FormatBytes(info.Windows.InstallImageSz))
		case (info.Windows.HasUEFIBoot || info.Windows.HasBootWim) && info.Windows.InstallImage == "":
			kindLine = "Looks like Windows media, but no install image (sources/install.wim/.esd/.swm) was found"
		case hasBoot:
			kindLine = "Linux image: DD mode applies"
		default:
			kindLine = "Image is not Windows media: DD mode applies"
		}
		sum := imageSummary{text: b.String(), kindLine: kindLine, isWindows: info.Windows.IsWindows, hasBoot: hasBoot, installSize: info.Windows.InstallImageSz}
		if info.Windows.IsWindows {
			if esp, dev, serr := notwoe.SuggestedSizes(src); serr == nil {
				sum.espDefault = formatSizeInput(esp)
				sum.deviceDefault = formatSizeInput(dev)
			}
		} else {
			// DD: a new disk image file needs exactly the image size
			// (rounded up to a MiB).
			sum.deviceDefault = formatSizeInput((info.ImageSize + (1 << 20) - 1) &^ ((1 << 20) - 1))
		}
		return sum, nil
	})
	// Choosing a device in the list fills the path field.
	ui.Watch(a.deviceChoice.Get, func(choice, _ string) {
		if choice == "" {
			return
		}
		for _, d := range devicesAsync.Peek() {
			if deviceLabel(d) == choice {
				a.devicePath.Set(d.Path)
				break
			}
		}
	})

	browseImage := func() {
		go func() {
			path, err := a.pickImage()
			ctx.Post(func() {
				if err != nil {
					a.setStatus(err.Error(), 1)
				} else if path != "" {
					a.imagePath.Set(path)
				}
			})
		}()
	}
	// Keyboard shortcuts (also announced on their buttons via
	// KeyShortcuts): Cmd/Ctrl+O browse, Cmd/Ctrl+Enter write (still
	// through the destructive confirm), F5 refresh devices.
	ui.Shortcut(ui.Cmd, ui.KeyO, browseImage)
	ui.Shortcut(ui.Cmd, ui.KeyEnter, func() {
		ready := strings.TrimSpace(a.devicePath.Peek()) != ""
		if a.bulkMode.Peek() {
			ready = len(a.bulkTargets.Peek()) > 0
		}
		if !a.writing.Peek() && strings.TrimSpace(a.imagePath.Peek()) != "" && ready {
			if a.bulkMode.Peek() {
				a.startBulkWrite()
			} else {
				a.startWrite()
			}
		}
	})
	ui.Shortcut(0, ui.KeyF5, func() { ui.Refresh(devicesAsync) })

	ui.Column().Style(s.Dynamic(func() s.Attr {
		if size.Get().Width < 560 {
			return compactPage
		}
		return pageStyle
	})).Children(func() {
		ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
			ui.Icon(iconUSB).Style(s.Width(30), s.Height(30))
			ui.Column().Style(s.Gap(2)).Children(func() {
				ui.Text("notwoe").Style(s.Dynamic(func() s.Attr {
					if size.Get().Width < 560 {
						return smallTitle
					}
					return titleStyle
				})).Role(ui.RoleHeading).Level(1)
				ui.Text("Write ISOs to drives, either in Windows mode or DD mode.").Style(mutedStyle)
			})
		})

		// The overlay scrollbar shows on hover/drag only (MyGo's
		// default); the content reserves a right gutter and the thumb
		// is narrowed so the bar never paints over or steals presses
		// from right-edge buttons (Browse, Refresh).
		ui.ScrollView().Style(s.Grow(1)).ScrollbarStyle(ui.ScrollbarStyle{TrackWidth: 8, ThumbWidth: 4}).Children(func() {
			ui.Column().Style(s.Gap(16), s.PaddingRight(14)).Children(func() {
				// --- Image ---
				sectionHeading(iconDisc, "IMAGE")
				ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
					imageLabel := ui.Text("Image").Style(fieldLabelStyle)
					var imgInput ui.Element
					ui.Row().Style(formRow).Children(func() {
						imgInput = ui.TextInput(a.imagePath).Placeholder("path/to/image.iso").Label("Image").LabelledBy(imageLabel).Style(s.Grow(1)).Tooltip(func() string { return a.imagePath.Get() }).Description("Path to the ISO or disk image to write. The full path is shown in the box, so two images with the same file name stay distinguishable.")
						ui.Button("").Label("Browse…").Tooltip("Browse for an image file (Ctrl+O)").KeyShortcuts(ui.Cmd, ui.KeyO).Children(func() {
							ui.Icon(iconFolder).Style(s.Width(16), s.Height(16))
							ui.Text("Browse…")
						}).OnClick(browseImage)
					})
					var imgHint ui.Element
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						imgHint = ui.Text("ISO, IMG or BIN file to write to the device.").Style(mutedStyle, s.Grow(1))
						ui.Show(func() bool { return strings.TrimSpace(a.imagePath.Get()) == "" }, func() {
							ui.Link("Need Windows 11? Download it from Microsoft ↗", windows11DownloadURL).Style(mutedStyle).Tooltip("Open Microsoft's Windows 11 download page in your browser")
						})
					})
					imgInput.DescribedBy(imgHint)
				})
				ui.Errored(func(err error, reset func()) {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(err.Error()).Style(s.TextColor(s.Palette.Danger))
						ui.Button("Retry").OnClick(reset)
					})
				}, func() {
					ui.Loading(func() {
						// Fixed height matching the loaded two-line
						// summary, so the layout does not jump.
						ui.Column().Style(s.Height(44), s.Gap(2)).Children(func() {
							ui.Text("Inspecting image…").Style(mutedStyle)
							ui.Text("Reading the image contents…").Style(mutedStyle)
						})
					}, func() {
						// Kept inside this Errored boundary: reading a failed
						// async value fails what reads it, and the boundary
						// shows the error instead of the app crashing. The
						// content (and this watch) stays alive behind it.
						ui.Watch(imageAsync.Get, func(sum imageSummary, _ imageSummary) {
							a.isWindows.Set(sum.isWindows)
							a.installSize.Set(sum.installSize)
							a.imageHasBoot.Set(sum.hasBoot)
							a.imageLoaded.Set(!sum.empty)
							// Auto-select the mode for the newly loaded
							// image, unless the user picked a mode
							// manually: their choice survives loading a
							// different image (the warning panel flags a
							// mismatch) until the image is cleared.
							if sum.empty {
								a.modeIsAuto.Set(false)
								a.modeManual = false
								a.espSizeDirty = false
								a.deviceSizeDirty = false
							} else if a.modeManual {
								// Keep the user's modeIdx.
							} else if sum.isWindows {
								a.modeIdx.Set(1)
								a.modeIsAuto.Set(true)
							} else {
								a.modeIdx.Set(0)
								a.modeIsAuto.Set(true)
							}
							// Size defaults for this image (suggested by
							// the backend planner; editable afterwards).
							// A size the user typed is never overwritten.
							a.applyingDefaults = true
							if !a.espSizeDirty {
								a.espSize.Set(sum.espDefault)
							}
							if !a.deviceSizeDirty {
								a.deviceSize.Set(sum.deviceDefault)
							}
							a.applyingDefaults = false
						})
						ui.Text(func() string {
							sum := imageAsync.Get()
							if sum.empty {
								return "No image selected yet. Click Browse…, or type or paste the ISO/IMG path above."
							}
							return sum.text
						}).Style(mutedStyle)
						ui.Show(func() bool { return imageAsync.Get().kindLine != "" }, func() {
							ui.Text(func() string { return imageAsync.Get().kindLine }).Style(s.FontWeight(s.Bold))
						})
					})
				})

				// --- Device ---
				sectionHeading(iconDrive, "DEVICE")
				ui.Errored(func(err error, reset func()) {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(err.Error()).Style(s.TextColor(s.Palette.Danger))
						ui.Button("Retry").OnClick(reset)
					})
				}, func() {
					ui.Loading(func() {
						// Fixed height close to the loaded device
						// section, so the layout does not jump.
						ui.Column().Style(s.Height(170), s.Gap(8)).Children(func() {
							ui.Text("Device").Style(fieldLabelStyle)
							ui.Text("Loading devices…").Style(mutedStyle)
						})
					}, func() {
						// Clear a stale selection when its device is
						// unplugged: the Select keeps showing the signal
						// value and the path field keeps the old path
						// unless they are reset when the list changes.
						// Kept inside this Errored boundary (the compute
						// reads the async device list).
						ui.WatchFunc(devicesAsync.Get, func(current, prev []notwoe.DeviceInfo) {
							present := make(map[string]bool, len(current))
							for _, d := range current {
								present[d.Path] = true
							}
							if p := a.devicePath.Peek(); p != "" && !present[p] {
								for _, d := range prev {
									if d.Path == p {
										a.devicePath.Set("")
										break
									}
								}
							}
							choice := a.deviceChoice.Peek()
							if choice == noDevicePlaceholder {
								choice = ""
							}
							if choice != "" {
								found := false
								for _, d := range current {
									if deviceLabel(d) == choice {
										found = true
										break
									}
								}
								if !found {
									a.deviceChoice.Set("")
									choice = ""
								}
							}
							switch {
							case len(current) == 0:
								// No removable device: show the placeholder.
								if choice == "" {
									a.deviceChoice.Set(noDevicePlaceholder)
								}
							case choice == "" && !a.deviceManual && !a.bulkMode.Peek() && strings.TrimSpace(a.devicePath.Peek()) == "":
								// Auto-select the first device (first launch,
								// or after the previous selection vanished)
								// until the user picks one themselves, and
								// say so: a silent selection here is how the
								// wrong drive gets wiped.
								first := current[0]
								a.deviceChoice.Set(deviceLabel(first))
								a.devicePath.Set(first.Path)
								a.setStatus(fmt.Sprintf("Auto-selected device: %s (%s). Choose another device if this is not the right one.", deviceLabel(first), first.Path), 0)
							}
						}, slices.Equal[[]notwoe.DeviceInfo])
						ui.Column().Style(s.Gap(8)).Children(func() {
							bulkBox := ui.Checkbox(a.bulkMode, "Bulk mode: write this image to several devices").Description("Write the same image to every ticked device in one session, confirming once for the whole batch.").Disabled(func() bool { return a.writing.Get() })
							// The ticking hint only makes sense once bulk
							// mode is on; shown unticked it reads as if the
							// (hidden) checklist were already waiting.
							ui.Show(func() bool { return a.bulkMode.Get() }, func() {
								bulkHint := ui.Text("Tick each device to write to. Untick to remove it.").Style(mutedStyle)
								bulkBox.DescribedBy(bulkHint)
							})
							ui.Show(func() bool { return !a.bulkMode.Get() }, func() {
								ui.Text("Device").Style(fieldLabelStyle)
								devSel := ui.Select(a.deviceChoice, deviceLabels).Label("Device").Style(s.Width(s.Fill)).OnChange(func() { a.deviceManual = true }).Description("Removable devices only. The first removable device is selected automatically until you choose one yourself.")
								devHint := ui.Text("Removable devices only; the first is selected automatically. Plug in a USB drive if none is listed. Writing to a physical drive asks for your administrator password in this app. Notwoe itself never runs with sudo.").Style(mutedStyle)
								ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
									pathLabel := ui.Text("Device path").Style(fieldLabelStyle)
									var devPathInput ui.Element
									ui.Row().Style(formRow).Children(func() {
										devPathInput = ui.TextInput(a.devicePath).Placeholder("/dev/sdb or disk.img").Label("Device path").LabelledBy(pathLabel).Style(s.Grow(1)).Description("Target device path, for example /dev/sdb, or a disk image file path such as disk.img. Choosing a device above fills this in.")
										ui.Button("").Label("Refresh").Tooltip("Refresh device list (F5)").KeyShortcuts(0, ui.KeyF5).OnClick(func() { ui.Refresh(devicesAsync) }).Children(func() {
											ui.Icon(iconRefresh).Style(s.Width(16), s.Height(16))
											ui.Text("Refresh")
										})
									})
									pathHint := ui.Text("For example /dev/sdb, or a disk image file such as disk.img. Choosing a device above fills this in.").Style(mutedStyle)
									devPathInput.DescribedBy(pathHint)
								})
								devSel.DescribedBy(devHint)
							})
							ui.Show(func() bool { return a.bulkMode.Get() }, func() {
								ui.Column().Style(s.Gap(6)).Children(func() {
									ui.Text(func() string {
										n := len(a.bulkTargets.Get())
										if n == 0 {
											return "No devices selected. Tick the devices to write to."
										}
										return fmt.Sprintf("Devices to write (%d):", n)
									}).Style(mutedStyle)
									ui.For(bulkDevicePaths, func(p string) string { return p }, func(path string) {
										sig := a.checkSignal(path)
										ui.Watch(sig.Get, func(on bool, _ bool) {
											if on {
												a.addBulkTarget(path)
											} else {
												a.removeBulkTarget(path)
											}
										})
										label := deviceDisplayName(path)
										present := false
										for _, d := range devicesAsync.Peek() {
											if d.Path == path {
												present = true
												break
											}
										}
										if !present {
											if _, err := os.Stat(path); err != nil {
												label += ": not detected (unplugged?)"
											}
										}
										ui.Checkbox(sig, label).Disabled(func() bool { return a.writing.Get() })
									})
									ui.Show(func() bool { return len(bulkDevicePaths.Get()) == 0 }, func() {
										ui.Text("No removable devices detected. Plug in a USB drive, or add a disk image file path below.").Style(mutedStyle)
									})
									ui.Row().Style(formRow).Children(func() {
										ui.TextInput(a.bulkManual).Placeholder("disk.img (disk image file)").Label("Disk image file path").Description("Path to a disk image file to add to the bulk list, e.g. disk.img.").Style(s.Grow(1)).Disabled(func() bool { return a.writing.Get() })
										ui.Button("Add device").Tooltip("Add this disk image file to the bulk list").Disabled(func() bool {
											p := strings.TrimSpace(a.bulkManual.Get())
											return a.writing.Get() || p == "" || slices.Contains(a.bulkTargets.Get(), p)
										}).OnClick(func() {
											p := strings.TrimSpace(a.bulkManual.Peek())
											if a.addBulkTarget(p) {
												a.bulkManual.Set("")
												a.setStatus(fmt.Sprintf("Added %s to the bulk list.", p), 0)
											}
										})
										ui.Button("").Label("Refresh").Tooltip("Refresh device list (F5)").KeyShortcuts(0, ui.KeyF5).OnClick(func() { ui.Refresh(devicesAsync) }).Children(func() {
											ui.Icon(iconRefresh).Style(s.Width(16), s.Height(16))
											ui.Text("Refresh")
										})
									})
								})
							})
						})
					})
				})

				// --- Mode & options (available once an image is loaded) ---
				ui.Column().Style(s.Gap(16)).Disabled(func() bool { return !a.imageLoaded.Get() }).Children(func() {
					sectionHeading(iconSliders, "MODE")
					var modeSeg ui.Element
					ui.Row().Style(formRow).Children(func() {
						modeLabel := ui.Text("Write mode").Style(fieldLabelStyle)
						modeSeg = ui.Segmented(a.modeIdx, "DD (raw copy)", "Windows (partitioned)").Label("Write mode").OnChange(func() {
							a.modeIsAuto.Set(false)
							a.modeManual = true
						}).LabelledBy(modeLabel).Description("DD copies the image byte for byte with no partition table; it suits Linux and hybrid ISOs. Windows partitions the device (a FAT32 EFI System Partition plus a data partition) so Windows Setup can boot from it.")
					})
					modeHint := ui.Text("DD: byte for byte copy, for Linux and hybrid ISOs. Windows: partitioned (EFI System Partition + data partition) so Windows Setup boots from USB.").Style(mutedStyle)
					modeSeg.DescribedBy(modeHint)
					ui.Text(func() string {
						return autoModeText(a.modeIsAuto.Get(), a.isWindows.Get(), a.imageLoaded.Get())
					}).Style(mutedStyle)
					ui.Show(func() bool { return a.modeIdx.Get() == 1 }, func() {
						ui.Text(func() string {
							return windowsOptionsSummary(a.partStyleIdx.Get(), a.bootIdx.Get(), a.dataFormatIdx.Get(), a.espSize.Get(), a.verify.Get())
						}).Style(mutedStyle)
					})
					// The layout as a picture: ESP vs. data proportions of
					// the target, updated live from the same signals the
					// summary above reads. Total comes from the device
					// size field, the selected physical device, or the
					// image size as a floor estimate.
					ui.Show(func() bool { return a.modeIdx.Get() == 1 && a.imageLoaded.Get() && !a.bulkMode.Get() }, func() {
						barData := func() (esp, data, total int64) {
							esp = parseSizeOr(a.espSize.Get(), 256<<20)
							total = parseSizeOr(a.deviceSize.Get(), 0)
							if total == 0 {
								if p := strings.TrimSpace(a.devicePath.Get()); p != "" {
									for _, d := range devicesAsync.Peek() {
										if d.Path == p {
											total = d.Size
											break
										}
									}
								}
							}
							if total == 0 {
								total = esp + a.installSize.Get()
							}
							if total < esp {
								total = esp
							}
							return esp, total - esp, total
						}
						ui.Column().Style(s.Gap(2)).Children(func() {
							ui.Row().Style(s.Height(16), s.Background(s.Palette.Border), s.Radius(8)).Children(func() {
								ui.Show(func() bool { return a.dataFormatIdx.Get() == 2 }, func() {
									ui.Box().Style(s.Grow(1), s.Height(16), s.Background(s.Palette.Accent))
								})
								ui.Show(func() bool { return a.dataFormatIdx.Get() != 2 }, func() {
									// Proportions computed inside the style
									// binding so the segment reads are tracked.
									ui.Box().Style(s.Dynamic(func() s.Attr {
										esp, _, total := barData()
										frac := partitionFrac(esp, total)
										return s.Of(s.Grow(float32(max(frac*100, 1))), s.Height(16), s.Background(s.Palette.Accent))
									}))
									ui.Box().Style(s.Dynamic(func() s.Attr {
										esp, _, total := barData()
										frac := partitionFrac(esp, total)
										return s.Of(s.Grow(float32(max((1-frac)*100, 1))), s.Height(16), s.Background(s.Palette.Success))
									}))
								})
							})
							ui.Row().Style(s.Gap(8)).Children(func() {
								ui.Text(func() string {
									esp, _, total := barData()
									if a.dataFormatIdx.Get() == 2 {
										return fmt.Sprintf("Single FAT32 partition: %s", notwoe.FormatBytes(total))
									}
									return fmt.Sprintf("EFI System Partition (ESP) %s", notwoe.FormatBytes(esp))
								})
								ui.Spacer()
								ui.Show(func() bool { return a.dataFormatIdx.Get() != 2 }, func() {
									ui.Text(func() string {
										_, data, _ := barData()
										format := []string{"exFAT", "FAT32"}[min(a.dataFormatIdx.Get(), 1)]
										return fmt.Sprintf("Data (%s) %s", format, notwoe.FormatBytes(data))
									}).Style(mutedStyle)
								})
							})
						})
					})
					// Warnings stay visible without opening the spoiler.
					ui.Show(func() bool { return a.warningText() != "" }, func() {
						ui.Column().Style(s.Padding(10, 12), s.Gap(4), s.Background(s.Palette.Surface), s.Radius(10)).Children(func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								ui.Icon(iconWarning).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Warning))
								ui.Text(func() string { return a.warningLead() }).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Warning)).Role(ui.RoleAlert)
							})
							ui.Text(func() string { return a.warningText() }).Style(mutedStyle)
						})
					})
					// Verify is a safety feature, not an advanced tweak:
					// it stays in the main flow where it can be seen.
					ui.Row().Style(formRow).Children(func() {
						ui.Column().Style(s.Gap(2)).Children(func() {
							verifyBox := ui.Checkbox(a.verify, "Verify written data (SHA-256 read-back)").Description("After writing, notwoe reads the device back and compares the SHA-256 hash of every written file.")
							verifyHint := ui.Text("Reads the device back and compares SHA-256 hashes of every written file.").Style(mutedStyle)
							verifyBox.DescribedBy(verifyHint)
						})
					})
					// Everything past here is advanced: hidden behind the
					// spoiler so the normal flow is choose image, choose
					// device, click Write. The defaults are already right.
					ui.Collapsible("Advanced options", a.advancedOpen, func() {
						ui.Show(func() bool {
							return a.modeIdx.Get() == 1
						}, func() {
							ui.Text("Partition layout").Style(fieldLabelStyle)
							ui.Column().Style(optionsStyle).Children(func() {
								var partSeg, bootSeg ui.Element
								ui.Row().Style(s.Gap(12), s.Wrap(true), s.Align(s.Center)).Children(func() {
									partLabel := ui.Text("Partition style").Style(fieldLabelStyle)
									partSeg = ui.Segmented(a.partStyleIdx, "GPT", "MBR").Label("Partition style").OnChange(func() {
										if a.partStyleIdx.Peek() == 0 && a.bootIdx.Peek() == 1 {
											a.bootIdx.Set(0) // GPT cannot BIOS-boot
											a.setStatus("Boot mode switched to UEFI. GPT cannot boot a legacy BIOS.", 0)
										}
									}).LabelledBy(partLabel).Description("GPT is the modern partition table used by UEFI firmware. MBR is the older partition table; it is required for legacy BIOS boot.")
									bootLabel := ui.Text("Boot mode").Style(fieldLabelStyle)
									bootSeg = ui.Segmented(a.bootIdx, "UEFI", "Legacy BIOS").Label("Boot mode").OnChange(func() {
										if a.bootIdx.Peek() == 1 && a.partStyleIdx.Peek() == 0 {
											a.partStyleIdx.Set(1) // legacy requires MBR
											a.setStatus("Partition style switched to MBR. Legacy BIOS requires MBR.", 0)
										}
									}).LabelledBy(bootLabel).Description("UEFI: the firmware loads the EFI boot application from the FAT32 EFI System Partition. Legacy BIOS: the firmware loads the MBR/VBR boot code, which starts Windows bootmgr; requires the MBR partition style.")
								})
								styleHint := ui.Text("GPT is for UEFI firmware. MBR is the older table legacy BIOS boot requires; UEFI loads its boot app from the EFI System Partition.").Style(mutedStyle)
								partSeg.DescribedBy(styleHint)
								bootSeg.DescribedBy(styleHint)
								var formatSeg ui.Element
								ui.Row().Style(formRow).Children(func() {
									formatLabel := ui.Text("Data format").Style(fieldLabelStyle)
									formatSeg = ui.Segmented(a.dataFormatIdx, "exFAT", "FAT32", "Single FAT32").Label("Data format").LabelledBy(formatLabel).Description("exFAT: the standard two-partition layout; the data partition can hold files over 4 GiB. FAT32: two partitions, but no file may exceed 4 GiB. Single FAT32: one partition holding everything; an install image over 4 GiB is split into .swm parts.")
								})
								formatHint := ui.Text("exFAT holds files over 4 GiB. FAT32 cannot (files capped at 4 GiB). Single FAT32 splits a large install image into .swm parts.").Style(mutedStyle)
								formatSeg.DescribedBy(formatHint)
								ui.Show(func() bool {
									return a.modeIdx.Get() == 1 && a.dataFormatIdx.Get() == 1 && a.installSize.Get() > 0xFFFFFFFF
								}, func() {
									ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
										ui.Icon(iconWarning).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Danger))
										ui.Text(func() string {
											return fmt.Sprintf("FAT32 cannot store files over 4 GiB. The install image is %s, so exFAT is required.", notwoe.FormatBytes(a.installSize.Get()))
										}).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger)).Role(ui.RoleAlert)
									})
								})
								ui.Row().Style(formRow, s.Align(s.Start)).Children(func() {
									ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
										volLabel := ui.Text("Volume label").Style(fieldLabelStyle)
										ui.TextInput(a.label).Placeholder("Default: ISO volume ID").Style(s.Width(s.Fill)).LabelledBy(volLabel).Description("Written as the volume label on the new partitions. Leave empty to use the ISO's volume ID (for example, WIN11 read from the ISO), or NOTWOE if the ISO has no volume ID.")

									})
									ui.Column().Style(s.Width(170), s.Gap(2)).Children(func() {
										espLabel := ui.Text("ESP size").Style(fieldLabelStyle)
										espInput := ui.TextInput(a.espSize).Placeholder("Auto: recommended size").Style(s.Width(s.Fill)).OnChange(func() {
											if !a.applyingDefaults {
												a.espSizeDirty = true
												a.espSizeErr.Set("")
											}
										}).Disabled(func() bool { return a.dataFormatIdx.Get() == 2 }).LabelledBy(espLabel).Description("Size of the EFI System Partition holding the boot files. Leave empty for the automatic recommendation: at least 256 MiB, or larger when the ISO's boot files need more. Not used by the Single FAT32 layout.")
										espErrText := ui.Text(a.espSizeErr).Style(s.TextColor(s.Palette.Danger)).Hidden(func() bool { return a.espSizeErr.Get() == "" })
										a.espSizeEl = espInput
										espHint := ui.Text("EFI System Partition (ESP): leave empty for automatic sizing.").Style(mutedStyle)
										espInput.DescribedBy(espHint)
										espInput.Invalid(func() bool { return a.espSizeErr.Get() != "" }).ErrorMessage(espErrText)
									})
									ui.Column().Style(s.Width(190), s.Gap(2)).Children(func() {
										devLabel := ui.Text("Device size").Style(fieldLabelStyle)
										devSizeInput := ui.TextInput(a.deviceSize).Placeholder("New disk image file size").Style(s.Width(s.Fill)).OnChange(func() {
											if !a.applyingDefaults {
												a.deviceSizeDirty = true
												a.deviceSizeErr.Set("")
											}
										}).LabelledBy(devLabel).Description("Total size for a new or empty disk image file. Required for new files in Windows mode. Ignored for physical devices and existing files. In DD mode, a new file is automatically sized to the image.")
										devSizeErrText := ui.Text(a.deviceSizeErr).Style(s.TextColor(s.Palette.Danger)).Hidden(func() bool { return a.deviceSizeErr.Get() == "" })
										a.deviceSizeEl = devSizeInput

										devSizeInput.Invalid(func() bool { return a.deviceSizeErr.Get() != "" }).ErrorMessage(devSizeErrText)
									})
								})
								ui.Row().Style(formRow, s.Align(s.Start)).Children(func() {
									ui.Column().Style(s.Width(200), s.Gap(2)).Children(func() {
										espCluLabel := ui.Text("ESP cluster size").Style(fieldLabelStyle)
										espCluInput := ui.TextInput(a.espCluster).Placeholder("Auto: recommended").Style(s.Width(s.Fill)).OnChange(func() { a.espClusterErr.Set("") }).Disabled(func() bool { return a.dataFormatIdx.Get() == 2 }).LabelledBy(espCluLabel).Description("FAT32 cluster size on the EFI System Partition. Leave empty for the automatic recommended cluster size for this ISO and device. Not used by the Single FAT32 layout.")
										espCluErrText := ui.Text(a.espClusterErr).Style(s.TextColor(s.Palette.Danger)).Hidden(func() bool { return a.espClusterErr.Get() == "" })
										a.espClusterEl = espCluInput

										espCluInput.Invalid(func() bool { return a.espClusterErr.Get() != "" }).ErrorMessage(espCluErrText)
									})
									ui.Column().Style(s.Width(210), s.Gap(2)).Children(func() {
										dataCluLabel := ui.Text("Data cluster size").Style(fieldLabelStyle)
										dataCluInput := ui.TextInput(a.dataCluster).Placeholder("Auto: recommended").Style(s.Width(s.Fill)).OnChange(func() { a.dataClusterErr.Set("") }).LabelledBy(dataCluLabel).Description(func() string {
											switch a.dataFormatIdx.Get() {
											case 1:
												return "FAT32 cluster size for the data partition. Leave empty for the automatic recommended cluster size."
											case 2:
												return "FAT32 cluster size for the single partition. Leave empty for the automatic recommended cluster size."
											default:
												return "exFAT cluster size for the data partition. Leave empty for the automatic recommended cluster size."
											}
										})
										dataCluErrText := ui.Text(a.dataClusterErr).Style(s.TextColor(s.Palette.Danger)).Hidden(func() bool { return a.dataClusterErr.Get() == "" })
										a.dataClusterEl = dataCluInput

										dataCluInput.Invalid(func() bool { return a.dataClusterErr.Get() != "" }).ErrorMessage(dataCluErrText)
									})
								})
								ui.Text("Sizes: MiB/GiB suffixes (e.g. 512MiB); empty = automatic recommendation for this ISO. Device size applies to new disk image files only.").Style(mutedStyle)
							})
						})
						ui.Text("Checks").Style(fieldLabelStyle)
						ui.Row().Style(formRow).Children(func() {
							ui.Column().Style(s.Gap(2)).Children(func() {
								flashBox := ui.Checkbox(a.checkFlash, "Bad-block / flash integrity check before writing (slow)").Description("Before writing, notwoe writes position-dependent test patterns to every block of the device and reads them back. This detects bad blocks and fake-capacity flash memory. It overwrites the whole device, then writing continues.")
								flashHint := ui.Text("Overwrites the whole device with test patterns first, to catch bad blocks and fake-capacity flash.").Style(mutedStyle)
								flashBox.DescribedBy(flashHint)
							})
						})
						ui.Column().Style(overridesStyle).Children(func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								ui.Icon(iconWarning).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Warning))
								ui.Text("Advanced overrides").Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Warning))
							})
							ui.Column().Style(s.Gap(2)).Children(func() {
								forceBox := ui.Checkbox(a.force, "Force (mounted device, resize, or image that is not Windows media)").Description("Allow writing to a mounted device, resizing an existing disk image file, or (in Windows mode) using an image that was not detected as Windows installation media.")
								forceHint := ui.Text(func() string {
									return forceHintText(a.modeIdx.Get(), a.isWindows.Get(), a.imageLoaded.Get())
								}).Style(mutedStyle)
								forceBox.DescribedBy(forceHint)
							})
							ui.Column().Style(s.Gap(2)).Children(func() {
								sysBox := ui.Checkbox(a.forceSystem, "Force system disk").Description("Allow writing to the disk that contains the root filesystem. This can destroy the running system.")
								sysHint := ui.Text("Allows writing to the disk that contains the running system. This can destroy the running system.").Style(mutedStyle).Role(ui.RoleAlert)
								sysBox.DescribedBy(sysHint)
							})
						})
					})
				})
			})
		})

		// --- Progress & status ---
		ui.Show(func() bool { return a.writing.Get() || a.progress.Get() > 0 }, func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.ProgressBar(a.progress).Label("Progress").Style(s.Grow(1))
					ui.Text(func() string { return fmt.Sprintf("%d%%", int(a.progress.Get()*100)) }).Style(s.FontWeight(s.Bold))
					ui.Show(func() bool { return a.writing.Get() }, func() {
						ui.Button("Cancel write").Label("Cancel write").Tooltip("Stop the write. The device may be left partially written.").OnClick(a.requestCancel)
					})
				})
				ui.Text(a.phase).Style(mutedStyle).Role(ui.RoleStatus)
			})
		})
		ui.Text(a.status).Role(ui.RoleStatus).Hidden(func() bool {
			return a.statusKind.Get() == 2 || strings.HasPrefix(a.status.Get(), "Bulk write complete:")
		}).Style(s.Dynamic(func() s.Attr {
			switch a.statusKind.Get() {
			case 1:
				return s.TextColor(s.Palette.Danger)
			case 2:
				return s.TextColor(s.Palette.Success)
			default:
				return s.Attr{}
			}
		}))
		// Success panel: the plain reassurance first, the technical
		// result (partitions, hashes) below it, copyable.
		ui.Show(func() bool {
			return a.statusKind.Get() == 2 || strings.HasPrefix(a.status.Get(), "Bulk write complete:")
		}, func() {
			ui.Column().Style(s.Of(s.Gap(6), s.Padding(12), s.Background(s.Palette.Surface), s.Radius(10))).Children(func() {
				ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
					ui.Icon(iconShieldOK).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Success))
					ui.Text(func() string { return successLead(a.status.Get()) }).Style(s.Dynamic(func() s.Attr {
						if a.statusKind.Get() == 2 {
							return s.TextColor(s.Palette.Success)
						}
						return s.TextColor(s.Palette.Warning)
					}), s.FontWeight(s.Bold)).Role(ui.RoleStatus)
				})
				ui.Text(a.status).Style(mutedStyle)
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.Button("Copy result").OnClick(func() {
						a.copyText(a.status.Peek())
						a.resultCopied.Set(true)
					})
					ui.Show(func() bool { return a.resultCopied.Get() }, func() {
						ui.Text("Copied").Style(mutedStyle)
					})
				})
			})
		})

		ui.Text(func() string {
			if a.bulkMode.Get() {
				return bulkReadinessText(a.imagePath.Get(), a.bulkTargets.Get(), a.modeIdx.Get(), a.imageLoaded.Get())
			}
			return readinessText(a.imagePath.Get(), a.devicePath.Get(), a.modeIdx.Get(), a.imageLoaded.Get())
		}).Style(s.Dynamic(func() s.Attr {
			ready := a.imageLoaded.Get() && strings.TrimSpace(a.devicePath.Get()) != ""
			if a.bulkMode.Get() {
				ready = a.imageLoaded.Get() && len(a.bulkTargets.Get()) > 0
			}
			if ready {
				return s.Of(s.FontWeight(s.Bold), s.TextColor(s.Palette.Success))
			}
			return s.TextColor(s.Palette.TextMuted)
		}))

		// --- Actions ---
		ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
			ui.Text("Device tools:").Style(mutedStyle)
			ui.Button("").Label("Repair bootloader").Tooltip("Rewrite the EFI System Partition from the selected image").Disabled(func() bool {
				return a.writing.Get() || a.bulkMode.Get() ||
					strings.TrimSpace(a.imagePath.Get()) == "" ||
					strings.TrimSpace(a.devicePath.Get()) == "" ||
					(!a.isWindows.Get() && !a.force.Get())
			}).OnClick(a.startRepair).Children(func() {
				ui.Icon(iconWrench).Style(s.Width(16), s.Height(16))
				ui.Text("Repair bootloader")
			})
			ui.Button("").Label("Check flash only").Tooltip("Destructive check of the whole device with test patterns. No image is written. (The checkbox above runs the same check before writing.)").Disabled(func() bool {
				return a.writing.Get() || a.bulkMode.Get() ||
					strings.TrimSpace(a.devicePath.Get()) == ""
			}).OnClick(a.startCheck).Children(func() {
				ui.Icon(iconWarning).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Warning))
				ui.Text("Check flash only")
			})
			ui.Spacer()
			ui.PrimaryButton("").Label("Write…").Tooltip("Write the selected image to the device (Ctrl+Enter)").KeyShortcuts(ui.Cmd, ui.KeyEnter).Disabled(func() bool {
				if a.writing.Get() || strings.TrimSpace(a.imagePath.Get()) == "" {
					return true
				}
				if a.bulkMode.Get() {
					return len(a.bulkTargets.Get()) == 0
				}
				return strings.TrimSpace(a.devicePath.Get()) == ""
			}).OnClick(func() {
				if a.bulkMode.Peek() {
					a.startBulkWrite()
				} else {
					a.startWrite()
				}
			}).Children(func() {
				ui.Icon(iconWrite).Style(s.Width(16), s.Height(16))
				ui.Text(func() string {
					if a.writing.Get() {
						return "Writing…"
					}
					if a.bulkMode.Get() && len(a.bulkTargets.Get()) > 0 {
						return fmt.Sprintf("Write to %d devices…", len(a.bulkTargets.Get()))
					}
					return "Write…"
				}).Style(s.NoWrap(true))
			})
		})

		ui.Show(func() bool {
			return a.imageLoaded.Get() && !a.isWindows.Get() && !a.force.Get() &&
				strings.TrimSpace(a.devicePath.Get()) != ""
		}, func() {
			ui.Text("Repair bootloader needs a Windows image. This image was not detected as one. Enable Force to try with an image that contains EFI boot files.").Style(mutedStyle)
		})
		ui.Show(func() bool { return a.bulkMode.Get() }, func() {
			ui.Text("The repair and flash check tools are unavailable in Bulk mode. Turn Bulk mode off to use them.").Style(mutedStyle)
		})

		// --- Update check (anchored footer status bar) ---
		ui.Column().Style(footerStyle).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Errored(func(err error, reset func()) {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text("Update check failed").Style(mutedStyle)
						ui.Button("Retry").OnClick(reset)
					})
				}, func() {
					ui.Loading(func() {
						ui.Text("Checking for updates…").Style(mutedStyle)
					}, func() {
						// Keep the release-page URL in a signal the Open
						// release page button reads (the async result
						// itself is computed off the main thread).
						ui.Watch(updateAsync.Get, func(info updateInfo, _ updateInfo) {
							a.updateURL.Set(info.url)
						})
						ui.Text(func() string { return updateAsync.Get().text }).Style(mutedStyle)
					})
				})
				ui.Show(func() bool { return a.updateURL.Get() != "" }, func() {
					ui.Button("").Label(func() string {
						return updateButtonLabel(a.updateURL.Get(), a.appImage)
					}).Tooltip("Open the GitHub release in your browser").OnClick(func() {
						ui.Current().OpenURL(a.updateURL.Peek())
					}).Children(func() {
						ui.Text(func() string { return updateButtonLabel(a.updateURL.Get(), a.appImage) })
					})
				})
				ui.Spacer()
				ui.Link("Help", "").Tooltip("Which mode should I choose? Repair vs. write, flash check").OnClick(func() { a.helpOpen.Set(true) })
				// A plain link, not a button: re-checking is ambient, and
				// the footer stays a slim status line. The prominent
				// buttons above appear only for update-available/failed.
				ui.Link("Check for updates", "").Tooltip("Check GitHub for the latest stable release").OnClick(func() { ui.Refresh(updateAsync) })
			})
		})

		// Confirmation warning dialog for destructive actions, drawn
		// inside the app like the password and help dialogs. When the
		// write will need administrator rights it also collects the
		// password, so the user is asked once. Escape/outside-click is
		// treated as Cancel by the watch below.
		ui.Watch(a.confirmOpen.Get, func(open, prev bool) {
			if prev && !open {
				a.resolveConfirm("", false)
			}
		})
		ui.Dialog(a.confirmOpen, func(panel ui.Element) {
			panel.Label(a.confirmHeadline)
			panel.Style(s.Dynamic(func() s.Attr {
				w := size.Get().Width - 32
				if w > 480 {
					w = 480
				}
				if w < 200 {
					w = 200
				}
				return s.Width(w)
			}))
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Icon(iconWarning).Style(s.Width(20), s.Height(20), s.TextColor(s.Palette.Warning))
				ui.Text(a.confirmHeadline).Style(s.FontWeight(s.Bold))
			})
			// Short plans read inline; long ones (bulk) scroll in a
			// bounded area so the buttons stay reachable.
			ui.Show(func() bool { return len(a.confirmSummary.Get()) <= 600 }, func() {
				ui.Text(a.confirmSummary)
			})
			ui.Show(func() bool { return len(a.confirmSummary.Get()) > 600 }, func() {
				ui.ScrollView().Style(s.Dynamic(func() s.Attr {
					h := size.Get().Height - 380
					if h < 140 {
						h = 140
					}
					if h > 320 {
						h = 320
					}
					return s.Height(h)
				})).ScrollbarStyle(ui.ScrollbarStyle{TrackWidth: 8, ThumbWidth: 4}).Children(func() {
					ui.Text(a.confirmSummary)
				})
			})
			ui.Show(func() bool { return a.confirmNeedsPw.Get() }, func() {
				ui.Text("Administrator rights are needed for this write. Enter your password. Only the writing steps run elevated, and notwoe stays open.")
				ui.TextInput(a.confirmPw).Placeholder("Password").Password(true).OnSubmit(a.submitConfirm).Label("Administrator password").Focus()
			})
			ui.Show(func() bool { return a.confirmErr.Get() != "" }, func() {
				ui.Text(a.confirmErr).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger))
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.PrimaryButton("Cancel").OnClick(func() { a.resolveConfirm("", false) })
				ui.Button(a.confirmVerb).Style(s.TextColor(s.Palette.Danger)).OnClick(a.submitConfirm)
			})
		})

		// Administrator password dialog (permission failures land here
		// via authenticateAuth/cancelAuth; Escape/outside-click is
		// treated as Cancel by the watch below).
		ui.Watch(a.authOpen.Get, func(open, prev bool) {
			if prev && !open && (a.pendingAuthReq != nil || a.pendingBulk != nil) {
				a.cancelAuth()
			}
		})
		ui.Dialog(a.authOpen, func(panel ui.Element) {
			panel.Label("Administrator permission needed")
			panel.Style(s.Dynamic(func() s.Attr {
				w := size.Get().Width - 32
				if w > 400 {
					w = 400
				}
				if w < 200 {
					w = 200
				}
				return s.Width(w)
			}))
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Icon(iconWarning).Style(s.Width(20), s.Height(20), s.TextColor(s.Palette.Warning))
				ui.Text("Administrator password needed").Style(s.FontWeight(s.Bold))
			})
			ui.Text(func() string { return a.authDialogTargetText() })
			ui.Show(func() bool { return a.authError.Get() != "" }, func() {
				ui.Text(a.authError).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger))
			})
			ui.TextInput(a.authPassword).Placeholder("Password").Password(true).OnSubmit(a.authenticateAuth).Label("Administrator password").Focus()
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button("Cancel").OnClick(a.cancelAuth)
				ui.PrimaryButton("Authenticate & write").OnClick(a.authenticateAuth)
			})
		})
		ui.Dialog(a.helpOpen, func(panel ui.Element) {
			panel.Label("Help")
			panel.Style(s.Dynamic(func() s.Attr {
				w := size.Get().Width - 32
				if w > 440 {
					w = 440
				}
				if w < 200 {
					w = 200
				}
				return s.Width(w)
			}))
			// The help body scrolls in a bounded area so the Close row
			// stays reachable on short windows; a dialog taller than
			// the window would strand it off-screen.
			ui.ScrollView().Style(s.Dynamic(func() s.Attr {
				h := size.Get().Height - 240
				if h < 180 {
					h = 180
				}
				if h > 520 {
					h = 520
				}
				return s.Height(h)
			})).ScrollbarStyle(ui.ScrollbarStyle{TrackWidth: 8, ThumbWidth: 4}).Children(func() {
				ui.Column().Style(s.Gap(8), s.PaddingRight(12)).Children(func() {
					ui.Text("Choosing a write mode").Style(s.FontWeight(s.Bold)).Role(ui.RoleHeading).Level(2)
					ui.Text("Windows mode partitions the drive (an EFI System Partition plus a data partition) so Windows Setup boots from it. Use it for Windows installation media. DD mode copies the image byte for byte with no partition table. Use it for Linux and other hybrid ISOs. The mode is normally picked automatically from the image contents. The warning above the mode control tells you when the selected mode may not boot.")
					ui.Text("Write vs. repair").Style(s.FontWeight(s.Bold)).Role(ui.RoleHeading).Level(2)
					ui.Text("Write replaces everything on the device. Repair bootloader rewrites only the EFI System Partition from a Windows image and leaves the data partition untouched. Use it when a Windows USB no longer boots but its files are fine.")
					ui.Text("Bulk mode").Style(s.FontWeight(s.Bold)).Role(ui.RoleHeading).Level(2)
					ui.Text("Tick several devices and they are all written in one session: preflighted together, confirmed once, then written one after another. Devices that need administrator rights are covered by a single password prompt. The final summary lists each device as done, failed, cancelled during the write, or not attempted. A partial batch can be run again by ticking only the devices that still need the image. The repair and standalone flash check tools are unavailable while Bulk mode is on.")
					ui.Text("Flash check").Style(s.FontWeight(s.Bold)).Role(ui.RoleHeading).Level(2)
					ui.Text("The flash check overwrites the whole device with test patterns and reads them back, to detect bad blocks and fake-capacity drives. It destroys all data on the device; run it on its own button for a standalone check, or tick it inside Advanced options to check before writing.")
					ui.Text("Administrator password").Style(s.FontWeight(s.Bold)).Role(ui.RoleHeading).Level(2)
					ui.Text("Physical drives need administrator rights. When a write needs them, the confirmation dialog asks for your password and elevates only the writing step. Never run the app itself with sudo.")
					ui.Text("First time? Try a disk image file").Style(s.FontWeight(s.Bold)).Role(ui.RoleHeading).Level(2)
					ui.Text("Type a new name such as disk.img as the device path to write into a file instead. No USB drive and no password needed. It is the safest way to learn the flow.")
				})
			})
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button("Close").OnClick(func() { a.helpOpen.Set(false) })
			})
		})
	})
}

func (a *guiApp) requestFromSignals() (writeRequest, error) {
	a.espSizeErr.Set("")
	a.espClusterErr.Set("")
	a.dataClusterErr.Set("")
	a.deviceSizeErr.Set("")
	modes := []string{"dd", "windows"}
	dataFormats := []string{"exfat", "fat32", "fat32"}
	bootModes := []string{"uefi", "legacy"}
	styles := []string{"gpt", "mbr"}
	layout := "standard"
	if a.dataFormatIdx.Peek() == 2 {
		layout = "single-fat32"
	}
	req := writeRequest{
		imagePath:       strings.TrimSpace(a.imagePath.Peek()),
		devicePath:      strings.TrimSpace(a.devicePath.Peek()),
		mode:            modes[a.modeIdx.Peek()],
		layout:          layout,
		bootMode:        bootModes[a.bootIdx.Peek()],
		partitionStyle:  styles[a.partStyleIdx.Peek()],
		dataFormat:      dataFormats[a.dataFormatIdx.Peek()],
		label:           strings.TrimSpace(a.label.Peek()),
		verify:          a.verify.Peek(),
		checkIntegrity:  a.checkFlash.Peek(),
		integrityPasses: 1,
		force:           a.force.Peek(),
		forceSystem:     a.forceSystem.Peek(),
	}
	if v := strings.TrimSpace(a.espSize.Peek()); v != "" {
		n, err := notwoe.ParseSize(v)
		if err != nil || n <= 0 {
			a.espSizeErr.Set(sizeFieldError("ESP size", v))
			return req, fmt.Errorf("invalid ESP size %q", v)
		}
		req.espSize = n
	}
	if v := strings.TrimSpace(a.espCluster.Peek()); v != "" {
		n, err := notwoe.ParseSize(v)
		if err != nil || n <= 0 {
			a.espClusterErr.Set(sizeFieldError("ESP cluster size", v))
			return req, fmt.Errorf("invalid ESP cluster size %q", v)
		}
		req.espClusterSize = n
	}
	if v := strings.TrimSpace(a.dataCluster.Peek()); v != "" {
		n, err := notwoe.ParseSize(v)
		if err != nil || n <= 0 {
			a.dataClusterErr.Set(sizeFieldError("data cluster size", v))
			return req, fmt.Errorf("invalid data cluster size %q", v)
		}
		req.dataClusterSize = n
	}
	if v := strings.TrimSpace(a.deviceSize.Peek()); v != "" {
		n, err := notwoe.ParseSize(v)
		if err != nil || n <= 0 {
			a.deviceSizeErr.Set(sizeFieldError("device size", v))
			return req, fmt.Errorf("invalid device size %q", v)
		}
		req.deviceSize = n
	}
	return req, nil
}

// executeConfirmed runs one confirmed single-device operation on the
// worker goroutine. When needsPw is set, the password collected by the
// warning dialog runs the operation elevated through the helper (the
// prepared operation is already closed by the caller; the helper
// re-prepares on its side). A rejected password reopens the password
// dialog and reports errAuthReopened. Otherwise execute runs the
// prepared operation in-process.
func (a *guiApp) executeConfirmed(ctx *ui.Context, req writeRequest, needsPw bool, pw string, execute func(prog *notwoe.ProgressReporter) (string, error)) (string, error) {
	onProg := func(frac float64, phase string) {
		ctx.Post(func() {
			a.progress.Set(frac)
			a.phase.Set(phase)
			if a.win != nil {
				a.win.SetProgressBar(mygo.ProgressBar{Value: frac})
			}
		})
	}
	prog := notwoe.NewProgress(nil, false, 0).OnProgress(func(frac float64, phase string, _done, _total int64) {
		onProg(frac, phase)
	}).CancelWhen(func() bool { return a.cancelOp.Load() })
	if needsPw {
		result, err := a.runElevated(req, pw, onProg)
		prog.Finish()
		if err != nil && errors.Is(err, errAuthFailed) && !a.cancelOp.Load() && !errors.Is(err, notwoe.ErrCancelled) {
			a.reopenAuthDialog(ctx, req, "Incorrect password. Please try again.")
			return "", errAuthReopened
		}
		return result, err
	}
	result, err := execute(prog)
	prog.Finish()
	return result, err
}

// reopenAuthDialog queues req for an elevated retry in the password
// dialog with an inline error (used when the password collected by the
// warning dialog was rejected). It runs on a worker goroutine and posts
// to the main thread.
func (a *guiApp) reopenAuthDialog(ctx *ui.Context, req writeRequest, msg string) {
	ctx.Post(func() {
		reqCopy := req
		a.pendingAuthReq = &reqCopy
		a.authPassword.Set("")
		a.authError.Set(msg)
		a.progress.Set(0)
		a.phase.Set("Waiting for administrator password…")
		a.setStatus(msg, 1)
		if a.win != nil {
			a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
		}
		a.authOpen.Set(true)
	})
}

// writeFailed handles a write/repair failure on the worker goroutine:
// permission failures open the password dialog for an elevated retry,
// everything else is reported as a terminal status.
func (a *guiApp) writeFailed(ctx *ui.Context, req writeRequest, err error) {
	if a.cancelOp.Load() || errors.Is(err, notwoe.ErrCancelled) {
		ctx.Post(func() {
			a.writing.Set(false)
			a.progress.Set(0)
			a.phase.Set("")
			a.setStatus(cancelledStatus, 1)
			a.clearTaskbarProgress()
		})
		return
	}
	if isPermissionError(err) {
		// Ask for the administrator password in our own dialog;
		// only the write step then runs elevated (see
		// authenticateAuth/runElevatedHelper). This window
		// stays open and unprivileged throughout.
		reqCopy := req
		ctx.Post(func() {
			a.pendingAuthReq = &reqCopy
			a.authPassword.Set("")
			a.authError.Set("")
			a.authOpen.Set(true)
			a.phase.Set("Waiting for administrator password…")
			a.setStatus("", 0) // phase line already says it; don't duplicate
		})
		return
	}
	ctx.Post(func() {
		a.writing.Set(false)
		a.progress.Set(0)
		a.phase.Set("")
		a.setStatus(err.Error(), 1)
		a.clearTaskbarProgress()
	})
}

// startBulkWrite writes the selected image to every device in
// bulkTargets, one after another in a single session: all devices are
// preflighted and confirmed together, then written sequentially.
// Devices needing administrator rights are collected and run elevated
// after one password prompt (see runBulkElevated). Per-device outcomes
// are reported together at the end; one failure does not stop the rest.
func (a *guiApp) startBulkWrite() {
	if a.writing.Peek() {
		return
	}
	ctx := ui.Current()
	baseReq, err := a.requestFromSignals()
	if err != nil {
		a.setStatus("", 0)
		a.focusFirstInvalidField(ctx)
		return
	}
	targets := slices.Clone(a.bulkTargets.Peek())
	if len(targets) == 0 {
		a.setStatus("Add at least one device in Bulk mode.", 1)
		return
	}
	a.cancelOp.Store(false)
	a.writing.Set(true)
	a.progress.Set(0)
	a.phase.Set("Preparing…")
	a.setStatus("", 0) // phase line already says it; don't duplicate
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
	}
	go func() {
		n := len(targets)
		reqs := make([]writeRequest, n)
		preps := make([]*preparedWrite, n)
		summaries := make([]string, n)
		results := make([]string, n)
		errs := make([]error, n)
		var elevatedIdx []int
		var failures []string
		for i, t := range targets {
			req := baseReq
			req.devicePath = t
			reqs[i] = req
			prep, perr := prepareWrite(req)
			if perr != nil {
				if isPermissionError(perr) {
					// Cannot even probe this device unprivileged:
					// queue it for the elevated phase like an
					// execute-time permission failure.
					errs[i] = perr
					elevatedIdx = append(elevatedIdx, i)
					summaries[i] = fmt.Sprintf("Device: %s (needs administrator rights; will be written elevated)", deviceDisplayName(t))
					continue
				}
				failures = append(failures, fmt.Sprintf("%s: %v", deviceDisplayName(t), perr))
				continue
			}
			preps[i] = prep
			summaries[i] = prep.summary
		}
		if len(failures) > 0 {
			for _, p := range preps {
				if p != nil {
					p.close()
				}
			}
			ctx.Post(func() {
				a.writing.Set(false)
				a.progress.Set(0)
				a.phase.Set("")
				a.setStatus(fmt.Sprintf("Bulk write stopped before writing anything. %d of %d devices failed preflight:\n%s\nUntick those devices and try again. The rest passed.", len(failures), n, strings.Join(failures, "\n")), 1)
				a.clearTaskbarProgress()
			})
			return
		}
		joined := fmt.Sprintf("BULK WRITE: this image will be written to %d devices.\n\n%s", n, strings.Join(summaries, "\n---\n"))
		// Devices predicted to need administrator rights (physical and
		// not writable, or already queued elevated at preflight) get
		// their password from the warning dialog itself, so the batch
		// is asked about once.
		needsPwDev := make([]bool, n)
		needsPwAny := false
		for i, t := range targets {
			if preps[i] == nil || a.needsPassword(t) {
				needsPwDev[i] = true
				needsPwAny = true
			}
		}
		pw, ok := a.confirm(ctx, "bulk", joined, needsPwAny)
		if !ok {
			for _, p := range preps {
				if p != nil {
					p.close()
				}
			}
			ctx.Post(func() {
				a.writing.Set(false)
				a.progress.Set(0)
				a.phase.Set("")
				a.setStatus("Cancelled.", 0)
				a.clearTaskbarProgress()
			})
			return
		}
		progFunc := func(i int) func(float64, string) {
			return func(frac float64, phase string) {
				overall := (float64(i) + frac) / float64(n)
				ctx.Post(func() {
					a.progress.Set(overall)
					a.phase.Set(fmt.Sprintf("Device %d of %d: %s", i+1, n, phase))
					if a.win != nil {
						a.win.SetProgressBar(mygo.ProgressBar{Value: overall})
					}
				})
			}
		}
		makeProg := func(i int) *notwoe.ProgressReporter {
			fn := progFunc(i)
			return notwoe.NewProgress(nil, false, 0).OnProgress(func(frac float64, phase string, _done, _total int64) {
				fn(frac, phase)
			}).CancelWhen(func() bool { return a.cancelOp.Load() })
		}
		executed := make([]bool, n)
		authRejected := false
		for i, prep := range preps {
			if needsPwDev[i] && pw != "" {
				if prep != nil {
					prep.close()
				}
				if a.cancelOp.Load() {
					errs[i] = errBulkNotAttempted
					continue
				}
				res, rerr := a.runElevated(reqs[i], pw, progFunc(i))
				executed[i] = true
				switch {
				case rerr == nil:
					results[i] = res
				case a.cancelOp.Load() || errors.Is(rerr, notwoe.ErrCancelled):
					errs[i] = notwoe.ErrCancelled
				case errors.Is(rerr, errAuthFailed):
					// Rejected password: queue for the password
					// dialog retry below with the rest untouched.
					errs[i] = rerr
					authRejected = true
					if !slices.Contains(elevatedIdx, i) {
						elevatedIdx = append(elevatedIdx, i)
					}
				default:
					errs[i] = rerr
				}
				continue
			}
			if prep == nil {
				continue // queued for elevation during preflight
			}
			if a.cancelOp.Load() {
				errs[i] = errBulkNotAttempted
				continue
			}
			prog := makeProg(i)
			res, werr := prep.execute(prog)
			prog.Finish()
			executed[i] = true
			switch {
			case werr == nil:
				results[i] = res
			case a.cancelOp.Load() || errors.Is(werr, notwoe.ErrCancelled):
				errs[i] = notwoe.ErrCancelled
			case isPermissionError(werr):
				errs[i] = werr // placeholder, replaced by the elevated run
				elevatedIdx = append(elevatedIdx, i)
			default:
				errs[i] = werr
			}
		}
		for i, p := range preps {
			if p != nil && !executed[i] {
				p.close()
			}
		}
		slices.Sort(elevatedIdx)
		bulk := &bulkPending{targets: targets, results: results, errs: errs, elevatedIdx: elevatedIdx}
		if len(elevatedIdx) > 0 && !a.cancelOp.Load() {
			for _, idx := range elevatedIdx {
				bulk.reqs = append(bulk.reqs, reqs[idx])
			}
			if pw != "" && !authRejected {
				// The warning dialog already collected a password
				// that was accepted for the predicted devices: run
				// the remaining queued devices elevated with it
				// instead of asking again.
				a.runBulkElevated(ctx, bulk, pw)
				return
			}
			ctx.Post(func() {
				a.pendingBulk = bulk
				a.authPassword.Set("")
				if authRejected {
					a.authError.Set("Incorrect password. Please try again.")
					a.setStatus("Incorrect password. Please try again.", 1)
				} else {
					a.authError.Set("")
				}
				a.authOpen.Set(true)
				a.phase.Set("Waiting for administrator password…")
			})
			return
		}
		if a.cancelOp.Load() {
			for _, idx := range elevatedIdx {
				if errs[idx] != nil && !errors.Is(errs[idx], notwoe.ErrCancelled) {
					errs[idx] = errBulkNotAttempted
				}
			}
		}
		a.finishBulk(ctx, bulk)
	}()
}

func (a *guiApp) startWrite() {
	if a.writing.Peek() {
		return // already running: never ask twice for one click
	}
	ctx := ui.Current()
	req, err := a.requestFromSignals()
	if err != nil {
		// Size-field errors speak through the field itself (invalid
		// state + message + focus); the status line stays out of it.
		a.setStatus("", 0)
		a.focusFirstInvalidField(ctx)
		return
	}
	a.cancelOp.Store(false)
	a.writing.Set(true)
	a.progress.Set(0)
	a.phase.Set("Preparing…")
	a.setStatus("", 0) // phase line already says it; don't duplicate
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
	}
	go func() {
		fail := func(err error) { a.writeFailed(ctx, req, err) }
		prep, err := prepareWrite(req)
		if err != nil {
			fail(err)
			return
		}
		needsPw := a.needsPassword(req.devicePath)
		pw, ok := a.confirm(ctx, "write", prep.summary, needsPw)
		if !ok {
			prep.close()
			ctx.Post(func() {
				a.writing.Set(false)
				a.progress.Set(0)
				a.phase.Set("")
				a.setStatus("Cancelled.", 0)
				a.clearTaskbarProgress()
			})
			return
		}
		if a.cancelOp.Load() {
			prep.close()
			fail(notwoe.ErrCancelled)
			return
		}
		var resultText string
		var werr error
		if needsPw {
			// The warning dialog already collected the password: run
			// only the write elevated, no second prompt.
			prep.close()
			resultText, werr = a.executeConfirmed(ctx, req, true, pw, nil)
		} else {
			resultText, werr = a.executeConfirmed(ctx, req, false, "", prep.execute)
		}
		if errors.Is(werr, errAuthReopened) {
			return
		}
		if werr != nil {
			fail(werr)
			return
		}
		ctx.Post(func() {
			a.writing.Set(false)
			a.clearTaskbarProgress()
			a.setStatus(resultText, 2)
		})
	}()
}

// ipcTempDir returns a fresh directory for GUI↔helper IPC files
// (request, progress, cancel). On Unix it is always directly under
// /tmp, NOT $TMPDIR: $TMPDIR can point inside a private mount (an
// AppImage runtime dir, a sandboxed session) that the elevated
// helper's new session cannot see, so it fails with "opening
// progress file: no such file or directory". /tmp is shared across
// those sessions. The directory is made traversable so the helper
// can reach the files whatever its uid mapping.
func ipcTempDir() (string, error) {
	base := os.TempDir()
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "notwoe-ipc-*")
	if err != nil && base != os.TempDir() {
		// /tmp unusable (rare): fall back to the session temp dir.
		dir, err = os.MkdirTemp(os.TempDir(), "notwoe-ipc-*")
	}
	if err != nil {
		return "", err
	}
	_ = os.Chmod(dir, 0o755)
	return dir, nil
}

// runElevatedHelper runs the write in an elevated helper process
// (the write-helper subcommand of this binary, started via pkexec /
// an administrator prompt / UAC) and streams its progress back through
// onProgress. The GUI process itself stays unprivileged and open.
func (a *guiApp) runElevatedHelper(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error) {
	ipcDir, err := ipcTempDir()
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(ipcDir)
	reqPath := filepath.Join(ipcDir, "request.json")
	reqFile, err := os.OpenFile(reqPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(fromRequest(req))
	if err != nil {
		reqFile.Close()
		return "", err
	}
	if _, err := reqFile.Write(data); err != nil {
		reqFile.Close()
		return "", err
	}
	reqFile.Close()

	progPath := filepath.Join(ipcDir, "progress.jsonl")
	progFile, err := os.OpenFile(progPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	progFile.Close()

	wait, waitable, err := startElevatedHelper(reqPath, progPath, password)
	if err != nil {
		return "", fmt.Errorf("starting elevated writer: %w", err)
	}
	var doneCh chan error
	if waitable {
		doneCh = make(chan error, 1)
		go func() { doneCh <- wait() }()
	}

	cancelPath := progPath + ".cancel" // cleaned up with ipcDir

	var offset int64
	deadline := time.Now().Add(30 * time.Minute)
	for {
		// The helper polls for this file between chunks (see
		// runWriteHelper); creating it is how Cancel write reaches an
		// elevated process we cannot signal.
		if a.cancelOp.Load() {
			_ = os.WriteFile(cancelPath, []byte("cancel\n"), 0o644)
		}
		// drain reads any new complete progress lines. done reports
		// whether the finished line was seen.
		drain := func() (done bool, result string, err error) {
			f, oerr := os.Open(progPath)
			if oerr != nil {
				return false, "", nil
			}
			defer f.Close()
			if _, serr := f.Seek(offset, 0); serr != nil {
				return false, "", nil
			}
			raw, _ := io.ReadAll(f)
			text := string(raw)
			if !strings.HasSuffix(text, "\n") {
				if i := strings.LastIndexByte(text, '\n'); i >= 0 {
					text = text[:i+1]
				} else {
					text = ""
				}
			}
			offset += int64(len(text))
			for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
				if line == "" {
					continue
				}
				var pr helperProgress
				if json.Unmarshal([]byte(line), &pr) != nil {
					continue
				}
				if pr.Finished {
					if pr.Error != "" {
						return true, "", fmt.Errorf("%s", pr.Error)
					}
					return true, pr.Result, nil
				}
				if onProgress != nil {
					onProgress(pr.Fraction, pr.Phase)
				}
			}
			return false, "", nil
		}
		if done, result, derr := drain(); done {
			return result, derr
		}
		select {
		case werr := <-doneCh:
			// The helper may have written its finished line and
			// exited between the drain above and this select:
			// drain once more before declaring no result.
			if done, result, derr := drain(); done {
				return result, derr
			}
			if werr != nil {
				return "", werr
			}
			return "", fmt.Errorf("elevated writer exited without a result")
		case <-time.After(100 * time.Millisecond):
			if time.Now().After(deadline) {
				return "", fmt.Errorf("timed out waiting for elevated writer")
			}
		}
	}
}

// updateInfo is the rendered update-check result: the status line and,
// when an update is available, the release page to open.
type updateInfo struct {
	text string
	url  string
}

// updateButtonLabel names the release-page button: on an AppImage the
// release asset to grab is the new AppImage itself, so say what the
// click downloads.
func updateButtonLabel(url string, appImage bool) string {
	if appImage && url != "" {
		return "Download AppImage update"
	}
	return "Open release page"
}

// updateStatusText fetches the latest stable release and renders the
// one-line status shown in the footer.
func (a *guiApp) updateStatusText(ctx context.Context) (updateInfo, error) {
	info, err := a.checkUpdate(ctx)
	if err != nil {
		return updateInfo{}, err
	}
	if notwoe.UpdateAvailable(notwoe.Version, info.TagName) {
		return updateInfo{text: "Update available: " + info.TagName, url: info.HTMLURL}, nil
	}
	if _, ok := notwoe.CompareVersions(notwoe.Version, info.TagName); !ok {
		return updateInfo{text: "Latest: " + info.TagName + " (dev build)"}, nil
	}
	return updateInfo{text: "Up to date (" + notwoe.Version + ")"}, nil
}

// startRepair rewrites the target's EFI System Partition from the
// selected image (bootloader repair), leaving other partitions untouched.
func (a *guiApp) startRepair() {
	if a.writing.Peek() {
		return
	}
	ctx := ui.Current()
	req, err := a.requestFromSignals()
	if err != nil {
		a.setStatus("", 0)
		a.focusFirstInvalidField(ctx)
		return
	}
	req.action = "repair"
	req.bootMode = "" // auto-detect from the existing partition table
	req.checkIntegrity = false
	a.cancelOp.Store(false)
	a.writing.Set(true)
	a.progress.Set(0)
	a.phase.Set("Preparing…")
	a.setStatus("", 0) // phase line already says it; don't duplicate
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
	}
	go func() {
		fail := func(err error) { a.writeFailed(ctx, req, err) }
		prep, err := prepareRepair(req)
		if err != nil {
			fail(err)
			return
		}
		needsPw := a.needsPassword(req.devicePath)
		pw, ok := a.confirm(ctx, "repair", prep.summary, needsPw)
		if !ok {
			prep.close()
			ctx.Post(func() {
				a.writing.Set(false)
				a.setStatus("Cancelled.", 0)
				a.clearTaskbarProgress()
			})
			return
		}
		if a.cancelOp.Load() {
			prep.close()
			fail(notwoe.ErrCancelled)
			return
		}
		var result string
		var rerr error
		if needsPw {
			prep.close()
			result, rerr = a.executeConfirmed(ctx, req, true, pw, nil)
		} else {
			result, rerr = a.executeConfirmed(ctx, req, false, "", prep.executeRepair)
		}
		if errors.Is(rerr, errAuthReopened) {
			return
		}
		if rerr != nil {
			fail(rerr)
			return
		}
		ctx.Post(func() {
			a.writing.Set(false)
			a.clearTaskbarProgress()
			a.setStatus(result, 2)
		})
	}()
}

// startCheck runs a standalone destructive bad-block/flash-integrity check
// on the selected device (no image involved).
func (a *guiApp) startCheck() {
	if a.writing.Peek() {
		return
	}
	ctx := ui.Current()
	req := writeRequest{
		devicePath:      strings.TrimSpace(a.devicePath.Peek()),
		force:           a.force.Peek(),
		forceSystem:     a.forceSystem.Peek(),
		checkIntegrity:  true,
		integrityPasses: 1,
		action:          "check",
	}
	if req.devicePath == "" {
		a.setStatus("Choose a device to check flash integrity.", 1)
		return
	}
	a.cancelOp.Store(false)
	a.writing.Set(true)
	a.progress.Set(0)
	a.phase.Set("Preparing…")
	a.setStatus("", 0) // phase line already says it; don't duplicate
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
	}
	go func() {
		fail := func(err error) { a.writeFailed(ctx, req, err) }
		prep, err := prepareCheck(req)
		if err != nil {
			fail(err)
			return
		}
		needsPw := a.needsPassword(req.devicePath)
		pw, ok := a.confirm(ctx, "check", prep.summary, needsPw)
		if !ok {
			ctx.Post(func() {
				a.writing.Set(false)
				a.progress.Set(0)
				a.phase.Set("")
				a.setStatus("Cancelled.", 0)
				a.clearTaskbarProgress()
			})
			return
		}
		if a.cancelOp.Load() {
			fail(notwoe.ErrCancelled)
			return
		}
		var result string
		var rerr error
		if needsPw {
			result, rerr = a.executeConfirmed(ctx, req, true, pw, nil)
		} else {
			result, rerr = a.executeConfirmed(ctx, req, false, "", prep.executeCheck)
		}
		if errors.Is(rerr, errAuthReopened) {
			return
		}
		if rerr != nil {
			fail(rerr)
			return
		}
		ctx.Post(func() {
			a.writing.Set(false)
			a.clearTaskbarProgress()
			a.setStatus(result, 2)
		})
	}()
}

func (a *guiApp) clearTaskbarProgress() {
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{})
	}
}

func main() {
	if len(os.Args) >= 4 && os.Args[1] == "write-helper" {
		os.Exit(runWriteHelper(os.Args[2], os.Args[3]))
	}
	// Report the packaged version (mygo.json) when no link-time stamp
	// was given, so update checks compare real versions.
	notwoe.Version = guiVersion(notwoe.Version, mygoJSON)
	a := newApp()
	mygo.App.WhenReady(func() {
		// Follow the desktop's light/dark appearance automatically
		// (the palette tokens this view uses resolve per appearance).
		// Stated explicitly rather than relying on the unset default,
		// and set here where the app loop is running.
		mygo.Theme.SetSource(mygo.ThemeSystem)
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "notwoe",
			Width:     760,
			Height:    720,
			MinWidth:  400,
			MinHeight: 480,
			StateKey:  "main",
			Content:   ui.View(a.view),
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
