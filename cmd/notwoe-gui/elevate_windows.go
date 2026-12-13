//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	shell32           = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = shell32.NewProc("ShellExecuteW")
)

// startElevatedHelper launches this binary's write-helper mode elevated
// via ShellExecute's "runas" verb (the UAC prompt). The GUI itself stays
// running unelevated; only the helper process is elevated. ShellExecute
// cannot wait on the launched process, so waitable is false and
// completion is detected via the helper's final progress-file line.
var startElevatedHelper = func(reqFile, progFile string, _ string) (wait func() error, waitable bool, err error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, false, fmt.Errorf("finding own executable: %w", err)
	}
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return nil, false, err
	}
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return nil, false, err
	}
	params, err := syscall.UTF16PtrFromString(windowsJoinArgs([]string{"write-helper", reqFile, progFile}))
	if err != nil {
		return nil, false, err
	}
	dir, err := syscall.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return nil, false, err
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(dir)),
		1, // SW_SHOWNORMAL
	)
	if int32(ret) <= 32 {
		if int32(ret) == 5 {
			return nil, false, fmt.Errorf("elevation cancelled (UAC declined)")
		}
		return nil, false, fmt.Errorf("ShellExecute runas failed (code %d): %v", int32(ret), callErr)
	}
	return func() error { return nil }, false, nil
}

func windowsJoinArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = windowsQuoteArg(a)
	}
	return strings.Join(quoted, " ")
}

func windowsQuoteArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}
