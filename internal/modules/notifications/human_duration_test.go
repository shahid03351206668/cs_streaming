package notifications

import (
	"testing"
	"time"
)

func TestHumanDuration(t *testing.T) {
	cases := map[time.Duration]string{
		48 * time.Hour:                 "48 hours",
		24 * time.Hour:                 "24 hours",
		6 * time.Hour:                  "6 hours",
		time.Hour:                      "1 hour",
		23*time.Hour + 58*time.Minute: "24 hours",
		10 * time.Minute:               "10 minutes",
		time.Minute:                    "1 minute",
		10 * time.Second:               "1 minute",
	}
	for in, want := range cases {
		if got := HumanDuration(in); got != want {
			t.Errorf("HumanDuration(%v) = %q, want %q", in, got, want)
		}
	}
}
