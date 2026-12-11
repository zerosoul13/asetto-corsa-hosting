package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	fixtureGoMod = "module example.com/mod\n\ngo 1.24\n"
	// internal/web: 3 of 4 statements, 75%. Total 75%.
	fixtureCover = `mode: set
example.com/mod/internal/web/a.go:1.1,3.2 3 1
example.com/mod/internal/web/a.go:4.1,5.2 1 0
`
	// internal/web: max 16, mean 9, one function over 15.
	fixtureCyclo = `16 web parse internal/web/a.go:1:1
2 web other internal/web/a.go:9:1
`
	// internal/web: 1 killed, 1 lived, 50%.
	fixtureMutation = `{"files":[{"file_name":"a.go","mutations":[
{"id":"internal/web/a.go:F:ARITHMETIC_BASE#1","status":"KILLED"},
{"id":"internal/web/a.go:F:ARITHMETIC_BASE#2","status":"LIVED"}]}]}`
)

// workspace lays out a module root with tool outputs and a baseline, and
// makes it the working directory, as CI runs the tool from the repo root.
func workspace(t *testing.T, baseline string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":        fixtureGoMod,
		"cover.out":     fixtureCover,
		"cyclo.txt":     fixtureCyclo,
		"mutation.json": fixtureMutation,
		"baseline.json": baseline,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	return dir
}

func inputArgs(command string) []string {
	return []string{command, "-baseline", "baseline.json", "-cover", "cover.out", "-cyclo", "cyclo.txt", "-mutation", "mutation.json"}
}

// baselineWith returns a baseline holding the fixture's own values, with
// internal/web coverage set to webCoverage.
func baselineWith(enforce bool, webCoverage float64) string {
	data, err := json.Marshal(Baseline{
		Enforce: enforce,
		Metrics: map[string]float64{
			"coverage/internal/web":     webCoverage,
			"coverage/total":            75,
			"cyclo-avg/internal/web":    9,
			"cyclo-avg/total":           9,
			"cyclo-max/internal/web":    16,
			"cyclo-max/total":           16,
			"cyclo-over15/internal/web": 1,
			"cyclo-over15/total":        1,
			"mutation/internal/web":     50,
		},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestReportOnlyNeverFailsOnARegression(t *testing.T) {
	workspace(t, baselineWith(false, 90))
	var stdout, stderr bytes.Buffer

	err := run(append(inputArgs("report"), "-summary", "summary.md", "-json", "report.json"), &stdout, &stderr)
	if err != nil {
		t.Fatalf("report-only run failed: %v", err)
	}

	out := stdout.String()
	for _, want := range []string{"report only", "| coverage/internal/web | 90 | 75 | -15 | **regressed** |", "| mutation/internal/web | 50 | 50 | 0 | same |", "| 16 | parse | internal/web/a.go:1 |"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	summary, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(summary) != out {
		t.Errorf("summary differs from stdout:\n%s", summary)
	}

	var report struct {
		Enforce   bool     `json:"enforce"`
		Regressed int      `json:"regressed"`
		Results   []Result `json:"results"`
	}
	data, err := os.ReadFile("report.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Enforce || report.Regressed != 1 || len(report.Results) != 9 {
		t.Errorf("report.json = %+v", report)
	}
}

func TestEnforcingFailsOnlyOnARegression(t *testing.T) {
	tests := []struct {
		name        string
		webCoverage float64
		wantErr     bool
	}{
		{name: "regressed", webCoverage: 90, wantErr: true},
		{name: "same", webCoverage: 75},
		{name: "improved", webCoverage: 60},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace(t, baselineWith(true, test.webCoverage))
			var stdout, stderr bytes.Buffer

			err := run(inputArgs("report"), &stdout, &stderr)

			if test.wantErr && !errors.Is(err, errRegressed) {
				t.Fatalf("err = %v, want the regression error", err)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !strings.Contains(stdout.String(), "enforcing") {
				t.Errorf("stdout does not state the enforcing mode:\n%s", stdout.String())
			}
		})
	}
}

func TestEnforcingFailsWhenABaselineMetricIsNotMeasured(t *testing.T) {
	workspace(t, `{"enforce": true, "metrics": {"coverage/internal/web": 75, "coverage/gone": 10}}`)
	var stdout bytes.Buffer

	err := run(inputArgs("report"), &stdout, &bytes.Buffer{})

	if !errors.Is(err, errRegressed) {
		t.Fatalf("err = %v, want the regression error for a missing metric", err)
	}
	if !strings.Contains(err.Error(), "1 missing") {
		t.Errorf("err = %v, want it to count the missing metric", err)
	}
}

func TestReportListsTheMostComplexFunctions(t *testing.T) {
	workspace(t, baselineWith(false, 75))
	var lines strings.Builder
	for complexity := 1; complexity <= 7; complexity++ {
		fmt.Fprintf(&lines, "%d web f%d internal/web/a.go:%d:1\n", complexity, complexity, complexity)
	}
	if err := os.WriteFile("cyclo.txt", []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := run(inputArgs("report"), &stdout, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	_, top, ok := strings.Cut(stdout.String(), "Most complex functions")
	if !ok {
		t.Fatalf("no top-functions section:\n%s", stdout.String())
	}
	var listed []string
	for _, line := range strings.Split(top, "\n") {
		if fields := strings.Split(line, " | "); len(fields) == 3 && strings.HasPrefix(fields[1], "f") {
			listed = append(listed, fields[1])
		}
	}
	if want := []string{"f7", "f6", "f5", "f4", "f3"}; !reflect.DeepEqual(listed, want) {
		t.Errorf("listed %v, want %v", listed, want)
	}
}

func TestSummaryIsAppended(t *testing.T) {
	workspace(t, baselineWith(false, 75))
	if err := os.WriteFile("summary.md", []byte("earlier step\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(append(inputArgs("report"), "-summary", "summary.md"), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	summary, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(summary), "earlier step\n") || !strings.Contains(string(summary), "| Metric |") {
		t.Errorf("summary.md:\n%s", summary)
	}
}

func TestUnreadableInputFailsInEveryMode(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		t.Run(map[bool]string{false: "report only", true: "enforcing"}[enforce], func(t *testing.T) {
			workspace(t, baselineWith(enforce, 75))
			if err := os.WriteFile("mutation.json", []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := run(inputArgs("report"), &bytes.Buffer{}, &bytes.Buffer{})
			if err == nil || errors.Is(err, errRegressed) {
				t.Errorf("err = %v, want an input error", err)
			}
		})
	}
}

func TestUpdateRaisesTheBaseline(t *testing.T) {
	workspace(t, `{"enforce": false, "tolerance": {"mutation": 1}, "metrics": {"coverage/internal/web": 90, "coverage/gone": 10}}`)

	if err := run(inputArgs("update"), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile("baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	var got Baseline
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := Baseline{
		Tolerance: map[string]float64{"mutation": 1},
		Metrics: map[string]float64{
			"coverage/internal/web":     90, // 75 now: never lowered
			"coverage/gone":             10,
			"coverage/total":            75,
			"cyclo-avg/internal/web":    9,
			"cyclo-avg/total":           9,
			"cyclo-max/internal/web":    16,
			"cyclo-max/total":           16,
			"cyclo-over15/internal/web": 1,
			"cyclo-over15/total":        1,
			"mutation/internal/web":     50,
		},
	}
	if got.Enforce != want.Enforce || got.Tolerance["mutation"] != 1 || len(got.Metrics) != len(want.Metrics) {
		t.Fatalf("baseline.json = %s", data)
	}
	for key, value := range want.Metrics {
		if got.Metrics[key] != value {
			t.Errorf("%s = %v, want %v", key, got.Metrics[key], value)
		}
	}
}

func TestRunRejectsBadArguments(t *testing.T) {
	workspace(t, baselineWith(false, 75))
	tests := map[string][]string{
		"no subcommand":      nil,
		"unknown subcommand": {"publish"},
		"no baseline":        {"report", "-cover", "cover.out", "-cyclo", "cyclo.txt"},
		"no cover":           {"report", "-baseline", "baseline.json", "-cyclo", "cyclo.txt"},
		"no cyclo":           {"update", "-baseline", "baseline.json", "-cover", "cover.out"},
		"stray argument":     append(inputArgs("report"), "extra"),
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			if err := run(args, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
