package models

import (
	"time"

	"github.com/shopspring/decimal"
)

// AuditEvent is one time-stamped, permanent record of something that happened: a dispute raised,
// evidence added, a decision, a payment, a refund, a payout. Names, roles and statuses are copied in
// at the time of the event, so the record stays readable even if a user or contract changes or is
// deleted later. Rows are append-only: a database trigger refuses updates and deletes.
type AuditEvent struct {
	ID        string    `gorm:"type:varchar(64);primaryKey" json:"id"`
	CreatedAt time.Time `gorm:"index;not null" json:"created_at"`

	EventType string `gorm:"type:varchar(60);index" json:"event_type"`
	Category  string `gorm:"type:varchar(30);index" json:"category"`
	Summary   string `gorm:"type:text" json:"summary"`
	Detail    string `gorm:"type:text" json:"detail"`

	// Who did it (a user, an admin, "system" for automatic jobs, "stripe" for webhooks).
	ActorID   string `gorm:"type:varchar(64);index" json:"actor_id"`
	ActorName string `gorm:"type:varchar(200)" json:"actor_name"`
	ActorRole string `gorm:"type:varchar(20)" json:"actor_role"`

	// The other side of it, when there is one (for example the party a dispute was raised against).
	AgainstID   string `gorm:"type:varchar(64);index" json:"against_id"`
	AgainstName string `gorm:"type:varchar(200)" json:"against_name"`
	AgainstRole string `gorm:"type:varchar(20)" json:"against_role"`

	ClientID       string `gorm:"type:varchar(64);index" json:"client_id"`
	ClientName     string `gorm:"type:varchar(200)" json:"client_name"`
	FreelancerID   string `gorm:"type:varchar(64);index" json:"freelancer_id"`
	FreelancerName string `gorm:"type:varchar(200)" json:"freelancer_name"`

	ContractID     string `gorm:"type:varchar(64);index" json:"contract_id"`
	ContractTitle  string `gorm:"type:varchar(300)" json:"contract_title"`
	ContractStatus string `gorm:"type:varchar(30)" json:"contract_status"`

	DisputeID     string `gorm:"type:varchar(64);index" json:"dispute_id"`
	DisputeStatus string `gorm:"type:varchar(30)" json:"dispute_status"`

	PaymentID     string           `gorm:"type:varchar(64);index" json:"payment_id"`
	StripeRef     string           `gorm:"type:varchar(120);index" json:"stripe_ref"`
	Amount        *decimal.Decimal `json:"amount"`        // the amount this event moved
	PaymentTotal  *decimal.Decimal `json:"payment_total"` // what the client paid in total for the contract
	Currency      string           `gorm:"type:varchar(10)" json:"currency"`
	PaymentStatus string           `gorm:"type:varchar(30)" json:"payment_status"`
	EscrowStatus  string           `gorm:"type:varchar(30)" json:"escrow_status"`

	Meta string `gorm:"type:text" json:"meta"` // extra details as JSON
}

func (AuditEvent) TableName() string { return "audit_events" }
