package instill

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// APMAuditReport is the parsed subset of `apm audit -f json` output.
type APMAuditReport struct {
	Passed   bool            `json:"passed"`
	Complete bool            `json:"complete"`
	Checks   []APMAuditCheck `json:"checks"`
	Errors   []APMAuditError `json:"errors,omitempty"`
	Summary  APMAuditSummary `json:"summary"`
}

// APMAuditError is one top-level error emitted by `apm audit -f json`.
type APMAuditError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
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

// RunAPMAudit runs `apm audit --no-drift` in root (preflight/status).
// Overwrite postflight uses RunAPMAuditWithDrift instead.
// APM exits non-zero when checks fail but still writes the JSON report
// to stdout, so a well-formed failing report is returned as a report,
// not an error. Only non-JSON or malformed output is an error.
func RunAPMAudit(runner CommandRunner, root string) (APMAuditReport, error) {
	return runAPMAudit(runner, root, true)
}

// RunAPMAuditWithDrift runs `apm audit` without --no-drift, for the
// overwrite postflight where drift must be caught.
func RunAPMAuditWithDrift(runner CommandRunner, root string) (APMAuditReport, error) {
	return runAPMAudit(runner, root, false)
}

func runAPMAudit(runner CommandRunner, root string, noDrift bool) (APMAuditReport, error) {
	args := []string{"audit", "--ci", "--no-policy"}
	if noDrift {
		args = append(args, "--no-drift")
	}
	args = append(args, "--no-fail-fast", "-f", "json")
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

// IsLockfileFormatErrorCheck reports whether a failed audit check indicates
// a corrupt or unsupported lockfile rather than a merely missing one. Only
// lockfile-scoped checks are considered, so an unrelated check whose text
// happens to mention "LockfileFormatError" (e.g. a dependency named
// owner/LockfileFormatError-demo) does not match.
func IsLockfileFormatErrorCheck(check APMAuditCheck) bool {
	if check.Passed {
		return false
	}
	if strings.EqualFold(check.Name, "LockfileFormatError") ||
		strings.EqualFold(check.Name, "UnsupportedLockfileVersionError") {
		return true
	}
	if !strings.EqualFold(check.Name, "lockfile") && !strings.EqualFold(check.Name, "lockfile-exists") {
		return false
	}
	fields := []string{check.Message, string(check.Remediation)}
	fields = append(fields, check.Details...)
	for _, field := range fields {
		if strings.Contains(field, "LockfileFormatError") ||
			strings.Contains(field, "UnsupportedLockfileVersionError") ||
			containsFold(field, "invalid deployment record") ||
			containsFold(field, "invalid lockfile yaml") ||
			containsFold(field, "unsupported lockfile version") {
			return true
		}
	}
	return false
}

func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

func isUnsupportedLockfileVersionText(fields ...string) bool {
	for _, field := range fields {
		if strings.Contains(field, "UnsupportedLockfileVersionError") ||
			containsFold(field, "unsupported lockfile version") {
			return true
		}
	}
	return false
}

// FindLockfileFormatError returns a detail string describing the first
// LockfileFormatError or UnsupportedLockfileVersionError found in the
// report's top-level errors or checks, and whether it is an unsupported
// lockfile version (which needs an APM upgrade rather than a regenerate).
func FindLockfileFormatError(report APMAuditReport) (string, bool, bool) {
	for _, e := range report.Errors {
		if !strings.EqualFold(e.Code, "LockfileFormatError") &&
			!strings.EqualFold(e.Code, "UnsupportedLockfileVersionError") {
			continue
		}
		detail := e.Message
		if detail == "" {
			detail = e.Code
		}
		return detail, isUnsupportedLockfileVersionText(e.Code, e.Message), true
	}
	for _, check := range report.Checks {
		if !IsLockfileFormatErrorCheck(check) {
			continue
		}
		detail := check.Message
		if joined := strings.Join(check.Details, "; "); joined != "" {
			if detail != "" {
				detail += ": " + joined
			} else {
				detail = joined
			}
		}
		if remediation := strings.TrimSpace(string(check.Remediation)); remediation != "" {
			if detail != "" {
				detail += " remediation: " + remediation
			} else {
				detail = "remediation: " + remediation
			}
		}
		if detail == "" {
			detail = check.Name
		}
		fields := append([]string{check.Name, check.Message, string(check.Remediation)}, check.Details...)
		return detail, isUnsupportedLockfileVersionText(fields...), true
	}
	return "", false, false
}
