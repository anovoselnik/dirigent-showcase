package agenthost

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A usage limit is an availability wait, not a failed execution. Without a
// reported reset the next check uses this bounded backoff, and implausibly
// distant resets are capped so a misparsed time cannot park work indefinitely.
const (
	UsageLimitBackoff = 15 * time.Minute
	maximumUsageWait  = 7 * 24 * time.Hour
)

var (
	// Codex: "... or try again at Sep 27th, 2026 1:44 PM." (worker-local time),
	// or only "1:44 PM" when the reset is later the same day.
	codexResetDate = regexp.MustCompile(`(?i:try again at) ([A-Z][a-z]{2}) (\d{1,2})(?:st|nd|rd|th), (\d{4}) (\d{1,2}:\d{2} [AP]M)`)
	codexResetTime = regexp.MustCompile(`(?i:try again at) (\d{1,2}:\d{2} [AP]M)`)
	// Claude: "... limit reached · resets 3pm (Europe/Berlin)".
	claudeResetTime = regexp.MustCompile(`resets (\d{1,2})(?::(\d{2}))?\s*([ap]m) \(([A-Za-z0-9_/+-]{1,64})\)`)
	// Structured reset fields, also when escaped inside an error message string.
	resetEpoch   = regexp.MustCompile(`(?i)\\?"resets_?at\\?"\s*:\s*(\d{9,13})`)
	resetSeconds = regexp.MustCompile(`\\?"resets_in_seconds\\?"\s*:\s*(\d{1,9})`)
	limitEpoch   = regexp.MustCompile(`(?i)limit reached\|(\d{9,13})`)
)

// UsageLimited reports an account usage or quota limit.
func (e *ProviderFailure) UsageLimited() bool { return e.Code == "usage_limited" }

// AvailableAt is when a usage-limited provider is next worth trying: its
// reported reset, or bounded backoff when none is known. It is zero for other
// failures.
func (e *ProviderFailure) AvailableAt(now time.Time) time.Time {
	if !e.UsageLimited() {
		return time.Time{}
	}
	if e.ResetAt.After(now) && !e.ResetAt.After(now.Add(maximumUsageWait)) {
		return e.ResetAt
	}
	return now.Add(UsageLimitBackoff)
}

// UsageLimitSummary is the operator-facing description of a usage limit.
func UsageLimitSummary(provider string, reset time.Time) string {
	return provider + " usage limit reached (" + resetText(reset) + ")"
}

func resetText(reset time.Time) string {
	if reset.IsZero() {
		return "reset time not reported"
	}
	return "resets " + reset.Local().Format("2006-01-02 15:04 MST")
}

// Plain-text output is only trusted for unmistakable account-limit wording.
func usageLimitText(line string) bool {
	line = strings.ToLower(line)
	for _, phrase := range []string{"hit your usage limit", "usage limit reached", "usage_limit_reached", "hit your limit"} {
		if strings.Contains(line, phrase) {
			return true
		}
	}
	return false
}

// limit records a usage limit and keeps only its parsed reset time; the raw
// provider line is never retained.
func (c *providerCapture) limit(line []byte) {
	c.usageLimited = true
	if reset := usageReset(string(line), time.Now()); !reset.IsZero() {
		c.resetAt = reset
	}
}

func usageReset(line string, now time.Time) time.Time {
	var reset time.Time
	if match := resetEpoch.FindStringSubmatch(line); match != nil {
		reset = epoch(match[1])
	} else if match := limitEpoch.FindStringSubmatch(line); match != nil {
		reset = epoch(match[1])
	} else if match := resetSeconds.FindStringSubmatch(line); match != nil {
		seconds, _ := strconv.ParseInt(match[1], 10, 64)
		reset = now.Add(time.Duration(seconds) * time.Second)
	} else if match := codexResetDate.FindStringSubmatch(line); match != nil {
		reset, _ = time.ParseInLocation("Jan 2 2006 3:04 PM", match[1]+" "+match[2]+" "+match[3]+" "+match[4], time.Local)
	} else if match := codexResetTime.FindStringSubmatch(line); match != nil {
		reset = clockReset(match[1], "3:04 PM", now.In(time.Local))
	} else if match := claudeResetTime.FindStringSubmatch(line); match != nil {
		location, err := time.LoadLocation(match[4])
		minutes := match[2]
		if minutes == "" {
			minutes = "00"
		}
		if err == nil {
			reset = clockReset(match[1]+":"+minutes+" "+strings.ToUpper(match[3]), "3:04 PM", now.In(location))
		}
	}
	// Discard stale or implausible values rather than scheduling on them.
	if reset.Before(now.Add(-time.Hour)) || reset.After(now.Add(maximumUsageWait)) {
		return time.Time{}
	}
	return reset
}

func epoch(value string) time.Time {
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return time.Time{}
	}
	if number > 1e12 {
		return time.UnixMilli(number)
	}
	return time.Unix(number, 0)
}

// clockReset places a time of day on now's date, moving to the next day when
// that time has already passed.
func clockReset(value, layout string, now time.Time) time.Time {
	clock, err := time.Parse(layout, value)
	if err != nil {
		return time.Time{}
	}
	reset := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
	if reset.Before(now) {
		reset = reset.AddDate(0, 0, 1)
	}
	return reset
}
