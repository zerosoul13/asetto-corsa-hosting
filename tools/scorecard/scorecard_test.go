package main

import (
	"reflect"
	"testing"
)

func TestCompare(t *testing.T) {
	base := Baseline{
		Tolerance: map[string]float64{"mutation": 1},
		Metrics: map[string]float64{
			"coverage/a":      80,
			"coverage/b":      80,
			"coverage/c":      80,
			"complexity/a":    3,
			"complexity/b":    3,
			"mutation/a":      70,
			"mutation/b":      70,
			"mutation/c":      70,
			"coverage/gone":   50,
			"complexity/same": 0,
		},
	}
	current := []Metric{
		higher("coverage/a", 81),
		higher("coverage/b", 80),
		higher("coverage/c", 79.99), // no tolerance for coverage
		lower("complexity/a", 2),
		lower("complexity/b", 4),
		lower("complexity/same", 0),
		higher("mutation/a", 69.5), // within tolerance
		higher("mutation/b", 69),   // at the tolerance edge
		higher("mutation/c", 68.9), // beyond it
		higher("coverage/fresh", 10),
	}
	want := map[string]Status{
		"coverage/a":      Improved,
		"coverage/b":      Same,
		"coverage/c":      Regressed,
		"complexity/a":    Improved,
		"complexity/b":    Regressed,
		"complexity/same": Same,
		"mutation/a":      Same,
		"mutation/b":      Same,
		"mutation/c":      Regressed,
		"coverage/fresh":  New,
		"coverage/gone":   Missing,
	}

	results := compare(base, current)
	got := map[string]Status{}
	var keys []string
	for _, result := range results {
		got[result.Key] = result.Status
		keys = append(keys, result.Key)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("statuses\ngot  %v\nwant %v", got, want)
	}
	for i := 1; i < len(keys); i++ {
		if keys[i-1] >= keys[i] {
			t.Fatalf("results not sorted by key: %v", keys)
		}
	}
}

func TestCompareCarriesBothValues(t *testing.T) {
	base := Baseline{Metrics: map[string]float64{"coverage/a": 80, "coverage/gone": 50}}
	results := compare(base, []Metric{
		higher("coverage/a", 75),
		higher("coverage/new", 10),
	})
	want := []Result{
		{Key: "coverage/a", Baseline: ptr(80), Current: ptr(75), Status: Regressed},
		{Key: "coverage/gone", Baseline: ptr(50), Status: Missing},
		{Key: "coverage/new", Current: ptr(10), Status: New},
	}
	if !reflect.DeepEqual(results, want) {
		t.Errorf("got %+v\nwant %+v", results, want)
	}
}

func TestRaiseOnlyMovesTheBaselineTowardBetter(t *testing.T) {
	base := Baseline{
		Enforce:   true,
		Tolerance: map[string]float64{"mutation": 1},
		Metrics: map[string]float64{
			"coverage/up":     80,
			"coverage/down":   80,
			"complexity/up":   3,
			"complexity/down": 3,
			"coverage/gone":   50,
		},
	}
	current := []Metric{
		higher("coverage/up", 85),
		higher("coverage/down", 70),
		lower("complexity/up", 5),
		lower("complexity/down", 1),
		higher("mutation/fresh", 60),
	}

	got := raise(base, current)

	want := Baseline{
		Enforce:   true,
		Tolerance: map[string]float64{"mutation": 1},
		Metrics: map[string]float64{
			"coverage/up":     85,
			"coverage/down":   80,
			"complexity/up":   3,
			"complexity/down": 1,
			"coverage/gone":   50,
			"mutation/fresh":  60,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if base.Metrics["coverage/up"] != 80 {
		t.Error("raise changed its input baseline")
	}
}

func ptr(v float64) *float64 { return &v }

func higher(key string, value float64) Metric {
	return Metric{Key: key, Value: value, Better: HigherBetter}
}

func lower(key string, value float64) Metric {
	return Metric{Key: key, Value: value, Better: LowerBetter}
}
