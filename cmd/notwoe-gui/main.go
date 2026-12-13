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
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/rizdarmwn/notwoe"
)

var (
	pageStyle    = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(20), s.Gap(16))
	compactPage  = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12), s.Gap(12))
	titleStyle   = s.Of(s.FontSize(26), s.FontWeight(s.Bold))
	smallTitle   = s.Of(s.FontSize(20), s.FontWeight(s.Bold))
	sectionStyle = s.Of(s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(s.Palette.TextMuted))
	mutedStyle   = s.TextColor(s.Palette.TextMuted)
	formRow      = s.Of(s.Gap(8), s.Wrap(true))
	optionsStyle = s.Of(s.Gap(10), s.Padding(12), s.Background(s.Palette.Surface), s.Radius(10))
)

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

	iconUSB     = ui.MustParseSVG(usbSVG)
	iconDisc    = ui.MustParseSVG(discSVG)
	iconDrive   = ui.MustParseSVG(hardDriveSVG)
	iconSliders = ui.MustParseSVG(slidersSVG)
	iconRefresh = ui.MustParseSVG(refreshSVG)
	iconFolder  = ui.MustParseSVG(folderOpenSVG)
	iconWrite   = ui.MustParseSVG(downloadSVG)
	iconWarning = ui.MustParseSVG(sirenSVG)
)

// sectionHeading renders a small bold section label with its icon.
func sectionHeading(icon *ui.SVG, title string) {
	ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
		ui.Icon(icon).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.TextMuted))
		ui.Text(title).Style(sectionStyle)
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
	deviceDefault string // suggested device size text for a new disk-image file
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

	// Injectable dependencies (tests replace these).
	listDevices func() ([]notwoe.DeviceInfo, error)
	pickImage   func() (string, error)
	confirm     func(summary string) bool
	runElevated func(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error)

	imagePath     *ui.Signal[string]
	imageDisplay  *ui.Signal[string] // what the image box shows: basename, or full path on Alt+hover
	devicePath    *ui.Signal[string]
	deviceChoice  *ui.Signal[string]
	deviceManual  bool            // user picked from the selector at least once (main thread only)
	modeIdx       *ui.Signal[int] // 0 DD, 1 Windows (auto-selected on image load)
	modeIsAuto    *ui.Signal[bool]
	partStyleIdx  *ui.Signal[int] // 0 gpt, 1 mbr
	dataFormatIdx *ui.Signal[int] // 0 exFAT (default), 1 FAT32 (data partition)
	installSize   *ui.Signal[int64]
	authOpen      *ui.Signal[bool]
	authError     *ui.Signal[string]
	authPassword  *ui.Signal[string]
	label         *ui.Signal[string]
	espSize       *ui.Signal[string]
	deviceSize    *ui.Signal[string]
	verify        *ui.Signal[bool]
	force         *ui.Signal[bool]
	forceSystem   *ui.Signal[bool]
	isWindows     *ui.Signal[bool]
	imageLoaded   *ui.Signal[bool]
	imageHasBoot  *ui.Signal[bool]

	writing    *ui.Signal[bool]
	progress   *ui.Signal[float64]
	phase      *ui.Signal[string]
	status     *ui.Signal[string]
	statusKind *ui.Signal[int] // 0 neutral, 1 error, 2 success
}

func newApp() *guiApp {
	a := &guiApp{
		listDevices:   notwoe.ListDevices,
		imagePath:     ui.NewSignal(""),
		imageDisplay:  ui.NewSignal(""),
		devicePath:    ui.NewSignal(""),
		deviceChoice:  ui.NewSignal(""),
		modeIdx:       ui.NewSignal(0),
		modeIsAuto:    ui.NewSignal(false),
		partStyleIdx:  ui.NewSignal(0),
		dataFormatIdx: ui.NewSignal(0),
		installSize:   ui.NewSignal(int64(0)),
		authOpen:      ui.NewSignal(false),
		authError:     ui.NewSignal(""),
		authPassword:  ui.NewSignal(""),
		label:         ui.NewSignal(""),
		espSize:       ui.NewSignal(""),
		deviceSize:    ui.NewSignal(""),
		verify:        ui.NewSignal(true),
		force:         ui.NewSignal(false),
		forceSystem:   ui.NewSignal(false),
		isWindows:     ui.NewSignal(false),
		imageLoaded:   ui.NewSignal(false),
		imageHasBoot:  ui.NewSignal(false),
		writing:       ui.NewSignal(false),
		progress:      ui.NewSignal(0.0),
		phase:         ui.NewSignal(""),
		status:        ui.NewSignal("Select an image and a device to get started."),
		statusKind:    ui.NewSignal(0),
	}
	a.pickImage = a.dialogPickImage
	a.confirm = a.dialogConfirm
	a.runElevated = a.runElevatedHelper
	return a
}

// noDevicePlaceholder is shown in the device selector while no removable
// device exists (the single Select has no placeholder API, so the choice
// signal itself holds this sentinel; it matches no device label).
const noDevicePlaceholder = "Select device here"

// deviceLabel is the Select option text. It shows model and size (and
// serial when available) exactly once; the path itself is shown once, in
// the device-path field the selection fills.
func deviceLabel(d notwoe.DeviceInfo) string {
	model := d.Model
	if model == "" {
		model = "Disk"
	}
	label := fmt.Sprintf("%s — %s", model, notwoe.FormatBytes(d.Size))
	if d.Serial != "" {
		label += " — " + d.Serial
	}
	return label
}

// autoModeText describes who chose the current mode: the image inspection
// (auto) or the user (manual). modeIdx 0 is DD, 1 is Windows.
func autoModeText(modeIsAuto, isWindows, loaded bool) string {
	switch {
	case !loaded:
		return "Choose an image — the mode will be auto-selected."
	case !modeIsAuto:
		return "Selected manually."
	case isWindows:
		return "Auto-selected: Windows — Windows installation media detected."
	default:
		return "Auto-selected: DD — non-Windows image."
	}
}

// removableOnly filters a device list to removable devices (the picker
// never offers fixed/internal disks; a disk-image file can still be typed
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
			return "Windows mode is for Windows installation media. This image was not detected as one: the write will be refused unless Force is enabled, and forced Windows-mode writes of non-Windows images will not boot as Windows Setup."
		}
		return ""
	}
	// DD mode (0)
	if isWindows {
		return "DD mode copies this Windows image byte-for-byte with no EFI System Partition, so UEFI Setup may fail to boot — especially when install.wim exceeds 4 GiB. Use Windows mode for Windows media."
	}
	if hasBoot {
		return "DD mode copies this image byte-for-byte and overwrites the entire target device. That works for hybrid bootable ISOs (such as most Linux installers — verified with Alpine Linux and CachyOS); a non-hybrid ISO may not boot from USB."
	}
	return "DD mode copies this image byte-for-byte and overwrites the entire target device. No bootable El Torito entry was detected in this image, so it may not boot from USB at all."
}

// warningText reads the current signals (in a binding) and returns the
// warning to show, or "" for none.
func (a *guiApp) warningText() string {
	return warningFor(a.modeIdx.Get(), a.isWindows.Get(), a.imageHasBoot.Get(), a.imageLoaded.Get())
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
func (a *guiApp) authenticateAuth() {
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
			if rerr != nil && errors.Is(rerr, errAuthFailed) {
				// Wrong password: reopen the dialog for another
				// attempt instead of failing the write outright.
				a.pendingAuthReq = req
				a.authPassword.Set("")
				a.authError.Set("Incorrect password — please try again.")
				a.progress.Set(0)
				a.phase.Set("Waiting for administrator password…")
				a.setStatus("Incorrect password — please try again.", 1)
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

// cancelAuth aborts the pending elevated write (dialog Cancel button, or
// Escape/outside-click closing the dialog, detected by the auth Watch).
func (a *guiApp) cancelAuth() {
	a.pendingAuthReq = nil
	a.authPassword.Set("")
	a.authOpen.Set(false)
	a.writing.Set(false)
	a.progress.Set(0)
	a.phase.Set("")
	a.setStatus("Cancelled — permission denied. notwoe needs administrator rights to write to this device.", 1)
	a.clearTaskbarProgress()
}

func (a *guiApp) dialogConfirm(summary string) bool {
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:             a.win,
		Type:               mygo.MessageWarning,
		Message:            "Wipe this drive clean? All data on it will be permanently deleted.",
		Detail:             summary,
		Buttons:            []string{"Cancel", "Write"},
		DestructiveButtons: []int{1},
		DefaultButton:      0,
		CancelButton:       0,
	})
	return err == nil && res.Button == 1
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
	deviceLabels := ui.NewMemoFunc(func() []string {
		devs := devicesAsync.Get()
		labels := make([]string, 0, len(devs))
		for _, d := range devs {
			labels = append(labels, deviceLabel(d))
		}
		return labels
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
			kindLine = fmt.Sprintf("Windows installation media — %s (%s)", info.Windows.InstallImage, notwoe.FormatBytes(info.Windows.InstallImageSz))
		case (info.Windows.HasUEFIBoot || info.Windows.HasBootWim) && info.Windows.InstallImage == "":
			kindLine = "Windows-like media — but no install image (sources/install.wim/.esd/.swm) was found"
		case hasBoot:
			kindLine = "Linux image — DD mode applies"
		default:
			kindLine = "Non-Windows image — DD mode applies"
		}
		sum := imageSummary{text: b.String(), kindLine: kindLine, isWindows: info.Windows.IsWindows, hasBoot: hasBoot, installSize: info.Windows.InstallImageSz}
		if info.Windows.IsWindows {
			if esp, dev, serr := notwoe.SuggestedSizes(src); serr == nil {
				sum.espDefault = formatSizeInput(esp)
				sum.deviceDefault = formatSizeInput(dev)
			}
		} else {
			// DD: a new disk-image file needs exactly the image size
			// (rounded up to a MiB).
			sum.deviceDefault = formatSizeInput((info.ImageSize + (1 << 20) - 1) &^ ((1 << 20) - 1))
		}
		return sum, nil
	})
	// The image box shows only the file name for an existing image; the
	// full path appears while Alt is held during a hover over the box,
	// and text being typed (a path that does not exist yet) is shown as-is.
	imageHover := ui.NewSignal(false)
	ui.Watch(func() string {
		full := a.imagePath.Get()
		if full == "" {
			return ""
		}
		if imageHover.Get() && ctx.Modifiers()&ui.Alt != 0 {
			return full
		}
		if _, err := os.Stat(full); err == nil {
			return filepath.Base(full)
		}
		return full
	}, func(v, _ string) {
		a.imageDisplay.Set(v)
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
				}))
				ui.Text("Write ISOs to drives, either in Windows mode or DD mode.").Style(mutedStyle)
			})
		})

		ui.ScrollView().Style(s.Grow(1)).Children(func() {
			ui.Column().Style(s.Gap(16)).Children(func() {
				// --- Image ---
				sectionHeading(iconDisc, "IMAGE")
				ui.Row().Style(formRow).Children(func() {
					ui.TextInput(a.imageDisplay).Placeholder("path/to/image.iso").Label("Image").Style(s.Grow(1)).OnChange(func() {
						a.imagePath.Set(a.imageDisplay.Peek())
					}).OnHover(imageHover.Set)
					ui.Button("").Label("Browse…").Children(func() {
						ui.Icon(iconFolder).Style(s.Width(16), s.Height(16))
						ui.Text("Browse…")
					}).OnClick(func() {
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
					})
				})
				ui.Errored(func(err error, reset func()) {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(err.Error()).Style(s.TextColor(s.Palette.Danger))
						ui.Button("Retry").OnClick(reset)
					})
				}, func() {
					ui.Loading(func() {
						ui.Text("Inspecting image…").Style(mutedStyle)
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
							// image; a manual click on the segmented
							// control afterwards overrides it (OnChange).
							if sum.empty {
								a.modeIsAuto.Set(false)
							} else if sum.isWindows {
								a.modeIdx.Set(1)
								a.modeIsAuto.Set(true)
							} else {
								a.modeIdx.Set(0)
								a.modeIsAuto.Set(true)
							}
							// Size defaults for this image (suggested by
							// the backend planner; editable afterwards).
							a.espSize.Set(sum.espDefault)
							a.deviceSize.Set(sum.deviceDefault)
						})
						ui.Text(func() string {
							sum := imageAsync.Get()
							if sum.empty {
								return "No image selected."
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
						ui.Text("Loading devices…").Style(mutedStyle)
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
							case choice == "" && !a.deviceManual && strings.TrimSpace(a.devicePath.Peek()) == "":
								// Auto-select the first device (first launch,
								// or after the previous selection vanished)
								// until the user picks one themselves.
								first := current[0]
								a.deviceChoice.Set(deviceLabel(first))
								a.devicePath.Set(first.Path)
							}
						}, slices.Equal[[]notwoe.DeviceInfo])
						ui.Column().Style(s.Gap(8)).Children(func() {
							ui.Select(a.deviceChoice, deviceLabels).Label("Device").Style(s.Width(s.Fill)).OnChange(func() { a.deviceManual = true })
							ui.Row().Style(formRow).Children(func() {
								ui.TextInput(a.devicePath).Placeholder("/dev/sdb or disk.img").Label("Device path").Style(s.Grow(1))
								ui.Button("").Label("Refresh").Tooltip("Refresh device list").OnClick(func() { ui.Refresh(devicesAsync) }).Children(func() {
									ui.Icon(iconRefresh).Style(s.Width(16), s.Height(16))
								})
							})
						})
					})
				})

				// --- Mode & options ---
				sectionHeading(iconSliders, "MODE")
				ui.Segmented(a.modeIdx, "DD", "Windows").Label("Mode").OnChange(func() {
					a.modeIsAuto.Set(false)
				})
				ui.Text(func() string {
					return autoModeText(a.modeIsAuto.Get(), a.isWindows.Get(), a.imageLoaded.Get())
				}).Style(mutedStyle)
				ui.Show(func() bool {
					return a.modeIdx.Get() == 1
				}, func() {
					ui.Column().Style(optionsStyle).Children(func() {
						ui.Segmented(a.partStyleIdx, "GPT", "MBR").Label("Partition style")
						ui.Segmented(a.dataFormatIdx, "exFAT", "FAT32").Label("Data format")
						ui.Text("The ESP is always FAT32 (UEFI requires it); this format is for the data partition holding the image contents.").Style(mutedStyle)
						ui.Show(func() bool {
							return a.modeIdx.Get() == 1 && a.dataFormatIdx.Get() == 1 && a.installSize.Get() > 0xFFFFFFFF
						}, func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								ui.Icon(iconWarning).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Danger))
								ui.Text(func() string {
									return fmt.Sprintf("FAT32 cannot store files over 4 GiB — the install image is %s. exFAT is required.", notwoe.FormatBytes(a.installSize.Get()))
								}).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger)).Role(ui.RoleAlert)
							})
						})
						ui.Row().Style(formRow).Children(func() {
							ui.TextInput(a.label).Placeholder("from ISO").Label("Label").Style(s.Grow(1))
							ui.TextInput(a.espSize).Placeholder("auto").Label("ESP size").Style(s.Width(130))
							ui.TextInput(a.deviceSize).Placeholder("for new files").Label("Device size").Style(s.Width(160))
						})
						ui.Text("ESP size and device size accept e.g. 512MiB or 16G. Device size is required for a new/empty disk-image file.").Style(mutedStyle).Hidden(func() bool { return size.Get().Width < 520 })
					})
				})
				ui.Show(func() bool { return a.warningText() != "" }, func() {
					ui.Column().Style(s.Padding(10, 12), s.Gap(4), s.Background(s.Palette.Surface), s.Radius(10)).Children(func() {
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Icon(iconWarning).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.Warning))
							ui.Text("Warning").Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Warning)).Role(ui.RoleAlert)
						})
						ui.Text(func() string { return a.warningText() })
					})
				})
				ui.Row().Style(formRow).Children(func() {
					ui.Checkbox(a.verify, "Verify (SHA-256 read-back)")
					ui.Checkbox(a.force, "Force (mounted / resize / non-Windows)")
					ui.Checkbox(a.forceSystem, "Force system disk")
				})
			})
		})

		// --- Progress & status ---
		ui.Show(func() bool { return a.writing.Get() || a.progress.Get() > 0 }, func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					ui.ProgressBar(a.progress).Label("Progress").Style(s.Grow(1))
					ui.Text(func() string { return fmt.Sprintf("%d%%", int(a.progress.Get()*100)) }).Style(s.FontWeight(s.Bold))
				})
				ui.Text(a.phase).Style(mutedStyle)
			})
		})
		ui.Text(a.status).Style(s.Dynamic(func() s.Attr {
			switch a.statusKind.Get() {
			case 1:
				return s.TextColor(s.Palette.Danger)
			case 2:
				return s.TextColor(s.Palette.Success)
			default:
				return s.Attr{}
			}
		}))

		// --- Actions ---
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Spacer()
			ui.PrimaryButton("").Label("Write…").Disabled(func() bool {
				return a.writing.Get() ||
					strings.TrimSpace(a.imagePath.Get()) == "" ||
					strings.TrimSpace(a.devicePath.Get()) == ""
			}).OnClick(a.startWrite).Children(func() {
				ui.Icon(iconWrite).Style(s.Width(16), s.Height(16))
				ui.Text(func() string {
					if a.writing.Get() {
						return "Writing…"
					}
					return "Write…"
				}).Style(s.NoWrap(true))
			})
		})

		// Administrator password dialog (permission failures land here
		// via authenticateAuth/cancelAuth; Escape/outside-click is
		// treated as Cancel by the watch below).
		ui.Watch(a.authOpen.Get, func(open, prev bool) {
			if prev && !open && a.pendingAuthReq != nil {
				a.cancelAuth()
			}
		})
		ui.Dialog(a.authOpen, func(panel ui.Element) {
			panel.Label("Administrator permission needed")
			panel.Style(s.Width(400))
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Icon(iconWarning).Style(s.Width(20), s.Height(20), s.TextColor(s.Palette.Danger))
				ui.Text("Administrator password needed").Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger))
			})
			ui.Text(func() string {
				return fmt.Sprintf("You don't have permission to write to %s. Enter your administrator password — only the writing step runs elevated; notwoe stays open.", a.devicePath.Get())
			})
			ui.Show(func() bool { return a.authError.Get() != "" }, func() {
				ui.Text(a.authError).Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Danger))
			})
			ui.TextInput(a.authPassword).Placeholder("Password").Password(true).OnSubmit(a.authenticateAuth).Label("Administrator password").Focus()
			ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
				ui.Button("Cancel").OnClick(a.cancelAuth)
				ui.PrimaryButton("Authenticate & write").OnClick(a.authenticateAuth)
			})
		})
	})
}

func (a *guiApp) requestFromSignals() (writeRequest, error) {
	modes := []string{"dd", "windows"}
	dataFormats := []string{"exfat", "fat32"}
	styles := []string{"gpt", "mbr"}
	req := writeRequest{
		imagePath:      strings.TrimSpace(a.imagePath.Peek()),
		devicePath:     strings.TrimSpace(a.devicePath.Peek()),
		mode:           modes[a.modeIdx.Peek()],
		partitionStyle: styles[a.partStyleIdx.Peek()],
		dataFormat:     dataFormats[a.dataFormatIdx.Peek()],
		label:          strings.TrimSpace(a.label.Peek()),
		verify:         a.verify.Peek(),
		force:          a.force.Peek(),
		forceSystem:    a.forceSystem.Peek(),
	}
	if v := strings.TrimSpace(a.espSize.Peek()); v != "" {
		n, err := notwoe.ParseSize(v)
		if err != nil || n <= 0 {
			return req, fmt.Errorf("invalid ESP size %q", v)
		}
		req.espSize = n
	}
	if v := strings.TrimSpace(a.deviceSize.Peek()); v != "" {
		n, err := notwoe.ParseSize(v)
		if err != nil || n <= 0 {
			return req, fmt.Errorf("invalid device size %q", v)
		}
		req.deviceSize = n
	}
	return req, nil
}

func (a *guiApp) startWrite() {
	ctx := ui.Current()
	req, err := a.requestFromSignals()
	if err != nil {
		a.setStatus(err.Error(), 1)
		return
	}
	a.writing.Set(true)
	a.progress.Set(0)
	a.phase.Set("Preparing…")
	a.setStatus("Preparing…", 0)
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{State: mygo.ProgressIndeterminate})
	}
	go func() {
		fail := func(err error) {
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
					a.setStatus("Waiting for administrator password…", 0)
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
		prep, err := prepareWrite(req)
		if err != nil {
			fail(err)
			return
		}
		if !a.confirm(prep.summary) {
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
		prog := notwoe.NewProgress(nil, false, 0).OnProgress(func(frac float64, phase string, _done, _total int64) {
			ctx.Post(func() {
				a.progress.Set(frac)
				a.phase.Set(phase)
				if a.win != nil {
					a.win.SetProgressBar(mygo.ProgressBar{Value: frac})
				}
			})
		})
		resultText, werr := prep.execute(prog)
		prog.Finish()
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

// runElevatedHelper runs the write in an elevated helper process
// (the write-helper subcommand of this binary, started via pkexec /
// an administrator prompt / UAC) and streams its progress back through
// onProgress. The GUI process itself stays unprivileged and open.
func (a *guiApp) runElevatedHelper(req writeRequest, password string, onProgress func(frac float64, phase string)) (string, error) {
	reqFile, err := os.CreateTemp("", "notwoe-write-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(reqFile.Name())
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

	progFile, err := os.CreateTemp("", "notwoe-progress-*.jsonl")
	if err != nil {
		return "", err
	}
	progPath := progFile.Name()
	progFile.Close()
	defer os.Remove(progPath)

	wait, waitable, err := startElevatedHelper(reqFile.Name(), progPath, password)
	if err != nil {
		return "", fmt.Errorf("starting elevated writer: %w", err)
	}
	var doneCh chan error
	if waitable {
		doneCh = make(chan error, 1)
		go func() { doneCh <- wait() }()
	}

	var offset int64
	deadline := time.Now().Add(30 * time.Minute)
	for {
		// Drain any new progress lines.
		if f, err := os.Open(progPath); err == nil {
			if _, err := f.Seek(offset, 0); err == nil {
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
						f.Close()
						if pr.Error != "" {
							return "", fmt.Errorf("%s", pr.Error)
						}
						return pr.Result, nil
					}
					if onProgress != nil {
						onProgress(pr.Fraction, pr.Phase)
					}
				}
			}
			f.Close()
		}
		select {
		case werr := <-doneCh:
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

func (a *guiApp) clearTaskbarProgress() {
	if a.win != nil {
		a.win.SetProgressBar(mygo.ProgressBar{})
	}
}

func main() {
	if len(os.Args) >= 4 && os.Args[1] == "write-helper" {
		os.Exit(runWriteHelper(os.Args[2], os.Args[3]))
	}
	a := newApp()
	mygo.App.WhenReady(func() {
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
