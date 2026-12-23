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
