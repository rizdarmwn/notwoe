package notwoe

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type DeviceInfo struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Size      int64  `json:"size_bytes"`
	Removable bool   `json:"removable"`
	ReadOnly  bool   `json:"read_only"`
	Model     string `json:"model,omitempty"`
	Serial    string `json:"serial,omitempty"`
	Bus       string `json:"bus,omitempty"`
}

type mountInfo struct {
	Source string
	Target string
}

// BlockDevice wraps an opened block device or regular file used as a disk image.
type BlockDevice struct {
	file      *os.File
	path      string
	size      int64
	isRegular bool
	created   bool
	info      os.FileInfo
}

func (d *BlockDevice) ReadAt(p []byte, off int64) (int, error)  { return d.file.ReadAt(p, off) }
func (d *BlockDevice) WriteAt(p []byte, off int64) (int, error) { return d.file.WriteAt(p, off) }
func (d *BlockDevice) Sync() error                              { return d.file.Sync() }
func (d *BlockDevice) Close() error                             { return d.file.Close() }
func (d *BlockDevice) Size() int64                              { return d.size }
func (d *BlockDevice) Path() string                             { return d.path }

// IsRegular reports whether the device is a regular file (a disk image)
// rather than a physical block device.
func (d *BlockDevice) IsRegular() bool { return d.isRegular }

// OpenBlockDevice opens path read-write. If create is true a missing regular
// file is created (size 0); the caller is responsible for sizing it.
func OpenBlockDevice(devPath string, create bool) (*BlockDevice, error) {
	info, statErr := os.Stat(devPath)
	created := false
	if statErr != nil {
		if !os.IsNotExist(statErr) {
			return nil, statErr
		}
		if !create {
			return nil, fmt.Errorf("device %s: %v", devPath, statErr)
		}
		info = nil
		created = true
	}
	flags := os.O_RDWR
	if created {
		flags |= os.O_CREATE
	}
	// Only a physical (block) target can fail for lack of administrator
	// rights; naming that cause for a regular file in an unwritable
	// folder sends the user chasing sudo when the fix is a different path.
	physical := info != nil && !info.Mode().IsRegular()
	f, err := os.OpenFile(devPath, flags, 0o644)
	if err != nil {
		if physical {
			return nil, fmt.Errorf("opening %s: %w (writing to a physical disk usually requires administrator/root privileges — re-run with sudo on Linux/macOS, or from an elevated prompt on Windows)", devPath, err)
		}
		return nil, fmt.Errorf("opening %s: %w", devPath, err)
	}
	if created {
		info, err = f.Stat()
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("stat %s: %w", devPath, err)
		}
	}
	isReg := info != nil && info.Mode().IsRegular()
	size, err := determineDeviceSize(f, isReg)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: cannot determine size: %w", devPath, err)
	}
	return &BlockDevice{file: f, path: devPath, size: size, isRegular: isReg, created: created, info: info}, nil
}

// determineDeviceSize uses platform ioctls for block devices and falls back
// to seeking to the end (correct for regular files).
func determineDeviceSize(f *os.File, isRegular bool) (int64, error) {
	if !isRegular {
		if sz, err := platformBlockSize(f); err == nil && sz > 0 {
			return sz, nil
		}
	}
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	return end, nil
}

// ResizeRegular truncates/extends a regular-file device to size bytes.
func (d *BlockDevice) ResizeRegular(size int64) error {
	if !d.isRegular {
		return fmt.Errorf("ResizeRegular called on non-regular device %s", d.path)
	}
	if err := d.file.Truncate(size); err != nil {
		return err
	}
	d.size = size
	return nil
}

func IsBlockDeviceInfo(info os.FileInfo) bool {
	return info.Mode()&os.ModeDevice != 0 && info.Mode()&os.ModeCharDevice == 0
}

func IsCharDeviceInfo(info os.FileInfo) bool {
	return info.Mode()&os.ModeCharDevice != 0
}

func SamePathFile(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 == nil && err2 == nil && aa == bb {
		return true
	}
	ia, ea := os.Stat(a)
	if ea != nil {
		return false
	}
	ib, eb := os.Stat(b)
	if eb != nil {
		return false
	}
	return os.SameFile(ia, ib)
}

func isPartitionOfDevice(devPath, src string) bool {
	if src == devPath {
		return true
	}
	if !strings.HasPrefix(src, devPath) {
		return false
	}
	rest := src[len(devPath):]
	if rest == "" {
		return true
	}
	c := rest[0]
	if c >= '0' && c <= '9' {
		return true
	}
	if c == 'p' && len(rest) > 1 && rest[1] >= '0' && rest[1] <= '9' {
		return true
	}
	return false
}

func mountsAffecting(mounts []mountInfo, devPath string) []mountInfo {
	var out []mountInfo
	for _, m := range mounts {
		if isPartitionOfDevice(devPath, m.Source) {
			out = append(out, m)
		}
	}
	return out
}

func mountContainsRoot(mounts []mountInfo) bool {
	for _, m := range mounts {
		if m.Target == "/" {
			return true
		}
	}
	return false
}

// CheckDeviceSafety refuses to write to a mounted device (or, without
// forceSystem, to the disk containing the root filesystem).
func CheckDeviceSafety(devPath string, isRegular bool, force, forceSystem bool) error {
	if isRegular {
		return nil
	}
	mounts, err := deviceMounts(devPath)
	if err != nil || len(mounts) == 0 {
		return nil // best effort per-platform; errors are non-fatal here
	}
	affecting := mountsAffecting(mounts, devPath)
	if len(affecting) == 0 {
		return nil
	}
	if mountContainsRoot(affecting) && !forceSystem {
		return fmt.Errorf("%s contains the root filesystem (%s) — refusing to overwrite the system disk (pass --force-system-disk only if you really mean it)", devPath, affecting[0].Source)
	}
	if !force {
		var targets []string
		for _, m := range affecting {
			targets = append(targets, fmt.Sprintf("%s on %s", m.Source, m.Target))
		}
		return fmt.Errorf("%s has mounted partitions (%s) — unmount it first or pass --force", devPath, strings.Join(targets, ", "))
	}
	return nil
}

// listedDeviceSize returns the size of path as reported by the
// unprivileged device listing (size > 0), if listed.
func listedDeviceSize(devs []DeviceInfo, path string) (int64, bool) {
	for _, d := range devs {
		if d.Path == path && d.Size > 0 {
			return d.Size, true
		}
	}
	return 0, false
}

// ProbeDeviceSize opens a device read-only to determine its size without
// requiring write access yet. When the open is refused for lack of
// permission (the normal case for an unprivileged user facing a physical
// disk), it falls back to the size from the unprivileged device listing
// (/sys/block, diskutil, Get-Disk): preflight and the confirmation
// summary can then proceed, and the permission failure surfaces only at
// the actual write — where the GUI offers its administrator-password
// dialog after the user has seen and confirmed the plan.
func ProbeDeviceSize(devPath string) (int64, error) {
	f, err := os.OpenFile(devPath, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			if devs, lerr := ListDevices(); lerr == nil {
				if size, ok := listedDeviceSize(devs, devPath); ok {
					return size, nil
				}
			}
		}
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return determineDeviceSize(f, info.Mode().IsRegular())
}

// rereadPartitions asks the kernel to re-read the partition table after a
// write (see rereadPartitionsOS in the per-OS files: BLKRREREAD on Linux,
// storage rescan on Windows/macOS, sync elsewhere). Best effort only — the
// write itself has already been synced by the caller.
func rereadPartitions(d *BlockDevice) {
	if d == nil || d.file == nil {
		return
	}
	rereadPartitionsOS(d.file)
}

func IsTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}
