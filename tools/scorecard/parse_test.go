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
