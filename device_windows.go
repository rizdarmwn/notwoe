//go:build windows

package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func listDevicesPlatform() ([]deviceInfo, error) {
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-Disk | Select-Object Number,FriendlyName,SerialNumber,Size,BusType,IsSystem,IsBoot | ConvertTo-Csv -NoTypeInformation").Output()
	if err != nil {
		return nil, fmt.Errorf("listing disks via PowerShell Get-Disk failed: %w", err)
	}
	return parsePowerShellDiskCSV(string(out))
}

func parsePowerShellDiskCSV(text string) ([]deviceInfo, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) < 1 {
		return nil, fmt.Errorf("no disks reported")
	}
	hdr := map[string]int{}
	for i, h := range rows[0] {
		hdr[strings.TrimSpace(h)] = i
	}
	get := func(row []string, name string) string {
		if i, ok := hdr[name]; ok && i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	var out []deviceInfo
	for _, row := range rows[1:] {
		num, err := strconv.Atoi(get(row, "Number"))
		if err != nil {
			continue
		}
		size, _ := strconv.ParseInt(get(row, "Size"), 10, 64)
		bus := get(row, "BusType")
		out = append(out, deviceInfo{
			Name:      fmt.Sprintf("PhysicalDrive%d", num),
			Path:      fmt.Sprintf(`\\.\PhysicalDrive%d`, num),
			Size:      size,
			Removable: bus == "USB",
			Model:     get(row, "FriendlyName"),
			Serial:    get(row, "SerialNumber"),
			Bus:       bus,
		})
	}
	return out, nil
}

func platformBlockSize(_ *os.File) (int64, error) {
	// Seeking to the end is supported by the common fallback for
	// physical-drive handles; report unsupported here.
	return 0, fmt.Errorf("platformBlockSize unsupported on windows")
}

// rereadPartitionsOS asks Windows to rescan storage devices so the new
// partition table is noticed without a reboot or reinsert.
func rereadPartitionsOS(_ *os.File) {
	_ = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "Update-HostStorageCache").Run()
}

func deviceMounts(devPath string) ([]mountInfo, error) {
	// Map PhysicalDriveN from the path, then ask PowerShell for partitions
	// with drive letters (i.e. mounted).
	var num string
	for _, part := range strings.FieldsFunc(devPath, func(r rune) bool {
		return r == '\\' || r == '.' || r == '/'
	}) {
		if after, ok := strings.CutPrefix(part, "PhysicalDrive"); ok {
			num = after
		}
	}
	if num == "" {
		return nil, nil
	}
	out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		fmt.Sprintf("Get-Partition -DiskNumber %s -ErrorAction SilentlyContinue | Where-Object DriveLetter | Select-Object DiskNumber,DriveLetter | ConvertTo-Csv -NoTypeInformation", num)).Output()
	if err != nil {
		return nil, nil
	}
	r := csv.NewReader(strings.NewReader(string(out)))
	r.FieldsPerRecord = -1
	rows, _ := r.ReadAll()
	var mounts []mountInfo
	for i, row := range rows {
		if i == 0 || len(row) < 2 {
			continue
		}
		mounts = append(mounts, mountInfo{
			Source: devPath,
			Target: row[1] + ":",
		})
	}
	return mounts, nil
}
