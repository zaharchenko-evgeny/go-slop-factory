package triggerkit

import (
	"testing"
	"time"
)

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func fires(t *testing.T, expr, tz, from string, want ...string) {
	t.Helper()
	s, err := ParseSchedule(expr, tz)
	if err != nil {
		t.Fatalf("ParseSchedule(%q): %v", expr, err)
	}
	at := utc(from)
	for _, w := range want {
		at = s.Next(at)
		if !at.Equal(utc(w)) {
			t.Fatalf("%q after %s: got %s, want %s", expr, from, at.UTC().Format(time.RFC3339), w)
		}
	}
}

func TestUnixCron(t *testing.T) {
	// 2026-01-05 is a Monday.
	fires(t, "*/15 * * * *", "", "2026-01-05T10:07:30Z", "2026-01-05T10:15:00Z", "2026-01-05T10:30:00Z")
	fires(t, "0,30 9-17/4 * * 1-5", "", "2026-01-05T08:00:00Z",
		"2026-01-05T09:00:00Z", "2026-01-05T09:30:00Z", "2026-01-05T13:00:00Z", "2026-01-05T13:30:00Z",
		"2026-01-05T17:00:00Z", "2026-01-05T17:30:00Z", "2026-01-06T09:00:00Z")
	fires(t, "0 0 * * 7", "", "2026-01-05T00:00:00Z", "2026-01-11T00:00:00Z") // 7 is Sunday
	fires(t, "0 12 1 * 1", "", "2026-01-02T00:00:00Z", "2026-01-05T12:00:00Z", "2026-01-12T12:00:00Z")
	fires(t, "0 0 29 2 *", "", "2026-01-01T00:00:00Z", "2028-02-29T00:00:00Z")
	fires(t, "5 4 * 3-4,10 *", "", "2026-04-30T05:00:00Z", "2026-10-01T04:05:00Z")
	fires(t, "0 0 1 1 *", "", "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z") // strictly after

	s, _ := ParseSchedule("0 0 31 2 *", "")
	if got := s.Next(utc("2026-01-01T00:00:00Z")); !got.IsZero() {
		t.Fatalf("impossible date fired at %s", got)
	}
	for _, bad := range []string{"* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *", "a * * * *"} {
		if _, err := ParseSchedule(bad, ""); err == nil {
			t.Errorf("ParseSchedule(%q) accepted", bad)
		}
	}
}

func TestTimezones(t *testing.T) {
	// Berlin enters summer time on 2026-03-29: 09:00 local is 08:00 UTC before and 07:00 UTC after.
	fires(t, "0 9 * * *", "Europe/Berlin", "2026-03-27T12:00:00Z", "2026-03-28T08:00:00Z", "2026-03-29T07:00:00Z")
	fires(t, "0 9 * * *", "", "2026-03-27T12:00:00Z", "2026-03-28T09:00:00Z", "2026-03-29T09:00:00Z")
	// 02:30 does not exist in Berlin on 2026-03-29, so that day is skipped.
	fires(t, "30 2 * * *", "Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-30T00:30:00Z")
	// Back to winter time on 2026-10-25.
	fires(t, "0 9 * * *", "Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T08:00:00Z")

	if _, err := ParseSchedule("0 9 * * *", "Mars/Olympus"); err == nil {
		t.Fatal("unknown timezone accepted")
	}
}

func TestIntervalSchedule(t *testing.T) {
	fires(t, "interval: 30 */6 *", "", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", "2026-01-01T06:30:00Z", "2026-01-01T12:30:00Z")
	fires(t, "interval: */45 * *", "", "2026-01-01T00:00:00Z", "2026-01-01T00:45:00Z", "2026-01-01T01:30:00Z")
	// Days count from 1970-01-01: 2026-01-01 is day 20454, so the next multiple of 100 is 2026-02-16.
	fires(t, "interval: 1 12 */100", "", "2026-01-01T00:00:00Z", "2026-02-16T12:01:00Z", "2026-05-27T12:01:00Z")
	fires(t, "interval: 0 9 */1", "Europe/Berlin", "2026-01-01T00:00:00Z", "2026-01-01T08:00:00Z")
	for _, bad := range []string{
		"interval: */0 * *", "interval: * */2 *", "interval: */5 3 *", "interval: 5 6 7",
		"interval: 5 6 *", "interval: 60 */2 *", "interval: 1 24 */2", "interval: 1 2", "interval: */x * *", "interval:30m",
	} {
		if _, err := ParseSchedule(bad, ""); err == nil {
			t.Errorf("ParseSchedule(%q) accepted", bad)
		}
	}
}

// A step that does not divide its period counts from the start of the period, so the gap between two
// fires shrinks where the period wraps. These pin the output of the grammar as it is today.
func TestIntervalNonDivisorSteps(t *testing.T) {
	// 1440 is not a multiple of 7: the step restarts at midnight, so 23:55 is followed by 00:00.
	fires(t, "interval: */7 * *", "", "2026-01-01T23:40:00Z", "2026-01-01T23:41:00Z", "2026-01-01T23:48:00Z", "2026-01-01T23:55:00Z", "2026-01-02T00:00:00Z", "2026-01-02T00:07:00Z")
	// Hours 0, 5, 10, 15, 20, then 0 again: 20:00 is followed by 00:00, a four-hour gap.
	fires(t, "interval: 0 */5 *", "", "2026-01-01T09:00:00Z", "2026-01-01T10:00:00Z", "2026-01-01T15:00:00Z", "2026-01-01T20:00:00Z", "2026-01-02T00:00:00Z", "2026-01-02T05:00:00Z")
	fires(t, "interval: 15 */5 *", "", "2026-01-01T20:15:00Z", "2026-01-02T00:15:00Z")
	// Days count from the epoch, not from the month: day 20454 is 2026-01-01, 20454 % 4 = 2.
	fires(t, "interval: 0 6 */4", "", "2026-01-01T00:00:00Z", "2026-01-03T06:00:00Z", "2026-01-07T06:00:00Z")
}
