//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// startElevatedHelper launches this binary's write-helper mode elevated:
// via sudo -S when a password was collected in-app, else via pkexec
// (polkit GUI authentication) as a fallback. The GUI itself stays running
// unprivileged; only the helper process is root. wait blocks until the
// helper exits and reports pkexec's stderr (e.g. authentication cancelled)
// on failure. waitable is true: the process can be waited on.
var startElevatedHelper = func(reqFile, progFile string, password string) (wait func() error, waitable bool, err error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, false, fmt.Errorf("finding own executable: %w", err)
	}
	if password != "" {
		if wait, handled, serr := startSudoHelper(exe, []string{"write-helper", reqFile, progFile}, password); handled {
			return wait, true, serr
		}
	}
	pkexec, err := exec.LookPath("pkexec")
	if err != nil {
		return nil, false, fmt.Errorf("pkexec not found: install polkit, or run the CLI with sudo")
	}
	cmd := exec.Command(pkexec, pkexecArgs(exe, []string{"write-helper", reqFile, progFile})...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("starting elevated writer: %w", err)
	}
	return func() error {
		if werr := cmd.Wait(); werr != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return fmt.Errorf("%s: %w", msg, werr)
			}
			return werr
		}
		return nil
	}, true, nil
}

func pkexecArgs(exe string, args []string) []string {
	out := make([]string, 0, len(args)+1)
	out = append(out, exe)
	return append(out, args...)
}
