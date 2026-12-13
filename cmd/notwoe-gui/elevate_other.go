//go:build !linux && !darwin && !windows

package main

import "fmt"

// startElevatedHelper has no supported mechanism on this platform; tell
// the user how to run the write elevated instead.
var startElevatedHelper = func(reqFile, progFile string, _ string) (wait func() error, waitable bool, err error) {
	return nil, false, fmt.Errorf("automatic elevation is not supported on this platform; run the CLI with sudo instead (sudo notwoe write ...)")
}
