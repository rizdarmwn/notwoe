//go:build linux

package main

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	blkGetSize64        = 0x80081272
	blkRereadPartitions = 0x1269
)

func listDevicesPlatform() ([]deviceInfo, error) {
	procSizes := parseProcPartitions(readFileString("/proc/partitions"))
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, err
	}
	var out []deviceInfo
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "zram") {
			continue
		}
		base := filepath.Join("/sys/block", name)
		var size int64
		if s, err := strconv.ParseInt(strings.TrimSpace(readFileString(filepath.Join(base, "size"))), 10, 64); err == nil {
			size = s * 512
		} else if sz, ok := procSizes[name]; ok {
			size = sz
		}
		model := firstNonEmpty(
			readFileTrimmed(filepath.Join(base, "device/model")),
			readFileTrimmed(filepath.Join(base, "device/name")),
			readFileTrimmed(filepath.Join(base, "device/vendor")),
		)
		out = append(out, deviceInfo{
			Name:      name,
			Path:      "/dev/" + name,
			Size:      size,
			Removable: readFileTrimmed(filepath.Join(base, "removable")) == "1",
			ReadOnly:  readFileTrimmed(filepath.Join(base, "ro")) == "1",
			Model:     model,
			Serial:    firstNonEmpty(readFileTrimmed(filepath.Join(base, "device/serial")), readFileTrimmed(filepath.Join(base, "wwid"))),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func readFileString(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

func readFileTrimmed(p string) string {
	return strings.TrimSpace(readFileString(p))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseProcPartitions maps device name -> size in bytes (blocks are 1024B).
func parseProcPartitions(text string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		blocks, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		out[fields[3]] = blocks * 1024
	}
	return out
}

func platformBlockSize(f *os.File) (int64, error) {
	var size uint64
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(blkGetSize64), uintptr(unsafe.Pointer(&size)))
	if errno != 0 {
		return 0, errno
	}
	return int64(size), nil
}

func rereadPartitionsOS(f *os.File) {
	for attempt := 0; attempt < 5; attempt++ {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(blkRereadPartitions), 0)
		if errno == 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func deviceMounts(_ string) ([]mountInfo, error) {
	return parseProcMounts(readFileString("/proc/mounts")), nil
}

func parseProcMounts(text string) []mountInfo {
	var out []mountInfo
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		src, rest, ok := strings.Cut(line, " ")
		if !ok || src == "" {
			continue
		}
		target := rest
		if t, _, ok := strings.Cut(rest, " "); ok {
			target = t
		}
		out = append(out, mountInfo{
			Source: strings.ReplaceAll(src, `\040`, " "),
			Target: strings.ReplaceAll(target, `\040`, " "),
		})
	}
	return out
}
