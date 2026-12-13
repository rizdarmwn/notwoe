//go:build darwin

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// startElevatedHelper launches this binary's write-helper mode elevated:
// via sudo -S when a password was collected in-app, else via osascript's
// administrator-privileges prompt as a fallback. The GUI itself stays
// running unprivileged; only the helper process is root. wait blocks
// until the helper exits (osascript's `do shell script` waits for it).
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
	script := "do shell script " + appleQuote(shellJoin(exe, []string{"write-helper", reqFile, progFile})) + " with administrator privileges"
	cmd := exec.Command("osascript", "-e", script)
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

func shellJoin(exe string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellQuote(exe))
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func appleQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}
