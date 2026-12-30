package instill

import (
	"encoding/json"
	"fmt"
	"os/exec"
)

// APMAuditReport is the parsed subset of `apm audit -f json` output.
type APMAuditReport struct {
	Passed   bool            `json:"passed"`
	Complete bool            `json:"complete"`
	Checks   []APMAuditCheck `json:"checks"`
	Summary  APMAuditSummary `json:"summary"`
}

// APMAuditCheck is one audit check result.
type APMAuditCheck struct {
	Name        string          `json:"name"`
	Passed      bool            `json:"passed"`
	Message     string          `json:"message"`
	Details     []string        `json:"details"`
	Remediation json.RawMessage `json:"remediation,omitempty"`
}

// APMAuditSummary aggregates audit check outcomes.
type APMAuditSummary struct {
	Total  int `json:"total"`
	Passed int `json:"passed"`
	Failed int `json:"failed"`
	Warned int `json:"warned"`
	NotRun int `json:"not_run"`
}

// RunAPMAudit runs `apm audit` in root and parses its JSON report. APM exits
// non-zero when checks fail but still writes the JSON report to stdout, so a
// well-formed failing report is returned as a report, not an error. Only
// non-JSON or malformed output is an error.
func RunAPMAudit(runner CommandRunner, root string) (APMAuditReport, error) {
	args := []string{"audit", "--ci", "--no-policy", "--no-drift", "--no-fail-fast", "-f", "json"}
	var out []byte
	var err error
	if runner == nil {
		// Capture stdout only: apm writes human-readable check lines to
		// stderr alongside the JSON report.
		command := exec.Command("apm", args...) //nolint:gosec // Command names are fixed and args are controlled by the caller.
		command.Dir = root
		out, err = command.Output()
		if err != nil && len(out) == 0 {
			return APMAuditReport{}, wrapCommandError("apm", err)
		}
	} else {
		out, err = runner("apm", args...)
		if err != nil {
			// A runner error may still carry stdout (e.g. exit 1 with JSON).
			// Parse whatever was returned; only fail if there is no JSON.
			if len(out) == 0 {
				return APMAuditReport{}, wrapCommandError("apm", err)
			}
		}
	}
	var report APMAuditReport
	if unmarshalErr := json.Unmarshal(out, &report); unmarshalErr != nil {
		return APMAuditReport{}, NewExitError(ExitGeneral, fmt.Sprintf("error: cannot parse apm audit output as JSON: %v", unmarshalErr))
	}
	return report, nil
}
