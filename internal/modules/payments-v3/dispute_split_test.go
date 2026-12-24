package paymentsv3

import (
	"testing"

	"github.com/shopspring/decimal"
)

func TestSplitAmounts(t *testing.T) {
	d := decimal.RequireFromString
	cases := []struct{ pool, pct, client, freelancer string }{
		{"17.00", "50", "8.50", "8.50"},
		{"17.00", "30", "5.10", "11.90"},
		{"10.00", "33.33", "3.33", "6.67"},
		{"0.01", "50", "0.00", "0.01"},
		{"17.00", "0", "0.00", "17.00"},
		{"17.00", "100", "17.00", "0.00"},
	}
	for _, c := range cases {
		cl, fl := SplitAmounts(d(c.pool), d(c.pct))
		if !cl.Equal(d(c.client)) || !fl.Equal(d(c.freelancer)) {
			t.Errorf("pool %s at %s%%: got client %s freelancer %s, want %s / %s", c.pool, c.pct, cl, fl, c.client, c.freelancer)
		}
		if !cl.Add(fl).Equal(d(c.pool)) {
			t.Errorf("shares do not add up to the pool for %s at %s%%", c.pool, c.pct)
		}
	}
}
