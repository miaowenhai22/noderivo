package httpapi

import (
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestPasskeyFreshnessBoundsDatabaseClockSkew(t *testing.T) {
	now := time.Now()
	factor := "webauthn_uv"
	check := func(at time.Time, accepted bool) {
		t.Helper()
		session := domain.Session{StepUpAt: &at, StepUpFactor: &factor}
		if got := accessPolicySatisfied("sensitive", session, now); got != accepted {
			t.Fatalf("Step-up at offset %v: accepted=%v, want %v", at.Sub(now), got, accepted)
		}
	}
	check(now.Add(2*time.Second), true)
	check(now.Add(stepUpClockSkew+time.Second), false)
	check(now.Add(-5*time.Minute+time.Second), true)
	check(now.Add(-5*time.Minute), false)
}
