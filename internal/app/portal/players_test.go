package portal

import "testing"

func TestRestartAndStopWarnings(t *testing.T) {
	cases := []struct {
		players int
		known   bool
		restart string
		stop    string
	}{
		{3, true, "Restart now? 3 players will be dropped.", "Stop now? 3 players will be dropped."},
		{1, true, "Restart now? 1 player will be dropped.", "Stop now? 1 player will be dropped."},
		{0, true, "", ""},
		{5, false, "Restart now? Players may be connected.", "Stop now? Players may be connected."},
		{0, false, "Restart now? Players may be connected.", "Stop now? Players may be connected."},
		{-1, true, "", ""},
	}
	for _, tc := range cases {
		if got := restartWarning(tc.players, tc.known); got != tc.restart {
			t.Errorf("restartWarning(%d, %v) = %q, want %q", tc.players, tc.known, got, tc.restart)
		}
		if got := stopWarning(tc.players, tc.known); got != tc.stop {
			t.Errorf("stopWarning(%d, %v) = %q, want %q", tc.players, tc.known, got, tc.stop)
		}
	}
}
