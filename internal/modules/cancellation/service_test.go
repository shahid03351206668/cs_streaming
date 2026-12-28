package cancellation

import (
	"testing"

	"tasksy/models"

	"github.com/shopspring/decimal"
)

func TestReasonCodes(t *testing.T) {
	for _, ok := range []string{"schedule_conflict", "no_longer_needed", "other_party_unresponsive", "emergency", "other"} {
		if !reasonCodes[ok] {
			t.Errorf("%s should be allowed", ok)
		}
	}
	if reasonCodes["bogus"] || reasonCodes[""] {
		t.Error("unknown reason codes must be rejected")
	}
}

func TestAmounts(t *testing.T) {
	d := decimal.RequireFromString
	gross, fees := d("23.00"), d("3.00") // £20.00 job + £3.00 fees
	cases := []struct {
		name         string
		role         string
		late         bool
		pct          string
		refund, kept string
		comp         string
	}{
		{"early cancel by client: full refund", "client", false, "10", "23.00", "0", "0"},
		{"early cancel by freelancer: full refund", "freelancer", false, "10", "23.00", "0", "0"},
		{"late freelancer: job amount back, fees kept", "freelancer", true, "10", "20.00", "3.00", "0"},
		{"late client with 10% compensation", "client", true, "10", "18.00", "3.00", "2.00"},
		{"late client with 0% compensation", "client", true, "0", "20.00", "3.00", "0"},
		{"late client with 100% compensation", "client", true, "100", "0", "3.00", "20.00"},
	}
	for _, c := range cases {
		refund, kept, comp := amounts(c.role, c.late, gross, fees, d(c.pct))
		if !refund.Equal(d(c.refund)) || !kept.Equal(d(c.kept)) || !comp.Equal(d(c.comp)) {
			t.Errorf("%s: got refund %s kept %s comp %s, want %s / %s / %s", c.name, refund, kept, comp, c.refund, c.kept, c.comp)
		}
		if !refund.Add(kept).Add(comp).Equal(gross) && c.late {
			t.Errorf("%s: shares do not add up to what was paid", c.name)
		}
	}
}

func TestNormalizeReason(t *testing.T) {
	if normalizeReason("") != "other" || normalizeReason("   ") != "other" {
		t.Error("a missing reason should become other")
	}
	if normalizeReason("emergency") != "emergency" {
		t.Error("a given reason must be kept")
	}
	if reasonCodes[normalizeReason("emergancy")] {
		t.Error("a mistyped reason must still be rejected")
	}
}

func TestInProgress(t *testing.T) {
	for _, ok := range []string{models.ContractStatusPending, models.ContractStatusActive} {
		if !inProgress(ok) {
			t.Errorf("%s should be cancellable", ok)
		}
	}
	for _, no := range []string{models.ContractStatusCompleted, models.ContractStatusCancelled, models.ContractStatusDisputed, models.ContractStatusTerminated} {
		if inProgress(no) {
			t.Errorf("%s must not be cancellable", no)
		}
	}
}

func TestJobStatusAfter(t *testing.T) {
	cases := []struct {
		role string
		late bool
		want string
	}{
		{"client", true, models.JobStatusCancelled},
		{"client", false, models.JobStatusOpen},
		{"freelancer", true, models.JobStatusOpen},
		{"freelancer", false, models.JobStatusOpen},
	}
	for _, c := range cases {
		if got := jobStatusAfter(c.role, c.late); got != c.want {
			t.Errorf("%s late=%v: job becomes %q, want %q", c.role, c.late, got, c.want)
		}
	}
}
