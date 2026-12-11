package main

import (
	"reflect"
	"strings"
	"testing"
)

const testModule = "example.com/mod"

func TestParseCoverage(t *testing.T) {
	tests := []struct {
		name    string
		profile string
		want    []Metric
	}{
		{
			name: "per package and total statement coverage",
			profile: `mode: set
example.com/mod/internal/web/a.go:1.1,3.2 3 1
example.com/mod/internal/web/a.go:4.1,5.2 1 0
example.com/mod/internal/web/b.go:1.1,2.2 4 0
example.com/mod/cmd/hostd/main.go:1.1,2.2 2 1
`,
			want: []Metric{
				{Key: "coverage/cmd/hostd", Value: 100, Better: HigherBetter},
				{Key: "coverage/internal/web", Value: 37.5, Better: HigherBetter},
				{Key: "coverage/total", Value: 50, Better: HigherBetter},
			},
		},
		{
			// go test -coverprofile over ./... repeats a block once per test
			// binary that covers it; a block counts once, covered if any run
			// covered it.
			name: "repeated blocks count once",
			profile: `mode: atomic
example.com/mod/internal/web/a.go:1.1,3.2 3 0
example.com/mod/internal/web/a.go:4.1,5.2 1 0
example.com/mod/internal/web/a.go:1.1,3.2 3 7
example.com/mod/internal/web/a.go:4.1,5.2 1 0
`,
			want: []Metric{
				{Key: "coverage/internal/web", Value: 75, Better: HigherBetter},
				{Key: "coverage/total", Value: 75, Better: HigherBetter},
			},
		},
		{
			name: "rounds to two decimals",
			profile: `mode: set
example.com/mod/internal/web/a.go:1.1,3.2 1 1
example.com/mod/internal/web/a.go:4.1,5.2 2 0
`,
			want: []Metric{
				{Key: "coverage/internal/web", Value: 33.33, Better: HigherBetter},
				{Key: "coverage/total", Value: 33.33, Better: HigherBetter},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseCoverage(strings.NewReader(test.profile), testModule)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got %+v\nwant %+v", got, test.want)
			}
		})
	}
}

func TestParseCoverageRejectsMalformedProfiles(t *testing.T) {
	tests := map[string]string{
		"empty":            "",
		"no mode line":     "example.com/mod/a.go:1.1,2.2 1 1\n",
		"missing fields":   "mode: set\nexample.com/mod/a.go:1.1,2.2 1\n",
		"no block range":   "mode: set\nexample.com/mod/a.go 1 1\n",
		"bad count":        "mode: set\nexample.com/mod/a.go:1.1,2.2 1 x\n",
		"outside module":   "mode: set\nother.com/x/a.go:1.1,2.2 1 1\n",
		"no statements at": "mode: set\n",
	}
	for name, profile := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCoverage(strings.NewReader(profile), testModule); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestParseCyclo(t *testing.T) {
	// gocyclo output; a generic receiver puts a space inside the function name.
	output := `30 web (matchForm).parse internal/web/config.go:108:1
16 main run cmd/hostd/main.go:144:1
3 web (Set[K, V]).Add internal/web/set.go:10:1
1 web handler internal/web/web.go:5:1

`
	got, err := parseCyclo(strings.NewReader(output))
	if err != nil {
		t.Fatal(err)
	}
	want := []Function{
		{Complexity: 30, Name: "(matchForm).parse", Package: "internal/web", Pos: "internal/web/config.go:108:1"},
		{Complexity: 16, Name: "run", Package: "cmd/hostd", Pos: "cmd/hostd/main.go:144:1"},
		{Complexity: 3, Name: "(Set[K, V]).Add", Package: "internal/web", Pos: "internal/web/set.go:10:1"},
		{Complexity: 1, Name: "handler", Package: "internal/web", Pos: "internal/web/web.go:5:1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseCycloRejectsMalformedOutput(t *testing.T) {
	tests := map[string]string{
		"empty":             "",
		"too few fields":    "30 web internal/web/config.go:108:1\n",
		"not a number":      "high web parse internal/web/config.go:108:1\n",
		"no position":       "30 web parse config\n",
		"path outside root": "30 web parse ../web/config.go:108:1\n",
	}
	for name, output := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCyclo(strings.NewReader(output)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestCycloMetrics(t *testing.T) {
	functions := []Function{
		{Complexity: 30, Package: "internal/web"},
		{Complexity: 16, Package: "cmd/hostd"},
		{Complexity: 15, Package: "internal/web"}, // at the threshold, not over
		{Complexity: 1, Package: "internal/web"},
		{Complexity: 1, Package: "cmd/hostd"},
	}
	want := []Metric{
		{Key: "cyclo-avg/cmd/hostd", Value: 8.5, Better: LowerBetter},
		{Key: "cyclo-avg/internal/web", Value: 15.33, Better: LowerBetter},
		{Key: "cyclo-avg/total", Value: 12.6, Better: LowerBetter},
		{Key: "cyclo-max/cmd/hostd", Value: 16, Better: LowerBetter},
		{Key: "cyclo-max/internal/web", Value: 30, Better: LowerBetter},
		{Key: "cyclo-max/total", Value: 30, Better: LowerBetter},
		{Key: "cyclo-over15/cmd/hostd", Value: 1, Better: LowerBetter},
		{Key: "cyclo-over15/internal/web", Value: 1, Better: LowerBetter},
		{Key: "cyclo-over15/total", Value: 2, Better: LowerBetter},
	}
	if got := cycloMetrics(functions); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseMutation(t *testing.T) {
	// Trimmed gremlins --output JSON. Efficacy is killed / (killed + lived);
	// timed-out, not-covered and not-viable mutants do not count, matching
	// gremlins' own test_efficacy.
	report := `{"go_module":"example.com/mod","files":[
{"file_name":"a.go","mutations":[
{"id":"internal/lifecycle/a.go:F:CONDITIONALS_NEGATION#1","status":"KILLED"},
{"id":"internal/lifecycle/a.go:F:CONDITIONALS_NEGATION#2","status":"KILLED"},
{"id":"internal/lifecycle/a.go:F:CONDITIONALS_NEGATION#3","status":"LIVED"},
{"id":"internal/lifecycle/a.go:F:ARITHMETIC_BASE#1","status":"TIMED OUT"},
{"id":"internal/lifecycle/a.go:F:ARITHMETIC_BASE#2","status":"NOT COVERED"}]},
{"file_name":"b.go","mutations":[
{"id":"internal/servercfg/b.go:G:ARITHMETIC_BASE#1","status":"KILLED"}]},
{"file_name":"c.go","mutations":[
{"id":"internal/web/c.go:H:ARITHMETIC_BASE#1","status":"NOT COVERED"}]}
],"test_efficacy":75}`
	got, err := parseMutation(strings.NewReader(report))
	if err != nil {
		t.Fatal(err)
	}
	want := []Metric{
		{Key: "mutation/internal/lifecycle", Value: 66.67, Better: HigherBetter},
		{Key: "mutation/internal/servercfg", Value: 100, Better: HigherBetter},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseMutationRejectsMalformedReports(t *testing.T) {
	tests := map[string]string{
		"not json":        "Killed: 16, Lived: 1",
		"no files field":  `{"go_module":"example.com/mod"}`,
		"id without file": `{"files":[{"file_name":"a.go","mutations":[{"id":"","status":"KILLED"}]}]}`,
	}
	for name, report := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parseMutation(strings.NewReader(report)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}
