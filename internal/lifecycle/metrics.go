package lifecycle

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
	for transition, count := range prev.Transitions {
		next.Transitions[transition] = count
	}
	next.Transitions[StateTransition{From: change.From, To: change.To}]++

	duration := change.At.Sub(snap.Since).Seconds()
	if snap.State == Starting && change.To == Running && snap.Gen == change.Gen {
		next.TimeToReady = observe(next.TimeToReady, duration)
	}
	if snap.State == Stopping && change.To == Stopped && snap.Gen == change.Gen {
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
