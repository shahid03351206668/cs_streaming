package models

import (
	"time"

	"github.com/shopspring/decimal"
)

// MaxStrikes is how many active strikes suspend a user.
const MaxStrikes = 3

// UserStrike records one strike given for a late cancellation. Strikes are never
// deleted: an admin restoring the account sets ClearedAt so the history stays.
type UserStrike struct {
	BaseModel
	UserID      string     `gorm:"index;not null" json:"user_id"`
	ContractID  string     `gorm:"index;not null" json:"contract_id"`
	Contract    Contract   `gorm:"foreignKey:ContractID" json:"contract,omitempty"`
	Role        string     `gorm:"type:varchar(20)" json:"role"`
	ReasonCode  string     `gorm:"type:varchar(40)" json:"reason_code"`
	ReasonText  string     `gorm:"type:text" json:"reason_text"`
	ClearedAt   *time.Time `gorm:"index" json:"cleared_at"`
	ClearedByID string     `gorm:"type:varchar(64)" json:"cleared_by_id,omitempty"`
}

func (UserStrike) TableName() string { return "user_strikes" }

const (
	CompensationNone   = "none"
	CompensationPaid   = "paid"
	CompensationUnpaid = "unpaid"
)

// ContractCancellation is the audit record of a cancellation made through the cancel API.
type ContractCancellation struct {
	BaseModel
	ContractID         string          `gorm:"uniqueIndex;not null" json:"contract_id"`
	CancelledByID      string          `gorm:"index;not null" json:"cancelled_by_id"`
	Role               string          `gorm:"type:varchar(20)" json:"role"`
	ReasonCode         string          `gorm:"type:varchar(40)" json:"reason_code"`
	ReasonText         string          `gorm:"type:text" json:"reason_text"`
	StartsAt           *time.Time      `json:"starts_at"`
	Late               bool            `json:"late"`
	StrikeGiven        bool            `json:"strike_given"`
	RefundAmount       decimal.Decimal `gorm:"default:0" json:"refund_amount"`
	KeptAmount         decimal.Decimal `gorm:"default:0" json:"kept_amount"`
	CompensationAmount decimal.Decimal `gorm:"default:0" json:"compensation_amount"`
	// none | paid | unpaid (freelancer had no Stripe account; an admin must handle it)
	CompensationStatus string `gorm:"type:varchar(20);default:none" json:"compensation_status"`
	Currency           string `gorm:"type:varchar(10)" json:"currency"`
}

func (ContractCancellation) TableName() string { return "contract_cancellations" }
