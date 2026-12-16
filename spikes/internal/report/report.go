package report

import (
	"fmt"
	"io"
)

// Report writes RESULT and MEASURE lines in the spike log format.
type Report struct {
	w io.Writer
}

// New returns a Report that writes to w.
func New(w io.Writer) *Report {
	return &Report{w: w}
}

// Check prints RESULT <id> PASS|FAIL <desc>: <detail>.
func (r *Report) Check(id, desc string, ok bool, detail string) {
	status := "FAIL"
	if ok {
		status = "PASS"
	}
	fmt.Fprintf(r.w, "RESULT\t%s\t%s\t%s: %s\n", id, status, desc, detail)
}

// Info prints RESULT <id> INFO <detail>.
func (r *Report) Info(id, detail string) {
	fmt.Fprintf(r.w, "RESULT\t%s\tINFO\t%s\n", id, detail)
}

// Measure prints MEASURE <id> <name> <value> <unit>.
func (r *Report) Measure(id, name string, value float64, unit string) {
	fmt.Fprintf(r.w, "MEASURE\t%s\t%s\t%.3f\t%s\n", id, name, value, unit)
}
