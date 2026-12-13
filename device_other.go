//go:build !linux && !darwin && !windows

package main

import (
	"fmt"
	"os"
)

func listDevicesPlatform() ([]deviceInfo, error) {
	return nil, fmt.Errorf("device listing is not supported on this platform; specify --device explicitly")
}

func platformBlockSize(_ *os.File) (int64, error) {
	return 0, fmt.Errorf("unsupported platform")
}

// rereadPartitionsOS: no portable partition-reread API exists on other
// systems (e.g. GEOM retastes providers on last close on FreeBSD), so the
// meaningful generic action is a final sync before the caller closes.
func rereadPartitionsOS(f *os.File) {
	_ = f.Sync()
}

func deviceMounts(_ string) ([]mountInfo, error) { return nil, nil }
