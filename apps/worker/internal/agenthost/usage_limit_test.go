package agenthost

import (
	"testing"
	"time"
)

func TestUsageResetParsesProviderShapes(t *testing.T) {
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.Local)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("time zone database unavailable")
	}
	for line, want := range map[string]time.Time{
		"You've hit your usage limit. Upgrade to Pro or try again at Sep 27th, 2026 1:44 PM.": time.Date(2026, 9, 27, 13, 44, 0, 0, time.Local),
		"You've hit your usage limit. Try again at 3:05 PM.":                                  time.Date(2026, 9, 25, 15, 5, 0, 0, time.Local),
		"You've hit your usage limit. Try again at 9:05 AM.":                                  time.Date(2026, 9, 26, 9, 5, 0, 0, time.Local),
		`{"error":{"type":"usage_limit_reached","resets_in_seconds":3600}}`:                   now.Add(time.Hour),
		`{"message":"{\"type\":\"usage_limit_reached\",\"resets_at\":1790500000}"}`:           time.Unix(1790500000, 0),
		"You've hit your limit · resets 3pm (Europe/Berlin)":                                  clockReset("3:00 PM", "3:04 PM", now.In(berlin)),
		"You've hit your usage limit. Try again later.":                                       {},
		"You've hit your usage limit. Try again at Jan 2nd, 2027 1:00 PM.":                    {},
	} {
		if got := usageReset(line, now); !got.Equal(want) {
			t.Errorf("usageReset(%q) = %s, want %s", line, got, want)
		}
	}
}

func TestUsageLimitAvailabilityIsBounded(t *testing.T) {
	now := time.Now()
	for _, fixture := range []struct {
		reset, want time.Time
	}{
		{time.Time{}, now.Add(UsageLimitBackoff)},
		{now.Add(-time.Minute), now.Add(UsageLimitBackoff)},
		{now.Add(30 * time.Hour), now.Add(30 * time.Hour)},
		{now.Add(30 * 24 * time.Hour), now.Add(UsageLimitBackoff)},
	} {
		failure := &ProviderFailure{Provider: "codex", Code: "usage_limited", ResetAt: fixture.reset}
		if got := failure.AvailableAt(now); !got.Equal(fixture.want) {
			t.Errorf("reset %s: available %s, want %s", fixture.reset, got, fixture.want)
		}
	}
	if got := (&ProviderFailure{Provider: "codex", Code: "process_failed"}).AvailableAt(now); !got.IsZero() {
		t.Fatalf("ordinary failure became an availability wait: %s", got)
	}
}
