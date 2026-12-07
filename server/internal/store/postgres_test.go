package store

import "testing"

func TestComposeStatus(t *testing.T) {
	tests := []struct {
		total, running, unhealthy int
		want                      string
	}{
		{0, 0, 0, "UNKNOWN"},
		{2, 2, 0, "RUNNING"},
		{2, 1, 0, "DEGRADED"},
		{2, 2, 1, "DEGRADED"},
		{2, 0, 0, "STOPPED"},
	}
	for _, tt := range tests {
		if got := composeStatus(tt.total, tt.running, tt.unhealthy); got != tt.want {
			t.Errorf("composeStatus(%d,%d,%d)=%s, want %s", tt.total, tt.running, tt.unhealthy, got, tt.want)
		}
	}
}
