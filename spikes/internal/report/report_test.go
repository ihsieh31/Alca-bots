package report_test

import (
	"bytes"
	"testing"

	"github.com/ihsieh31/alca-bots/spikes/internal/report"
)

func TestCheckPrintsPassLine(t *testing.T) {
	var buf bytes.Buffer
	report.New(&buf).Check("S1-H1", "two instances", true, "2 pids")
	want := "RESULT\tS1-H1\tPASS\ttwo instances: 2 pids\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCheckPrintsFailLine(t *testing.T) {
	var buf bytes.Buffer
	report.New(&buf).Check("S1-H1", "two instances", false, "1 pid")
	want := "RESULT\tS1-H1\tFAIL\ttwo instances: 1 pid\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestInfoLine(t *testing.T) {
	var buf bytes.Buffer
	report.New(&buf).Info("S2-H8", "no disk flag")
	want := "RESULT\tS2-H8\tINFO\tno disk flag\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMeasureFormatsThreeDecimals(t *testing.T) {
	var buf bytes.Buffer
	report.New(&buf).Measure("S2-M1", "p50", 1.23456, "s")
	want := "MEASURE\tS2-M1\tp50\t1.235\ts\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
