package main

import (
	"maps"
	"slices"
	"strings"
)

// Baseline is quality/baseline.json: the committed numbers a run is
// compared against. Tolerance is keyed by metric family (the key prefix
// before "/"); a family with no entry has zero tolerance.
type Baseline struct {
	Enforce   bool               `json:"enforce"`
	Tolerance map[string]float64 `json:"tolerance"`
	Metrics   map[string]float64 `json:"metrics"`
}

// Status is how a current metric stands against the baseline.
type Status string

const (
	Improved  Status = "improved"
	Same      Status = "same"      // equal, or worse by no more than the tolerance
	Regressed Status = "regressed" // worse than the baseline beyond the tolerance
	New       Status = "new"       // not in the baseline
	Missing   Status = "missing"   // in the baseline, not measured this run
)

// Result is one row of the scorecard. Baseline is nil for a new metric and
// Current is nil for a missing one.
type Result struct {
	Key      string   `json:"key"`
	Baseline *float64 `json:"baseline"`
	Current  *float64 `json:"current"`
	Status   Status   `json:"status"`
}

// compare rates every current metric against the baseline and lists the
// baseline metrics this run did not measure, sorted by key.
func compare(base Baseline, current []Metric) []Result {
	results := make([]Result, 0, len(current)+len(base.Metrics))
	measured := make(map[string]bool, len(current))
	for _, metric := range current {
		measured[metric.Key] = true
		value := metric.Value
		old, ok := base.Metrics[metric.Key]
		if !ok {
			results = append(results, Result{Key: metric.Key, Current: &value, Status: New})
			continue
		}
		results = append(results, Result{
			Key:      metric.Key,
			Baseline: &old,
			Current:  &value,
			Status:   rate(metric, old, base.Tolerance[family(metric.Key)]),
		})
	}
	for key, value := range base.Metrics {
		if !measured[key] {
			results = append(results, Result{Key: key, Baseline: &value, Status: Missing})
		}
	}
	slices.SortFunc(results, func(a, b Result) int { return strings.Compare(a.Key, b.Key) })
	return results
}

func rate(metric Metric, baseline, tolerance float64) Status {
	gain := metric.Value - baseline
	if metric.Better == LowerBetter {
		gain = -gain
	}
	switch {
	case gain > 0:
		return Improved
	case -gain > tolerance:
		return Regressed
	default:
		return Same
	}
}

// raise returns the baseline moved toward every better current value. It
// never moves a metric toward worse, keeps metrics this run did not measure,
// adds new ones, and leaves Enforce and Tolerance alone.
func raise(base Baseline, current []Metric) Baseline {
	raised := base
	raised.Metrics = maps.Clone(base.Metrics)
	if raised.Metrics == nil {
		raised.Metrics = map[string]float64{}
	}
	for _, metric := range current {
		old, ok := raised.Metrics[metric.Key]
		if !ok || rate(metric, old, 0) == Improved {
			raised.Metrics[metric.Key] = metric.Value
		}
	}
	return raised
}

func family(key string) string {
	prefix, _, _ := strings.Cut(key, "/")
	return prefix
}
