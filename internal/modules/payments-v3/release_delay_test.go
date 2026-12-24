package paymentsv3

import (
	"errors"
	"testing"
	"time"

	"tasksy/models"
)

func TestReleaseDelayDefaultsTo48Hours(t *testing.T) {
	t.Setenv("RELEASE_DELAY_HOURS", "")
	if got := ReleaseDelay(); got != 48*time.Hour {
		t.Fatalf("default delay = %v, want 48h", got)
	}
}

func TestReleaseDelayFromEnv(t *testing.T) {
	cases := map[string]time.Duration{
		"1":      time.Hour,
		"0.5":    30 * time.Minute,
		"0":      0,
		" 72 ":   72 * time.Hour,
		"abc":    48 * time.Hour, // invalid -> default, never "release immediately" by accident
		"-3":     48 * time.Hour,
		"48.0":   48 * time.Hour,
		"0.0167": time.Duration(0.0167 * float64(time.Hour)),
	}
	for in, want := range cases {
		t.Setenv("RELEASE_DELAY_HOURS", in)
		if got := ReleaseDelay(); got != want {
			t.Errorf("RELEASE_DELAY_HOURS=%q: got %v, want %v", in, got, want)
		}
	}
}

func TestAutoReleaseFrom(t *testing.T) {
	def := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"":                     def,
		"   ":                  def,
		"2027-01-15":           time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC),
		"2027-01-15T08:30:00Z": time.Date(2027, 1, 15, 8, 30, 0, 0, time.UTC),
		"not a date":           def, // invalid keeps the safe default
		"15/01/2027":           def,
	}
	for in, want := range cases {
		t.Setenv("AUTO_RELEASE_FROM", in)
		if got := AutoReleaseFrom(); !got.Equal(want) {
			t.Errorf("AUTO_RELEASE_FROM=%q: got %v, want %v", in, got, want)
		}
	}
}

func TestReleaseDue(t *testing.T) {
	completed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	contract := &models.Contract{CompletedAt: &completed}
	delay := 48 * time.Hour

	cases := []struct {
		name string
		now  time.Time
		want error
	}{
		{"right after completion", completed, ErrReleaseNotDue},
		{"47h59m after", completed.Add(delay - time.Minute), ErrReleaseNotDue},
		{"exactly 48h after", completed.Add(delay), nil},
		{"3 days after", completed.Add(72 * time.Hour), nil},
	}
	for _, c := range cases {
		if got := releaseDue(contract, c.now, delay); !errors.Is(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReleaseDueWithoutCompletedAtIsNeverDue(t *testing.T) {
	// CompletedAt is only set when both sides completed; without it nothing may be released.
	if err := releaseDue(&models.Contract{}, time.Now().Add(1000*time.Hour), 48*time.Hour); !errors.Is(err, ErrReleaseNotDue) {
		t.Fatalf("got %v, want ErrReleaseNotDue", err)
	}
}

func TestReminderDue(t *testing.T) {
	completed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	delay := 48 * time.Hour

	cases := []struct {
		name string
		now  time.Time
		lead time.Duration
		want bool
	}{
		{"24h reminder: just after completion", completed.Add(time.Minute), 24 * time.Hour, false},
		{"24h reminder: 23h59m after", completed.Add(24*time.Hour - time.Minute), 24 * time.Hour, false},
		{"24h reminder: exactly 24h after", completed.Add(24 * time.Hour), 24 * time.Hour, true},
		{"24h reminder: 40h after (still due until release)", completed.Add(40 * time.Hour), 24 * time.Hour, true},
		{"24h reminder: at release time", completed.Add(48 * time.Hour), 24 * time.Hour, false},
		{"6h reminder: 41h59m after", completed.Add(42*time.Hour - time.Minute), 6 * time.Hour, false},
		{"6h reminder: exactly 42h after", completed.Add(42 * time.Hour), 6 * time.Hour, true},
		{"6h reminder: after release", completed.Add(49 * time.Hour), 6 * time.Hour, false},
	}
	for _, c := range cases {
		if got := reminderDue(completed, c.now, delay, c.lead); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestReminderNeverDueWhenLeadIsNotShorterThanHold(t *testing.T) {
	completed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	// With a 10-minute test hold, a 24h reminder would fire the moment the job completes.
	if reminderDue(completed, completed.Add(time.Minute), 10*time.Minute, 24*time.Hour) {
		t.Fatal("a lead longer than the hold must never be due")
	}
	if reminderDue(completed, completed.Add(time.Minute), 10*time.Minute, 10*time.Minute) {
		t.Fatal("a lead equal to the hold must never be due")
	}
}

func TestReminderLeadFromEnv(t *testing.T) {
	t.Setenv("REMINDER_FIRST_HOURS", "")
	t.Setenv("REMINDER_FINAL_HOURS", "")
	if FirstReminderLead() != 24*time.Hour || FinalReminderLead() != 6*time.Hour {
		t.Fatalf("defaults wrong: %v / %v", FirstReminderLead(), FinalReminderLead())
	}
	t.Setenv("REMINDER_FIRST_HOURS", "0.1")
	t.Setenv("REMINDER_FINAL_HOURS", "bad")
	if FirstReminderLead() != 6*time.Minute {
		t.Errorf("first lead = %v, want 6m", FirstReminderLead())
	}
	if FinalReminderLead() != 6*time.Hour {
		t.Errorf("invalid value should fall back to 6h, got %v", FinalReminderLead())
	}
}
