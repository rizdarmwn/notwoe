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
	"runtime"
	"strings"

	"github.com/egoist/mygo/i18n"
	"github.com/rizdarmwn/notwoe"
	"github.com/rizdarmwn/notwoe/cmd/notwoe-gui/locales"
)

// permissionError marks failures caused by insufficient privileges on a
// path, so the GUI can offer to relaunch elevated instead of just failing.
type permissionError struct {
	path string
	err  error
}

func (e *permissionError) Error() string {
	return locales.ErrPermissionDenied(e.path, e.err.Error())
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

// deviceDisplayName renders a target for confirm summaries: the
// device's model, size and serial (looked up in the device list) plus
// its path, so a physical target is recognisable as a specific drive,
// not just /dev/sdX. Paths with no listed device (disk image files)
// render as themselves.
func deviceDisplayName(path string) string {
	if devs, err := notwoe.ListDevices(); err == nil {
		for _, d := range devs {
			if d.Path == path {
				return deviceLabel(d) + " (" + path + ")"
			}
		}
	}
	return path
}

func isPermissionError(err error) bool {
	var pe *permissionError
	return errors.As(err, &pe)
}

// mapLibError translates a backend library error into the app's
// language when it is one of the typed, user-actionable failures;
// anything else (I/O errors, permission failures already wrapped by
// wrapPermission) passes through unchanged.
func mapLibError(err error) error {
	if err == nil || isPermissionError(err) {
		return err
	}
	var e1 *notwoe.DeviceTooSmallError
	var e2 *notwoe.LayoutTooSmallError
	var e3 *notwoe.ESPTooSmallError
	var e4 *notwoe.NotWindowsImageError
	var e5 *notwoe.NoUEFIBootFilesError
	var e6 *notwoe.LegacyNeedsMBRError
	var e7 *notwoe.DeviceTooLargeForMBRError
	var e8 *notwoe.InvalidClusterSizeError
	var e9 *notwoe.InvalidOptionError
	var e10 *notwoe.InvalidSplitPartSizeError
	var e11 *notwoe.SplitPartSizeExceedsError
	var e12 *notwoe.SplitWIMPartTooLargeError
	var e13 *notwoe.InstallExceedsFAT32Error
	var e14 *notwoe.GPTTooSmallError
	var e15 *notwoe.SystemDiskError
	var e16 *notwoe.MountedDeviceError
	var e17 *notwoe.OpenDeviceError
	var e18 *notwoe.ImageLargerThanDeviceError
	var e19 *notwoe.InvalidSourceSizeError
	var e20 *notwoe.VerificationFailedError
	var e21 *notwoe.ISOTooSmallError
	var e22 *notwoe.NoISO9660Error
	var e23 *notwoe.NoESPError
	var e24 *notwoe.SinglePartitionRepairError
	var e25 *notwoe.ESPTooSmallForFilesError
	switch {
	case errors.As(err, &e1):
		return errors.New(locales.ErrLibDeviceTooSmall(guiFormatBytes(e1.Size)))
	case errors.As(err, &e2):
		if e2.Single {
			return errors.New(locales.ErrLibLayoutTooSmallSingle(guiFormatBytes(e2.Needed), guiFormatBytes(e2.Size)))
		}
		return errors.New(locales.ErrLibLayoutTooSmallStandard(guiFormatBytes(e2.Needed), guiFormatBytes(e2.ESPSize), guiFormatBytes(e2.DataSize), guiFormatBytes(e2.Size)))
	case errors.As(err, &e3):
		return errors.New(locales.ErrLibESPTooSmall(guiFormatBytes(e3.ESPSize), guiFormatBytes(e3.Needed)))
	case errors.As(err, &e4):
		if e4.Repair {
			return errors.New(locales.ErrLibNotWindowsImageRepair(e4.InstallImage, e4.UEFIBootFile, e4.BootWIM))
		}
		return errors.New(locales.ErrLibNotWindowsImage(e4.InstallImage, e4.UEFIBootFile, e4.BootWIM))
	case errors.As(err, &e5):
		if e5.Repair {
			return errors.New(locales.ErrLibNoUEFIBootFilesRepair())
		}
		return errors.New(locales.ErrLibNoUEFIBootFiles())
	case errors.As(err, &e6):
		return errors.New(locales.ErrLibLegacyNeedsMBR())
	case errors.As(err, &e7):
		return errors.New(locales.ErrLibDeviceTooLargeForMBR())
	case errors.As(err, &e8):
		if e8.ExFAT {
			return errors.New(locales.ErrLibInvalidClusterExFAT(guiFormatBytes(e8.Size)))
		}
		return errors.New(locales.ErrLibInvalidClusterFAT32(guiFormatBytes(e8.Size)))
	case errors.As(err, &e9):
		switch e9.Kind {
		case "dataformat":
			return errors.New(locales.ErrLibInvalidDataFormat(e9.Value))
		case "dataformat-single":
			return errors.New(locales.ErrLibInvalidDataFormatSingle(e9.Value))
		case "layout":
			return errors.New(locales.ErrLibInvalidLayout(e9.Value))
		case "bootmode":
			return errors.New(locales.ErrLibInvalidBootMode(e9.Value))
		case "partstyle":
			return errors.New(locales.ErrLibInvalidPartitionStyle(e9.Value))
		}
		return err
	case errors.As(err, &e10):
		return errors.New(locales.ErrLibInvalidSplitPartSize(guiFormatBytes(e10.Size)))
	case errors.As(err, &e11):
		return errors.New(locales.ErrLibSplitPartExceeds(guiFormatBytes(e11.Size), guiFormatBytes(4294967295)))
	case errors.As(err, &e12):
		return errors.New(locales.ErrLibSplitWIMTooLarge(e12.Path, guiFormatBytes(e12.Size), guiFormatBytes(4294967295)))
	case errors.As(err, &e13):
		return errors.New(locales.ErrLibInstallExceedsFAT32(e13.Path, guiFormatBytes(e13.Size)))
	case errors.As(err, &e14):
		return errors.New(locales.ErrLibGPTTooSmall(int(e14.Sectors)))
	case errors.As(err, &e15):
		return errors.New(locales.ErrLibSystemDisk(e15.Path, e15.Source))
	case errors.As(err, &e16):
		return errors.New(locales.ErrLibMountedDevice(e16.Path, e16.Targets))
	case errors.As(err, &e17):
		if e17.PrivilegesHint {
			return errors.New(locales.ErrLibOpenDevicePrivileges(e17.Path, e17.Err.Error()))
		}
		return errors.New(locales.ErrLibOpenDevice(e17.Path, e17.Err.Error()))
	case errors.As(err, &e18):
		return errors.New(locales.ErrImageLargerThanDevice(guiFormatBytes(e18.ImageSize), e18.DevicePath, guiFormatBytes(e18.DeviceSize)))
	case errors.As(err, &e19):
		return errors.New(locales.ErrLibInvalidSourceSize(int(e19.Size)))
	case errors.As(err, &e20):
		return errors.New(locales.ErrLibVerificationFailed(e20.DeviceHash, e20.SourceHash))
	case errors.As(err, &e21):
		return errors.New(locales.ErrLibISOTooSmall(int(e21.Size)))
	case errors.As(err, &e22):
		return errors.New(locales.ErrLibNoISO9660())
	case errors.As(err, &e23):
		return errors.New(locales.ErrLibNoESP(e23.Path))
	case errors.As(err, &e24):
		return errors.New(locales.ErrLibSinglePartitionRepair(e24.Path))
	case errors.As(err, &e25):
		return errors.New(locales.ErrLibESPTooSmallForFiles(e25.Path, guiFormatBytes(e25.ESP), guiFormatBytes(e25.Needs)))
	}
	return err
}

// summaryRenderOr falls back to the pre-rendered summary string.
func summaryRenderOr(render func() string, summary string) func() string {
	if render != nil {
		return render
	}
	return func() string { return summary }
}

// guiFormatBytes renders a byte count like notwoe.FormatBytes, but
// with the number formatted for the app's language (decimal separator
// and digits), e.g. "1,5 GiB" in German or Arabic-Indic digits.
func guiFormatBytes(n int64) string {
	loc := i18n.Locale()
	if n < 0 {
		return i18n.FormatNumber(loc, float64(n), i18n.NumberOptions{Integer: true}) + " B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	v := float64(n)
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return i18n.FormatNumber(loc, float64(n), i18n.NumberOptions{Integer: true}) + " B"
	}
	return i18n.FormatNumber(loc, v, i18n.NumberOptions{MinFractionDigits: 1, MaxFractionDigits: 1}) + " " + units[i]
}

// elevationPasswordNeeded reports whether writing straight to path will
// need administrator rights, so the confirmation warning can collect the
// password in the same dialog instead of asking again afterwards. It
// only predicts the common case conservatively: a physical block device
// that cannot be opened for writing as the current user. Disk image
// files, writable devices, root, and Windows (UAC at launch time) never
// need a password field here; an unexpected permission failure during
// the write still falls back to the separate password dialog.
func elevationPasswordNeeded(path string) bool {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !notwoe.IsBlockDeviceInfo(info) {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return errors.Is(err, fs.ErrPermission)
	}
	_ = f.Close()
	return false
}

type writeRequest struct {
	imagePath       string
	devicePath      string
	mode            string // auto, dd, windows
	layout          string // standard (default) or single-fat32 (windows mode)
	bootMode        string // uefi (default) or legacy (windows mode); "" = auto for repair
	partitionStyle  string // gpt, mbr (windows mode)
	dataFormat      string // exfat (default) or fat32 (windows mode)
	label           string
	espSize         int64
	espClusterSize  int64
	dataClusterSize int64
	splitPartSize   int64 // single-fat32 WIM part cap; 0 = FAT32 max
	deviceSize      int64 // for a new/empty disk image file
	force           bool
	forceSystem     bool
	verify          bool
	checkIntegrity  bool   // bad-block/flash-integrity check before writing (or standalone)
	integrityPasses int    // 0 = 1 pass
	action          string // "write" (default), "repair" (bootloader repair), or "check" (flash integrity)
}

func integrityPassesOrDefault(req writeRequest) (int, error) {
	if req.integrityPasses == 0 {
		return 1, nil
	}
	if req.integrityPasses < 1 || req.integrityPasses > 8 {
		return 0, errors.New(locales.ErrInvalidPasses(req.integrityPasses))
	}
	return req.integrityPasses, nil
}

// opResult is a finished operation's outcome: the detailed result text
// for the success panel, a render closure that rebuilds that text in
// the current language, the lead's kind (rendered live at display
// time), and whether the write was verified (for bulk notes).
type opResult struct {
	text     string
	render   func() string
	leadKind string
	verified bool
}

// leadForKind renders a success lead from its kind in the current
// language. Unknown kinds render empty (the caller falls back to
// deriving a lead from the result text).
func leadForKind(kind string) string {
	switch kind {
	case "repairVerified":
		return locales.LeadRepairVerified()
	case "repair":
		return locales.LeadRepair()
	case "flashOK":
		return locales.LeadFlashOK()
	case "windowsVerified":
		return locales.LeadWindowsVerified()
	case "windows":
		return locales.LeadWindows()
	case "ddVerified":
		return locales.LeadDDVerified()
	case "dd":
		return locales.LeadDD()
	default:
		return ""
	}
}

// localizedError is an already-localized message that keeps the cause
// it wraps, so errors.Is checks (notably fs.ErrPermission on size
// probes, which wrapPermission keys off) keep working.
type localizedError struct {
	msg   string
	cause error
}

func (e *localizedError) Error() string { return e.msg }
func (e *localizedError) Unwrap() error { return e.cause }

// localizedErr wraps cause in a localized message.
func localizedErr(msg string, cause error) error {
	return &localizedError{msg: msg, cause: cause}
}

// preparedRepair is a preflighted bootloader-repair operation.
type preparedRepair struct {
	req           writeRequest
	src           *notwoe.Source
	opts          notwoe.WindowsOptions
	summary       string
	summaryRender func() string
}

func (p *preparedRepair) close() {
	if p.src != nil {
		_ = p.src.Close()
		p.src = nil
	}
}

// prepareRepair runs repair preflight: source/device checks and safety,
// without modifying the device.
func prepareRepair(req writeRequest) (*preparedRepair, error) {
	srcInfo, err := os.Stat(req.imagePath)
	if err != nil {
		return nil, localizedErr(locales.ErrImageWrap(err.Error()), err)
	}
	if srcInfo.IsDir() {
		return nil, errors.New(locales.ErrImageIsDir(req.imagePath))
	}
	tInfo, err := os.Stat(req.devicePath)
	if err != nil {
		return nil, localizedErr(locales.ErrDeviceWrap(err.Error()), err)
	}
	if tInfo.IsDir() {
		return nil, errors.New(locales.ErrDeviceIsDir(req.devicePath))
	}
	if notwoe.IsCharDeviceInfo(tInfo) {
		return nil, errors.New(locales.ErrRepairCharDevice(req.devicePath))
	}
	isBlock := notwoe.IsBlockDeviceInfo(tInfo)
	if !isBlock && !tInfo.Mode().IsRegular() {
		return nil, errors.New(locales.ErrNotBlockOrRegular(req.devicePath))
	}
	if notwoe.SamePathFile(req.imagePath, req.devicePath) {
		return nil, errors.New(locales.ErrSameFile(req.devicePath))
	}
	src, err := notwoe.OpenSource(req.imagePath)
	if err != nil {
		return nil, mapLibError(err)
	}
	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			_ = src.Close()
			return nil, mapLibError(err)
		}
	}
	opts := notwoe.WindowsOptions{
		BootMode:        req.bootMode,
		Label:           req.label,
		ESPClusterSize:  req.espClusterSize,
		DataClusterSize: req.dataClusterSize,
		Force:           req.force,
		Verify:          req.verify,
		VolumeID:        notwoe.RandomVolumeID(),
	}
	render := func() string {
		return locales.SummaryRepair(req.devicePath, req.imagePath, guiFormatBytes(srcInfo.Size()), deviceDisplayName(req.devicePath))
	}
	return &preparedRepair{req: req, src: src, opts: opts, summary: render(), summaryRender: render}, nil
}

// executeRepair opens the device and rewrites its ESP from the source image.
func (p *preparedRepair) executeRepair(prog *notwoe.ProgressReporter) (opResult, error) {
	defer p.close()
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, false)
	if err != nil {
		return opResult{}, wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	p.opts.Progress = prog
	res, err := notwoe.RepairBootloaderDetailed(p.src, dev, p.opts)
	if err != nil {
		return opResult{}, mapLibError(err)
	}
	render := func() string {
		s := locales.RepairResultLine(res.FileCount, res.DevicePath, res.ImagePath, guiFormatBytes(res.ESPBytes))
		if res.Legacy {
			s += locales.RepairResultLegacy()
		}
		if res.Verified {
			s += locales.ResultVerificationOK()
		}
		return s
	}
	leadKind := "repair"
	if res.Verified {
		leadKind = "repairVerified"
	}
	return opResult{text: render(), render: render, leadKind: leadKind, verified: res.Verified}, nil
}

// preparedCheck is a preflighted standalone flash-integrity check.
type preparedCheck struct {
	req           writeRequest
	passes        int
	summary       string
	summaryRender func() string
}

// prepareCheck validates the target device for a destructive flash-integrity
// check, without modifying it.
func prepareCheck(req writeRequest) (*preparedCheck, error) {
	if strings.TrimSpace(req.devicePath) == "" {
		return nil, errors.New(locales.ErrChooseDeviceToCheck())
	}
	passes, err := integrityPassesOrDefault(req)
	if err != nil {
		return nil, mapLibError(err)
	}
	tInfo, err := os.Stat(req.devicePath)
	if err != nil {
		return nil, localizedErr(locales.ErrDeviceWrap(err.Error()), err)
	}
	if tInfo.IsDir() {
		return nil, errors.New(locales.ErrDeviceIsDir(req.devicePath))
	}
	if notwoe.IsCharDeviceInfo(tInfo) {
		return nil, errors.New(locales.ErrCheckCharDevice(req.devicePath))
	}
	isBlock := notwoe.IsBlockDeviceInfo(tInfo)
	if !isBlock && !tInfo.Mode().IsRegular() {
		return nil, errors.New(locales.ErrNotBlockOrRegular(req.devicePath))
	}
	size := tInfo.Size()
	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			return nil, mapLibError(err)
		}
		sz, err := notwoe.ProbeDeviceSize(req.devicePath)
		if err != nil {
			return nil, wrapPermission(req.devicePath, localizedErr(locales.ErrCannotDetermineSize(req.devicePath, err.Error()), err))
		}
		size = sz
	}
	if size <= 0 {
		return nil, errors.New(locales.ErrDeviceHasSize(int(size), req.devicePath))
	}
	render := func() string {
		return locales.SummaryCheck(passes, req.devicePath, deviceDisplayName(req.devicePath), guiFormatBytes(size))
	}
	return &preparedCheck{req: req, passes: passes, summary: render(), summaryRender: render}, nil
}

// executeCheck opens the device and runs the bad-block/flash-integrity check.
func (p *preparedCheck) executeCheck(prog *notwoe.ProgressReporter) (opResult, error) {
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, false)
	if err != nil {
		return opResult{}, wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	if prog != nil {
		prog.SetTotal(2 * int64(p.passes) * dev.Size())
	}
	res, err := notwoe.CheckFlashIntegrity(dev, notwoe.IntegrityOptions{Passes: p.passes, Progress: prog})
	if err != nil {
		// Localize the FAILED summary from the structured result;
		// the library error text stays as the wrapped cause detail
		// only inside res fields already captured here.
		if !res.OK {
			first := locales.CheckFirstBadNone()
			if len(res.BadRanges) > 0 {
				b := res.BadRanges[0]
				first = locales.CheckFirstBadRange(guiFormatBytes(b.Offset), b.Reason)
			}
			return opResult{}, errors.New(locales.CheckResultFailed(res.BadRangeCount, guiFormatBytes(res.BadBytes), first, res.DevicePath))
		}
		return opResult{}, mapLibError(err)
	}
	render := func() string {
		return locales.CheckResultOK(res.Passes, guiFormatBytes(res.BytesChecked))
	}
	return opResult{text: render(), render: render, leadKind: "flashOK", verified: true}, nil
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
	summaryRender func() string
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
		return nil, errors.New(locales.ErrInvalidMode(req.mode))
	}
	srcInfo, err := os.Stat(req.imagePath)
	if err != nil {
		return nil, localizedErr(locales.ErrImageWrap(err.Error()), err)
	}
	if srcInfo.IsDir() {
		return nil, errors.New(locales.ErrImageIsDir(req.imagePath))
	}

	tInfo, tErr := os.Stat(req.devicePath)
	targetExists := tErr == nil
	if targetExists && tInfo.IsDir() {
		return nil, errors.New(locales.ErrDeviceIsDir(req.devicePath))
	}
	if targetExists && notwoe.IsCharDeviceInfo(tInfo) {
		return nil, errors.New(locales.ErrWriteCharDevice(req.devicePath))
	}
	isBlock := targetExists && notwoe.IsBlockDeviceInfo(tInfo)
	isRegular := !targetExists || tInfo.Mode().IsRegular()
	if targetExists && !isBlock && !tInfo.Mode().IsRegular() {
		return nil, errors.New(locales.ErrNotBlockOrRegular(req.devicePath))
	}
	if targetExists && notwoe.SamePathFile(req.imagePath, req.devicePath) {
		return nil, errors.New(locales.ErrSameFile(req.devicePath))
	}
	var prelimSize int64
	if targetExists {
		if isRegular {
			prelimSize = tInfo.Size()
		} else {
			sz, err := notwoe.ProbeDeviceSize(req.devicePath)
			if err != nil {
				return nil, wrapPermission(req.devicePath, localizedErr(locales.ErrCannotDetermineSize(req.devicePath, err.Error()), err))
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
				return nil, mapLibError(oerr)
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
		Layout:          req.layout,
		BootMode:        req.bootMode,
		PartitionStyle:  req.partitionStyle,
		DataFormat:      req.dataFormat,
		ESPClusterSize:  req.espClusterSize,
		DataClusterSize: req.dataClusterSize,
		SplitPartSize:   req.splitPartSize,
		Label:           req.label,
		ESPSize:         req.espSize,
		Force:           req.force,
		Verify:          req.verify,
		CheckIntegrity:  req.checkIntegrity,
		IntegrityPasses: req.integrityPasses,
		VolumeID:        notwoe.RandomVolumeID(),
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
			return nil, errors.New(locales.ErrWindowsNeedsSizedTarget())
		}
		layout, err := notwoe.ComputeWindowsLayout(prep.src, prep.winDeviceSize, winOpts)
		if err != nil {
			prep.close()
			return nil, mapLibError(err)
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
				return nil, errors.New(locales.ErrImageLargerThanDevice(guiFormatBytes(ddSize), req.devicePath, guiFormatBytes(prelimSize)))
			}
		case isRegular && targetExists && prelimSize >= ddSize && prelimSize > 0:
			// Existing file already fits the image; its size is
			// authoritative and the device-size suggestion is ignored.
			prep.resizeTo = 0
		case isRegular && req.deviceSize > 0:
			if req.deviceSize < ddSize {
				return nil, errors.New(locales.ErrDeviceSizeSmaller(guiFormatBytes(req.deviceSize), guiFormatBytes(ddSize)))
			}
			prep.resizeTo = req.deviceSize
		case isRegular:
			if targetExists && prelimSize > 0 && !req.force {
				return nil, errors.New(locales.ErrDiskImageSmaller(req.devicePath, guiFormatBytes(prelimSize), guiFormatBytes(ddSize)))
			}
			prep.resizeTo = ddSize
		}
		prep.winDeviceSize = ddSize
	}

	if isBlock {
		if err := notwoe.CheckDeviceSafety(req.devicePath, false, req.force, req.forceSystem); err != nil {
			prep.close()
			return nil, mapLibError(err)
		}
	}
	prep.summaryRender = func() string { return prep.buildSummary(srcInfo.Size()) }
	prep.summary = prep.summaryRender()
	return prep, nil
}

func (p *preparedWrite) buildSummary(imageSize int64) string {
	var b strings.Builder
	b.WriteString(locales.SummaryWriteHeader(p.req.devicePath))
	b.WriteString(locales.SummaryImageLine(p.req.imagePath, guiFormatBytes(imageSize)))
	b.WriteString(locales.SummaryDeviceLine(deviceDisplayName(p.req.devicePath)))
	if p.mode == "windows" {
		b.WriteString(locales.SummaryModeWindows())
	} else {
		b.WriteString(locales.SummaryModeDD())
	}
	if p.mode == "windows" {
		if p.layout.Layout == "single-fat32" {
			b.WriteString(locales.SummaryFormatSingle())
			b.WriteString(locales.SummaryClustersSingle(guiFormatBytes(p.layout.DataClusterBytes)))
			b.WriteString(locales.SummaryPartitionsSingle(
				p.layout.Style, guiFormatBytes(int64(p.layout.DataSectors)*512), guiFormatBytes(p.winDeviceSize)))
			if p.layout.InstallSplitParts > 1 {
				b.WriteString(locales.SummaryInstallSplit(p.layout.InstallSplitParts, p.layout.InstallImage, guiFormatBytes(p.layout.SplitPartSize)))
			}
		} else {
			dataFmt := "exFAT"
			if p.layout.DataFormat == "fat32" {
				dataFmt = "FAT32"
			}
			b.WriteString(locales.SummaryFormatTwoPart(dataFmt))
			b.WriteString(locales.SummaryClustersTwoPart(guiFormatBytes(p.layout.ESPClusterBytes), guiFormatBytes(p.layout.DataClusterBytes)))
			b.WriteString(locales.SummaryPartitionsTwoPart(
				p.layout.Style, guiFormatBytes(p.layout.ESPSizeBytes),
				guiFormatBytes(int64(p.layout.DataSectors)*512), guiFormatBytes(p.winDeviceSize)))
		}
		if p.layout.BootMode == "legacy" {
			b.WriteString(locales.SummaryBootLegacy())
		}
		b.WriteString(locales.SummaryLabelLine(p.layout.Label))
		if !p.src.Info().Windows.IsWindows {
			b.WriteString(locales.SummaryWindowsForcedWarning())
		}
	} else {
		b.WriteString(locales.SummaryFormatRaw())
		b.WriteString(locales.SummaryBytesLine(guiFormatBytes(p.winDeviceSize)))
	}
	verifyWord := locales.SummaryVerifyOff()
	if p.req.verify {
		verifyWord = locales.SummaryVerifyOn()
	}
	b.WriteString(locales.SummaryVerifyLine(verifyWord))
	if p.req.checkIntegrity {
		passes := p.req.integrityPasses
		if passes == 0 {
			passes = 1
		}
		b.WriteString(locales.SummaryFlashCheckLine(passes))
	}
	return b.String()
}

// execute opens the target (creating/resizing a disk image file if the
// plan says so) and performs the write. It closes the prepared source.
func (p *preparedWrite) execute(prog *notwoe.ProgressReporter) (opResult, error) {
	defer p.close()
	dev, err := notwoe.OpenBlockDevice(p.req.devicePath, !p.targetExists)
	if err != nil {
		return opResult{}, wrapPermission(p.req.devicePath, err)
	}
	defer dev.Close()
	if dev.IsRegular() && p.resizeTo > 0 && p.resizeTo != dev.Size() {
		if err := dev.ResizeRegular(p.resizeTo); err != nil {
			return opResult{}, localizedErr(locales.ErrResizing(p.req.devicePath, err.Error()), err)
		}
	}
	if p.mode == "windows" {
		if dev.Size() != p.winDeviceSize {
			if _, err := notwoe.ComputeWindowsLayout(p.src, dev.Size(), p.winOpts); err != nil {
				return opResult{}, mapLibError(err)
			}
		}
		p.winOpts.Progress = prog
		res, err := notwoe.WriteWindowsImage(p.src, dev, p.winOpts)
		if err != nil {
			return opResult{}, mapLibError(err)
		}
		render := func() string {
			var b strings.Builder
			b.WriteString(locales.ResultWindowsWritten(p.req.devicePath, res.PartitionStyle))
			for _, part := range res.Partitions {
				var name string
				if res.PartitionStyle == "gpt" {
					name = locales.ResultPartitionGPT(part.Name, part.TypeGUID.String())
				} else {
					name = locales.ResultPartitionMBR(part.Name, fmt.Sprintf("0x%02x", part.TypeByte))
				}
				b.WriteString(locales.ResultPartitionLine(part.Number, int(part.StartSector), name, guiFormatBytes(int64(part.SectorCount)*512)))
			}
			if res.InstallSplitParts > 1 {
				b.WriteString(locales.ResultInstallSplit(res.InstallSplitParts, res.InstallImage))
			} else if res.InstallImage != "" && res.InstallSHA256 != "" {
				b.WriteString(locales.ResultInstallSHA(res.InstallImage, res.InstallSHA256))
			} else if res.InstallImage != "" {
				b.WriteString(locales.ResultInstallNotHashed(res.InstallImage))
			}
			if res.Verified {
				b.WriteString(locales.ResultVerificationOK())
			}
			if res.IntegrityChecked {
				b.WriteString(locales.ResultFlashIntegrityOK(res.IntegrityPasses, guiFormatBytes(res.IntegrityBytes)))
			}
			return b.String()
		}
		leadKind := "windows"
		if res.Verified {
			leadKind = "windowsVerified"
		}
		return opResult{text: render(), render: render, leadKind: leadKind, verified: res.Verified}, nil
	}
	res, err := notwoe.WriteDDImage(p.req.imagePath, dev, notwoe.DDOptions{Verify: p.req.verify, Progress: prog})
	if err != nil {
		return opResult{}, mapLibError(err)
	}
	render := func() string {
		var b strings.Builder
		b.WriteString(locales.ResultDDWritten(guiFormatBytes(res.BytesWritten), p.req.devicePath))
		b.WriteString(locales.ResultSourceSHA(res.SourceSHA256))
		if res.Verified {
			b.WriteString(locales.ResultDeviceSHA(res.DeviceSHA256))
		}
		if res.IntegrityChecked {
			b.WriteString(locales.ResultFlashIntegrityOK(res.IntegrityPasses, guiFormatBytes(res.IntegrityBytes)))
		}
		return b.String()
	}
	leadKind := "dd"
	if res.Verified {
		leadKind = "ddVerified"
	}
	return opResult{text: render(), render: render, leadKind: leadKind, verified: res.Verified}, nil
}
