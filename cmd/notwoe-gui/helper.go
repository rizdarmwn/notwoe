package main

// Elevated write helper: the GUI re-executes its own binary as
// `write-helper <request.json> <progress.jsonl>` under pkexec / an
// administrator prompt / UAC, so only the write itself runs elevated
// while the GUI stays open in the user's session. The helper speaks the
// same prepareWrite/execute path as the in-process flow and reports
// progress + result as JSON lines appended to the progress file.

import (
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo"
	"os"

	"github.com/rizdarmwn/notwoe"
)

type helperRequest struct {
	Locale          string `json:"locale,omitempty"` // app language tag; the helper says its texts in it
	Action          string `json:"action,omitempty"` // "write" (default) or "repair"
	ImagePath       string `json:"imagePath"`
	DevicePath      string `json:"devicePath"`
	Mode            string `json:"mode"`
	Layout          string `json:"layout,omitempty"`
	BootMode        string `json:"bootMode,omitempty"`
	PartitionStyle  string `json:"partitionStyle"`
	DataFormat      string `json:"dataFormat"`
	Label           string `json:"label"`
	ESPSize         int64  `json:"espSize"`
	ESPClusterSize  int64  `json:"espClusterSize,omitempty"`
	DataClusterSize int64  `json:"dataClusterSize,omitempty"`
	SplitPartSize   int64  `json:"splitPartSize,omitempty"`
	DeviceSize      int64  `json:"deviceSize"`
	Force           bool   `json:"force"`
	ForceSystem     bool   `json:"forceSystem"`
	Verify          bool   `json:"verify"`
	CheckIntegrity  bool   `json:"checkIntegrity,omitempty"`
	IntegrityPasses int    `json:"integrityPasses,omitempty"`
}

func (h helperRequest) toRequest() writeRequest {
	return writeRequest{
		imagePath:       h.ImagePath,
		devicePath:      h.DevicePath,
		mode:            h.Mode,
		layout:          h.Layout,
		bootMode:        h.BootMode,
		partitionStyle:  h.PartitionStyle,
		dataFormat:      h.DataFormat,
		label:           h.Label,
		espSize:         h.ESPSize,
		espClusterSize:  h.ESPClusterSize,
		dataClusterSize: h.DataClusterSize,
		splitPartSize:   h.SplitPartSize,
		deviceSize:      h.DeviceSize,
		force:           h.Force,
		forceSystem:     h.ForceSystem,
		verify:          h.Verify,
		checkIntegrity:  h.CheckIntegrity,
		integrityPasses: h.IntegrityPasses,
		action:          h.Action,
	}
}

func fromRequest(r writeRequest) helperRequest {
	return helperRequest{
		ImagePath:       r.imagePath,
		DevicePath:      r.devicePath,
		Mode:            r.mode,
		Layout:          r.layout,
		BootMode:        r.bootMode,
		PartitionStyle:  r.partitionStyle,
		DataFormat:      r.dataFormat,
		Label:           r.label,
		ESPSize:         r.espSize,
		ESPClusterSize:  r.espClusterSize,
		DataClusterSize: r.dataClusterSize,
		SplitPartSize:   r.splitPartSize,
		DeviceSize:      r.deviceSize,
		Force:           r.force,
		ForceSystem:     r.forceSystem,
		Verify:          r.verify,
		CheckIntegrity:  r.checkIntegrity,
		IntegrityPasses: r.integrityPasses,
		Action:          r.action,
	}
}

type helperProgress struct {
	Fraction float64 `json:"fraction,omitempty"`
	Phase    string  `json:"phase,omitempty"`
	Done     int64   `json:"done,omitempty"`
	Total    int64   `json:"total,omitempty"`
	Result   string  `json:"result,omitempty"`
	LeadKind string  `json:"leadKind,omitempty"` // opResult lead kind, rendered in the GUI's language
	Verified bool    `json:"verified,omitempty"`
	Error    string  `json:"error,omitempty"`
	Finished bool    `json:"finished,omitempty"`
}

// runWriteHelper is the hidden elevated subcommand entry point. It
// returns the process exit code.
func runWriteHelper(reqPath, progPath string) int {
	progFile, err := os.OpenFile(progPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "write-helper: opening progress file: %v\n", err)
		return 1
	}
	defer progFile.Close()
	emit := func(p helperProgress) {
		line, mErr := json.Marshal(p)
		if mErr != nil {
			return
		}
		_, _ = progFile.Write(append(line, '\n'))
	}
	fail := func(err error) int {
		emit(helperProgress{Finished: true, Error: err.Error()})
		fmt.Fprintf(os.Stderr, "write-helper: %v\n", err)
		return 1
	}

	data, err := os.ReadFile(reqPath)
	if err != nil {
		return fail(fmt.Errorf("reading request: %w", err))
	}
	var hreq helperRequest
	if err := json.Unmarshal(data, &hreq); err != nil {
		return fail(fmt.Errorf("parsing request: %w", err))
	}
	if hreq.Locale != "" {
		mygo.App.SetLocale(hreq.Locale)
	}
	prog := notwoe.NewProgress(nil, false, 0).OnProgress(func(frac float64, phase string, done, total int64) {
		emit(helperProgress{Fraction: frac, Phase: phase, Done: done, Total: total})
	}).CancelWhen(func() bool {
		// The unprivileged GUI creates this file when the user cancels;
		// the write loops poll it between chunks and stop with
		// ErrCancelled, which the GUI maps back to its cancelled state.
		_, err := os.Stat(progPath + ".cancel")
		return err == nil
	})
	var result string
	var out opResult
	if hreq.Action == "repair" {
		var prep *preparedRepair
		prep, err = prepareRepair(hreq.toRequest())
		if err == nil {
			defer prep.close()
			out, err = prep.executeRepair(prog)
		}
	} else if hreq.Action == "check" {
		var prep *preparedCheck
		prep, err = prepareCheck(hreq.toRequest())
		if err == nil {
			out, err = prep.executeCheck(prog)
		}
	} else {
		var prep *preparedWrite
		prep, err = prepareWrite(hreq.toRequest())
		if err == nil {
			out, err = prep.execute(prog)
		}
	}
	result = out.text
	prog.Finish()
	if err != nil {
		return fail(err)
	}
	emit(helperProgress{Finished: true, Result: result, LeadKind: out.leadKind, Verified: out.verified})
	return 0
}
