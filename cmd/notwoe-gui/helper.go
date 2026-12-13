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
	"os"

	"github.com/rizdarmwn/notwoe"
)

type helperRequest struct {
	ImagePath      string `json:"imagePath"`
	DevicePath     string `json:"devicePath"`
	Mode           string `json:"mode"`
	PartitionStyle string `json:"partitionStyle"`
	DataFormat     string `json:"dataFormat"`
	Label          string `json:"label"`
	ESPSize        int64  `json:"espSize"`
	DeviceSize     int64  `json:"deviceSize"`
	Force          bool   `json:"force"`
	ForceSystem    bool   `json:"forceSystem"`
	Verify         bool   `json:"verify"`
}

func (h helperRequest) toRequest() writeRequest {
	return writeRequest{
		imagePath:      h.ImagePath,
		devicePath:     h.DevicePath,
		mode:           h.Mode,
		partitionStyle: h.PartitionStyle,
		dataFormat:     h.DataFormat,
		label:          h.Label,
		espSize:        h.ESPSize,
		deviceSize:     h.DeviceSize,
		force:          h.Force,
		forceSystem:    h.ForceSystem,
		verify:         h.Verify,
	}
}

func fromRequest(r writeRequest) helperRequest {
	return helperRequest{
		ImagePath:      r.imagePath,
		DevicePath:     r.devicePath,
		Mode:           r.mode,
		PartitionStyle: r.partitionStyle,
		DataFormat:     r.dataFormat,
		Label:          r.label,
		ESPSize:        r.espSize,
		DeviceSize:     r.deviceSize,
		Force:          r.force,
		ForceSystem:    r.forceSystem,
		Verify:         r.verify,
	}
}

type helperProgress struct {
	Fraction float64 `json:"fraction,omitempty"`
	Phase    string  `json:"phase,omitempty"`
	Done     int64   `json:"done,omitempty"`
	Total    int64   `json:"total,omitempty"`
	Result   string  `json:"result,omitempty"`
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
	prep, err := prepareWrite(hreq.toRequest())
	if err != nil {
		return fail(err)
	}
	prog := notwoe.NewProgress(nil, false, 0).OnProgress(func(frac float64, phase string, done, total int64) {
		emit(helperProgress{Fraction: frac, Phase: phase, Done: done, Total: total})
	})
	result, err := prep.execute(prog)
	prog.Finish()
	if err != nil {
		return fail(err)
	}
	emit(helperProgress{Finished: true, Result: result})
	return 0
}
