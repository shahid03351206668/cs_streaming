// Package audit keeps the permanent, readable record of everything that matters for disputes and
// money: who did what to whom, on which contract, for how much, and what state it was in.
package audit

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"tasksy/models"
	"tasksy/pkg/logger"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// Actors that are not a person.
const (
	ActorSystem = "system" // automatic jobs, such as the 48-hour release
	ActorStripe = "stripe" // events reported by Stripe webhooks
)

// Event is what a caller supplies. Everything it leaves empty is filled in from the database.
type Event struct {
	Type       string
	ActorID    string // a user ID; leave empty for system or Stripe
	ActorRole  string // client | freelancer | admin | system | stripe; worked out from the contract when empty
	AgainstID  string // the other party; worked out from the contract for dispute and cancel events
	ContractID string
	DisputeID  string
	// DisputeStatus is read from the dispute when empty.
	DisputeStatus string
	PaymentID     string
	StripeRef     string
	Amount        *decimal.Decimal
	Currency      string
	Detail        string
	Meta          map[string]any
}

var categoryOf = map[string]string{
	"dispute":  "dispute",
	"payment":  "payment",
	"payout":   "payout",
	"contract": "contract",
	"strike":   "account",
	"account":  "account",
	"settings": "admin",
	"user":     "admin",
}

// Record saves one event. It never fails the caller: a problem is logged and the action goes on.
func Record(db *gorm.DB, e Event) {
	if db == nil || e.Type == "" {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Log.Error("audit: panic while recording", zap.String("type", e.Type), zap.Any("panic", r))
		}
	}()

	row := build(db, e)
	if err := db.Create(&row).Error; err != nil {
		logger.Log.Error("audit: could not save event", zap.String("type", e.Type), zap.Error(err))
	}
}

func build(db *gorm.DB, e Event) models.AuditEvent {
	row := models.AuditEvent{
		ID:         uuid.NewString(),
		CreatedAt:  time.Now().UTC(),
		EventType:  e.Type,
		Category:   category(e.Type),
		Detail:     e.Detail,
		ActorID:    e.ActorID,
		ActorRole:  e.ActorRole,
		AgainstID:  e.AgainstID,
		ContractID: e.ContractID,
		DisputeID:  e.DisputeID,
		PaymentID:  e.PaymentID,
		StripeRef:  e.StripeRef,
		Amount:     e.Amount,
		Currency:   e.Currency,
	}
	if len(e.Meta) > 0 {
		if b, err := json.Marshal(e.Meta); err == nil {
			row.Meta = string(b)
		}
	}

	// The dispute, when only its ID is known, tells us the contract.
	if row.DisputeID != "" {
		var d models.Dispute
		if err := db.Select("id", "contract_id", "status").First(&d, "id = ?", row.DisputeID).Error; err == nil {
			if row.ContractID == "" {
				row.ContractID = d.ContractID
			}
			row.DisputeStatus = d.Status
		}
	}
	if e.DisputeStatus != "" {
		row.DisputeStatus = e.DisputeStatus
	}

	if row.ContractID != "" {
		var c models.Contract
		if err := db.Select("id", "title", "status", "client_id", "freelancer_id").First(&c, "id = ?", row.ContractID).Error; err == nil {
			row.ContractTitle, row.ContractStatus = strings.TrimSpace(c.Title), c.Status
			row.ClientID, row.FreelancerID = c.ClientID, c.FreelancerID
		}
		var p models.PaymentTransactionV3
		if err := db.Where("contract_id = ?", row.ContractID).Order("created_at DESC").First(&p).Error; err == nil {
			row.PaymentStatus = p.Status
			gross := p.GrossAmount
			row.PaymentTotal = &gross
			if row.PaymentID == "" {
				row.PaymentID = p.ID
			}
			if row.Currency == "" {
				row.Currency = p.Currency
			}
			var esc models.EscrowTransactionV3
			if err := db.Select("status").Where("payment_transaction_id = ?", p.ID).First(&esc).Error; err == nil {
				row.EscrowStatus = esc.Status
			}
		}
	}

	names := userNames(db, row.ActorID, row.AgainstID, row.ClientID, row.FreelancerID)
	row.ClientName, row.FreelancerName = names[row.ClientID], names[row.FreelancerID]

	if row.ActorRole == "" {
		switch {
		case row.ActorID == "":
		case row.ActorID == row.ClientID:
			row.ActorRole = "client"
		case row.ActorID == row.FreelancerID:
			row.ActorRole = "freelancer"
		default:
			row.ActorRole = "admin"
		}
	}
	// A party acting on a contract acts "against" the other party.
	if row.AgainstID == "" && (row.ActorRole == "client" || row.ActorRole == "freelancer") &&
		(row.Category == "dispute" || row.Category == "contract" || row.Category == "account") {
		if row.ActorRole == "client" {
			row.AgainstID = row.FreelancerID
		} else {
			row.AgainstID = row.ClientID
		}
	}
	if row.AgainstID != "" {
		row.AgainstName = names[row.AgainstID]
		switch row.AgainstID {
		case row.ClientID:
			row.AgainstRole = "client"
		case row.FreelancerID:
			row.AgainstRole = "freelancer"
		}
	}
	switch row.ActorRole {
	case ActorSystem:
		row.ActorName = "Tasksy (automatic)"
	case ActorStripe:
		row.ActorName = "Stripe"
	default:
		row.ActorName = names[row.ActorID]
	}

	row.Summary = describe(row)
	return row
}

func category(eventType string) string {
	prefix := eventType
	if i := strings.Index(eventType, "."); i > 0 {
		prefix = eventType[:i]
	}
	if c, ok := categoryOf[prefix]; ok {
		return c
	}
	return "other"
}

func userNames(db *gorm.DB, ids ...string) map[string]string {
	out := map[string]string{}
	var want []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			want = append(want, id)
		}
	}
	if len(want) == 0 {
		return out
	}
	var users []models.User
	if err := db.Select("id", "first_name", "last_name", "email").Where("id IN ?", want).Find(&users).Error; err != nil {
		return out
	}
	for _, u := range users {
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name == "" {
			name = u.Email
		}
		out[u.ID] = name
	}
	return out
}

func money(d *decimal.Decimal, currency string) string {
	if d == nil {
		return ""
	}
	sym := strings.ToUpper(currency) + " "
	if strings.EqualFold(currency, "gbp") || currency == "" {
		sym = "£"
	}
	return sym + d.StringFixed(2)
}

func who(name, role string) string {
	if name == "" {
		name = "Unknown user"
	}
	if role == "" || role == ActorSystem || role == ActorStripe {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, role)
}

func title(r models.AuditEvent) string {
	if r.ContractTitle == "" {
		return "a contract"
	}
	return "'" + r.ContractTitle + "'"
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s != "" && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// describe writes the one-line plain-English account of the event that the Logs page shows first.
func describe(r models.AuditEvent) string {
	actor := who(r.ActorName, r.ActorRole)
	against := who(r.AgainstName, r.AgainstRole)
	amt := money(r.Amount, r.Currency)
	detail := strings.TrimSpace(r.Detail)
	var out string

	switch r.EventType {
	case "dispute.raised":
		out = fmt.Sprintf("%s raised a dispute against %s on %s.", actor, against, title(r))
		if detail != "" {
			out += " Reason: " + sentence(detail)
		}
	case "dispute.comment_added":
		out = fmt.Sprintf("%s added %s comment to the dispute on %s.", actor, article(orElse(detail, "text")), title(r))
	case "dispute.comment_deleted":
		out = fmt.Sprintf("%s deleted %s comment from the dispute on %s.", actor, article(orElse(detail, "text")), title(r))
	case "dispute.resolved":
		out = fmt.Sprintf("%s decided the dispute on %s.", actor, title(r))
		if detail != "" {
			out += " Decision: " + sentence(detail)
		}
	case "payment.received":
		out = fmt.Sprintf("%s paid %s for %s. The money is held in escrow.", who(r.ClientName, "client"), amt, title(r))
	case "payment.released":
		out = fmt.Sprintf("%s was paid out to %s for %s.", amt, who(r.FreelancerName, "freelancer"), title(r))
		if detail != "" {
			out += " " + sentence(detail)
		}
	case "payment.refunded":
		out = fmt.Sprintf("%s was refunded to %s for %s.", amt, who(r.ClientName, "client"), title(r))
		if detail != "" {
			out += " " + sentence(detail)
		}
	case "payment.chargeback_opened":
		out = fmt.Sprintf("The client's bank opened a chargeback on the payment for %s (%s).", title(r), amt)
	case "payment.chargeback_closed":
		out = fmt.Sprintf("The chargeback on the payment for %s was closed. %s", title(r), sentence(detail))
	case "payout.requested":
		out = fmt.Sprintf("%s withdrew %s to their bank account.", actor, amt)
	case "payout.paid":
		out = fmt.Sprintf("Stripe paid out %s to %s's bank account.", amt, orElse(r.AgainstName, "the user"))
	case "payout.failed":
		out = fmt.Sprintf("A payout of %s to %s failed. %s", amt, orElse(r.AgainstName, "the user"), sentence(detail))
	case "contract.created":
		out = fmt.Sprintf("A contract was created for %s between %s (client) and %s (freelancer).", title(r), orElse(r.ClientName, "the client"), orElse(r.FreelancerName, "the freelancer"))
	case "contract.completion_confirmed":
		out = fmt.Sprintf("%s confirmed that %s is complete.", actor, title(r))
	case "contract.completed":
		out = fmt.Sprintf("Both parties confirmed that %s is complete. The payment will be released after the hold period.", title(r))
	case "contract.cancelled":
		out = fmt.Sprintf("%s cancelled %s.", actor, title(r))
		if detail != "" {
			out += " " + sentence(detail)
		}
	case "strike.issued":
		out = fmt.Sprintf("%s received a strike for cancelling %s too close to the start time. %s", actor, title(r), sentence(detail))
	case "account.suspended":
		out = fmt.Sprintf("%s was suspended after reaching the maximum number of strikes.", actor)
	case "account.restored":
		out = fmt.Sprintf("%s restored the account of %s. Strikes were reset.", actor, orElse(r.AgainstName, "a user"))
	case "settings.updated":
		out = fmt.Sprintf("%s changed the system settings. %s", actor, sentence(detail))
	case "user.updated":
		out = fmt.Sprintf("%s changed the account of %s. %s", actor, orElse(r.AgainstName, "a user"), sentence(detail))
	default:
		out = sentence(orElse(detail, r.EventType))
	}
	return strings.TrimSpace(out)
}

func article(kind string) string {
	if strings.ContainsAny(kind[:1], "aeiou") {
		return "an " + kind
	}
	return "a " + kind
}

func orElse(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
