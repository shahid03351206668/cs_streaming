package audit

import (
	"strings"
	"testing"

	"tasksy/models"

	"github.com/shopspring/decimal"
)

func TestCategory(t *testing.T) {
	cases := map[string]string{
		"dispute.raised": "dispute", "payment.refunded": "payment", "payout.paid": "payout",
		"contract.cancelled": "contract", "strike.issued": "account", "account.restored": "account",
		"settings.updated": "admin", "user.updated": "admin", "weird": "other",
	}
	for in, want := range cases {
		if got := category(in); got != want {
			t.Errorf("category(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDescribe(t *testing.T) {
	amt := decimal.RequireFromString("18")
	base := models.AuditEvent{
		ActorName: "Amelia Rose", ActorRole: "client", AgainstName: "Walter Green", AgainstRole: "freelancer",
		ClientName: "Amelia Rose", FreelancerName: "Walter Green", ContractTitle: "Logo design",
		Amount: &amt, Currency: "gbp",
	}
	cases := []struct {
		eventType, detail string
		contains          []string
	}{
		{"dispute.raised", "Poor quality work", []string{"Amelia Rose (client)", "against Walter Green (freelancer)", "'Logo design'", "Reason: Poor quality work."}},
		{"dispute.comment_added", "image", []string{"added an image comment", "'Logo design'"}},
		{"payment.received", "", []string{"Amelia Rose (client) paid £18.00", "held in escrow"}},
		{"payment.released", "Released automatically.", []string{"£18.00 was paid out to Walter Green (freelancer)", "Released automatically."}},
		{"payment.refunded", "", []string{"£18.00 was refunded to Amelia Rose (client)"}},
		{"contract.cancelled", "Reason: emergency.", []string{"cancelled 'Logo design'", "Reason: emergency."}},
	}
	for _, c := range cases {
		r := base
		r.EventType, r.Detail = c.eventType, c.detail
		got := describe(r)
		for _, want := range c.contains {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q does not contain %q", c.eventType, got, want)
			}
		}
	}
}

func TestMoney(t *testing.T) {
	d := decimal.RequireFromString("5")
	if got := money(&d, "gbp"); got != "£5.00" {
		t.Errorf("gbp = %q", got)
	}
	if got := money(&d, "usd"); got != "USD 5.00" {
		t.Errorf("usd = %q", got)
	}
	if money(nil, "gbp") != "" {
		t.Error("nil amount should be empty")
	}
}
