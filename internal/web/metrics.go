package web

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

var metricStates = [...]lifecycle.State{
	lifecycle.Stopped,
	lifecycle.Starting,
	lifecycle.Running,
	lifecycle.Stopping,
	lifecycle.Failed,
}

func (h *handler) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	if _, err := w.Write(formatMetrics(h.sup.Status())); err != nil {
		return
	}
}

func formatMetrics(snapshot lifecycle.Snapshot) []byte {
	var out []byte
	out = fmt.Appendf(out, "# HELP hostd_lifecycle_transitions_total Total number of lifecycle state transitions.\n")
	out = fmt.Appendf(out, "# TYPE hostd_lifecycle_transitions_total counter\n")
	transitions := make([]lifecycle.StateTransition, 0, len(snapshot.Metrics.Transitions))
	for transition := range snapshot.Metrics.Transitions {
		transitions = append(transitions, transition)
	}
	sort.Slice(transitions, func(i, j int) bool {
		if transitions[i].From != transitions[j].From {
			return transitions[i].From < transitions[j].From
		}
		return transitions[i].To < transitions[j].To
	})
	for _, transition := range transitions {
		out = fmt.Appendf(out, "hostd_lifecycle_transitions_total{from=%q,to=%q} %d\n",
			stateLabel(transition.From), stateLabel(transition.To),
			snapshot.Metrics.Transitions[transition])
	}

	out = fmt.Appendf(out, "# HELP hostd_lifecycle_state Current lifecycle state (1 for the current state, 0 otherwise).\n")
	out = fmt.Appendf(out, "# TYPE hostd_lifecycle_state gauge\n")
	for _, state := range metricStates {
		value := 0
		if snapshot.State == state {
			value = 1
		}
		out = fmt.Appendf(out, "hostd_lifecycle_state{state=%q} %d\n", stateLabel(state), value)
	}

	out = appendHistogram(out, "hostd_time_to_ready_seconds", "Seconds from starting to running.", snapshot.Metrics.TimeToReady)
	out = appendHistogram(out, "hostd_stop_duration_seconds", "Seconds from stopping to stopped.", snapshot.Metrics.StopDuration)
	return out
}

func appendHistogram(out []byte, name, help string, histogram lifecycle.Histogram) []byte {
	out = fmt.Appendf(out, "# HELP %s %s\n# TYPE %s histogram\n", name, help, name)
	for i, bound := range lifecycle.MetricBucketBounds() {
		out = fmt.Appendf(out, "%s_bucket{le=%q} %d\n", name,
			strconv.FormatFloat(bound, 'f', -1, 64), histogram.Buckets[i])
	}
	out = fmt.Appendf(out, "%s_bucket{le=\"+Inf\"} %d\n", name, histogram.Count)
	out = fmt.Appendf(out, "%s_sum %s\n", name, strconv.FormatFloat(histogram.Sum, 'g', -1, 64))
	out = fmt.Appendf(out, "%s_count %d\n", name, histogram.Count)
	return out
}

func stateLabel(state lifecycle.State) string {
	return strings.ToLower(state.String())
}
