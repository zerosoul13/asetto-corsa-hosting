package lifecycle

import "maps"

var metricBucketBounds = [...]float64{1, 2, 5, 10, 30, 60, 120}

// StateTransition identifies one observed state change.
type StateTransition struct {
	From State
	To   State
}

// Histogram stores cumulative counts for the lifecycle duration buckets.
type Histogram struct {
	Count   uint64
	Sum     float64
	Buckets [7]uint64
}

// Metrics is the immutable lifecycle metrics value carried by a Snapshot.
// Transitions is copied whenever the supervisor publishes an updated value.
type Metrics struct {
	Transitions  map[StateTransition]uint64
	TimeToReady  Histogram
	StopDuration Histogram
}

// MetricBucketBounds returns the fixed lifecycle histogram bucket bounds.
func MetricBucketBounds() [7]float64 { return metricBucketBounds }

func updateMetrics(prev Metrics, snap *Snapshot, change Change) Metrics {
	next := Metrics{
		Transitions:  make(map[StateTransition]uint64, len(prev.Transitions)+1),
		TimeToReady:  prev.TimeToReady,
		StopDuration: prev.StopDuration,
	}
	maps.Copy(next.Transitions, prev.Transitions)
	next.Transitions[StateTransition{From: change.From, To: change.To}]++

	// Durations count only within one generation: a change from a later
	// attempt says nothing about how long this one took.
	if snap.Gen != change.Gen {
		return next
	}
	duration := change.At.Sub(snap.Since).Seconds()
	switch (StateTransition{From: snap.State, To: change.To}) {
	case StateTransition{From: Starting, To: Running}:
		next.TimeToReady = observe(next.TimeToReady, duration)
	case StateTransition{From: Stopping, To: Stopped}:
		next.StopDuration = observe(next.StopDuration, duration)
	}
	return next
}

func observe(histogram Histogram, seconds float64) Histogram {
	histogram.Count++
	histogram.Sum += seconds
	for i, bound := range metricBucketBounds {
		if seconds <= bound {
			histogram.Buckets[i]++
		}
	}
	return histogram
}
