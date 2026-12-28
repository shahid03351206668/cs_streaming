// Package cancellation lets a client or freelancer cancel an active contract. A cancellation made
// close to the proposed start time costs the canceller a strike and some fees; three active
// strikes suspend the account until an admin restores it.
package cancellation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"tasksy/internal/modules/audit"
	"time"

	"tasksy/internal/modules/notifications"
	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/models"
	"tasksy/pkg/logger"

	"github.com/shopspring/decimal"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrNotFound  = errors.New("contract not found")
	ErrNotParty  = errors.New("you are not a party to this contract")
	ErrNotActive = errors.New("only a contract that is in progress can be cancelled")
	ErrBadReason = errors.New("reason_code is not valid")
)

var reasonCodes = map[string]bool{
	"schedule_conflict":        true,
	"no_longer_needed":         true,
	"other_party_unresponsive": true,
	"emergency":                true,
	"other":                    true,
}

type Service struct {
	db       *gorm.DB
	payments *paymentsv3.Service
	notif    *notifications.Service
}

func NewService(db *gorm.DB, payments *paymentsv3.Service, notif *notifications.Service) *Service {
	return &Service{db: db, payments: payments, notif: notif}
}

type rules struct {
	enabled    bool
	window     time.Duration
	compensate decimal.Decimal // percent of the job amount
}

func (s *Service) loadRules() rules {
	r := rules{enabled: true, window: time.Hour}
	var st models.SystemSettings
	if err := s.db.First(&st, "id = ?", "system_settings").Error; err != nil {
		return r
	}
	r.enabled = st.CancellationRuleEnabled
	r.window = time.Duration(st.CancellationWindowHours * float64(time.Hour))
	r.compensate = decimal.NewFromFloat(st.CancellationCompensationPercent)
	return r
}

// plan is what a cancellation would do right now, without doing it.
type plan struct {
	role     string
	startsAt *time.Time
	late     bool
	hasMoney bool
	currency string
	refund   decimal.Decimal // returned to the client
	kept     decimal.Decimal // kept by the platform
	comp     decimal.Decimal // paid to the freelancer

	compPercent decimal.Decimal // the compensation setting in force, for the audit note

	jobStatus string // what the job post becomes: open (hire someone else) or cancelled
}

func (s *Service) buildPlan(contract *models.Contract, userID string, now time.Time) (*plan, error) {
	p := &plan{role: "client"}
	if userID == contract.FreelancerID {
		p.role = "freelancer"
	}

	var proposal models.Proposal
	if err := s.db.Select("id", "availability_date").First(&proposal, "id = ?", contract.ProposalID).Error; err == nil {
		p.startsAt = proposal.AvailabilityDate
	}

	r := s.loadRules()
	p.compPercent = r.compensate
	p.late = r.enabled && p.startsAt != nil && !now.Before(p.startsAt.Add(-r.window))
	p.jobStatus = jobStatusAfter(p.role, p.late)

	pay, err := s.payments.CancellationPayment(contract.ID)
	if err != nil {
		return nil, err
	}
	if pay == nil {
		return p, nil
	}
	p.hasMoney = true
	p.currency = pay.Currency

	p.refund, p.kept, p.comp = amounts(p.role, p.late, pay.Gross, pay.ClientFees, r.compensate)
	return p, nil
}

// amounts splits what the client paid when a contract is cancelled.
//   - not late: everything goes back to the client.
//   - late, freelancer cancels: the client gets the job amount back; the platform keeps the client's fees.
//   - late, client cancels: as above, minus compensation (a percent of the job amount) paid to the freelancer.
func amounts(role string, late bool, gross, clientFees, compensatePercent decimal.Decimal) (refund, kept, comp decimal.Decimal) {
	if !late {
		return gross, decimal.Zero, decimal.Zero
	}
	kept = clientFees
	refund = gross.Sub(clientFees)
	if role == "client" && compensatePercent.IsPositive() {
		comp = gross.Sub(clientFees).Mul(compensatePercent).Div(decimal.NewFromInt(100)).Round(2)
		if comp.GreaterThan(refund) {
			comp = refund
		}
		refund = refund.Sub(comp)
	}
	if refund.IsNegative() {
		refund = decimal.Zero
	}
	return refund, kept, comp
}

// jobStatusAfter says what happens to the job post when its contract is cancelled. A freelancer
// walking away always reopens the job so the client can hire someone else. A client cancelling in
// time also reopens it; a client cancelling late closes the job for good.
func jobStatusAfter(role string, late bool) string {
	if role == "client" && late {
		return models.JobStatusCancelled
	}
	return models.JobStatusOpen
}

// inProgress reports whether a contract is still running. New contracts are created as "pending" and
// stay that way until they finish (only a reopened dispute sets "active"), so both count as in progress.
func inProgress(status string) bool {
	return status == models.ContractStatusPending || status == models.ContractStatusActive
}

// normalizeReason treats a missing reason as "other"; a value that is given must still be one of the known codes.
func normalizeReason(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return "other"
	}
	return code
}

func (s *Service) activeStrikes(userID string) (int, error) {
	var n int64
	err := s.db.Model(&models.UserStrike{}).Where("user_id = ? AND cleared_at IS NULL", userID).Count(&n).Error
	return int(n), err
}

func (s *Service) loadContract(db *gorm.DB, id, userID string) (*models.Contract, error) {
	var contract models.Contract
	if err := db.First(&contract, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if userID != contract.ClientID && userID != contract.FreelancerID {
		return nil, ErrNotParty
	}
	return &contract, nil
}

type Preview struct {
	CanCancel                bool       `json:"can_cancel"`
	BlockedReason            *string    `json:"blocked_reason"`
	StartsAt                 *time.Time `json:"starts_at"`
	WillGetStrike            bool       `json:"will_get_strike"`
	StrikesUsed              int        `json:"strikes_used"`
	StrikesMax               int        `json:"strikes_max"`
	WillBeSuspended          bool       `json:"will_be_suspended"`
	RefundAmount             float64    `json:"refund_amount"`
	Currency                 string     `json:"currency"`
	KeptAmount               float64    `json:"kept_amount"`
	CompensationToOtherParty float64    `json:"compensation_to_other_party"`
	// JobStatusAfter is what happens to the job: "open" (it reopens for new proposals) or "cancelled".
	JobStatusAfter string `json:"job_status_after"`
}

func (s *Service) Preview(contractID, userID string) (*Preview, error) {
	contract, err := s.loadContract(s.db, contractID, userID)
	if err != nil {
		return nil, err
	}
	used, err := s.activeStrikes(userID)
	if err != nil {
		return nil, err
	}
	out := &Preview{StrikesUsed: used, StrikesMax: models.MaxStrikes}

	if !inProgress(contract.Status) {
		reason := ErrNotActive.Error()
		out.BlockedReason = &reason
		return out, nil
	}
	p, err := s.buildPlan(contract, userID, time.Now())
	if err != nil {
		return nil, err
	}
	out.CanCancel = true
	out.StartsAt = p.startsAt
	out.WillGetStrike = p.late
	out.WillBeSuspended = p.late && used+1 >= models.MaxStrikes
	out.RefundAmount = toFloat(p.refund)
	out.Currency = p.currency
	out.KeptAmount = toFloat(p.kept)
	out.CompensationToOtherParty = toFloat(p.comp)
	out.JobStatusAfter = p.jobStatus
	return out, nil
}

type Refund struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

type Result struct {
	Message        string  `json:"message"`
	ContractStatus string  `json:"contract_status"`
	StrikeGiven    bool    `json:"strike_given"`
	StrikesUsed    int     `json:"strikes_used"`
	StrikesMax     int     `json:"strikes_max"`
	Suspended      bool    `json:"suspended"`
	JobStatus      string  `json:"job_status"`
	Refund         *Refund `json:"refund,omitempty"`
}

func (s *Service) Cancel(contractID string, user models.User, reasonCode, reasonText string) (*Result, error) {
	reasonCode = normalizeReason(reasonCode)
	if !reasonCodes[reasonCode] {
		return nil, ErrBadReason
	}
	reasonText = strings.TrimSpace(reasonText)
	if len(reasonText) > 1000 {
		reasonText = reasonText[:1000]
	}

	tx := s.db.Begin()
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	// Locking the contract row stops a double tap or a simultaneous "complete" from racing the cancel.
	var contract models.Contract
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&contract, "id = ?", contractID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if user.ID != contract.ClientID && user.ID != contract.FreelancerID {
		return nil, ErrNotParty
	}
	if !inProgress(contract.Status) {
		return nil, ErrNotActive
	}

	now := time.Now()
	p, err := s.buildPlan(&contract, user.ID, now)
	if err != nil {
		return nil, err
	}

	note := fmt.Sprintf("Contract cancelled by the %s (%s)", p.role, reasonCode)
	compStatus, err := s.payments.SettleCancellation(contract.ID, note, p.refund, p.comp)
	if err != nil {
		return nil, err
	}

	if err := tx.Model(&models.Contract{}).Where("id = ?", contract.ID).
		Update("status", models.ContractStatusCancelled).Error; err != nil {
		return nil, s.moneyMovedErr(contract.ID, err)
	}
	if err := tx.Model(&models.JobPost{}).Where("id = ?", contract.JobPostID).
		Update("status", p.jobStatus).Error; err != nil {
		return nil, s.moneyMovedErr(contract.ID, err)
	}
	// The accepted proposal ends with the contract, so it can't be mistaken for the new hire.
	proposalStatus := models.ProposalStatusRejected
	if p.role == "freelancer" {
		proposalStatus = models.ProposalStatusWithdrawn
	}
	if err := tx.Model(&models.Proposal{}).Where("id = ?", contract.ProposalID).
		Update("status", proposalStatus).Error; err != nil {
		return nil, s.moneyMovedErr(contract.ID, err)
	}

	record := models.ContractCancellation{
		ContractID:         contract.ID,
		CancelledByID:      user.ID,
		Role:               p.role,
		ReasonCode:         reasonCode,
		ReasonText:         reasonText,
		StartsAt:           p.startsAt,
		Late:               p.late,
		StrikeGiven:        p.late,
		RefundAmount:       p.refund,
		KeptAmount:         p.kept,
		CompensationAmount: p.comp,
		CompensationStatus: compStatus,
		Currency:           p.currency,
	}
	if err := tx.Create(&record).Error; err != nil {
		return nil, s.moneyMovedErr(contract.ID, err)
	}

	used := 0
	suspended := false
	if p.late {
		strike := models.UserStrike{
			UserID: user.ID, ContractID: contract.ID, Role: p.role,
			ReasonCode: reasonCode, ReasonText: reasonText,
		}
		if err := tx.Create(&strike).Error; err != nil {
			return nil, s.moneyMovedErr(contract.ID, err)
		}
	}
	var n int64
	if err := tx.Model(&models.UserStrike{}).Where("user_id = ? AND cleared_at IS NULL", user.ID).Count(&n).Error; err != nil {
		return nil, s.moneyMovedErr(contract.ID, err)
	}
	used = int(n)
	if p.late && used >= models.MaxStrikes {
		suspended = true
		if err := tx.Model(&models.User{}).Where("id = ?", user.ID).
			Updates(map[string]any{"suspended": true, "suspended_at": now}).Error; err != nil {
			return nil, s.moneyMovedErr(contract.ID, err)
		}
	}

	if err := tx.Commit().Error; err != nil {
		return nil, s.moneyMovedErr(contract.ID, err)
	}
	committed = true

	s.auditCancel(&contract, p, user.ID, reasonCode, reasonText, used, suspended, compStatus)
	s.notifyAfter(&contract, p, user.ID, used, suspended, compStatus)

	res := &Result{
		Message:        "Contract cancelled",
		ContractStatus: models.ContractStatusCancelled,
		StrikeGiven:    p.late,
		StrikesUsed:    used,
		StrikesMax:     models.MaxStrikes,
		Suspended:      suspended,
		JobStatus:      p.jobStatus,
	}
	if p.role == "client" && p.hasMoney {
		res.Refund = &Refund{Amount: toFloat(p.refund), Currency: p.currency}
	}
	return res, nil
}

func (s *Service) auditCancel(contract *models.Contract, p *plan, userID, reasonCode, reasonText string, used int, suspended bool, compStatus string) {
	cur := func(d decimal.Decimal) string {
		if strings.EqualFold(p.currency, "gbp") || p.currency == "" {
			return "£" + d.StringFixed(2)
		}
		return strings.ToUpper(p.currency) + " " + d.StringFixed(2)
	}
	reason := strings.ReplaceAll(reasonCode, "_", " ")
	detail := "Reason: " + strings.ToUpper(reason[:1]) + reason[1:] + "."
	if p.late {
		detail += " Cancelled late, so the canceller received a strike."
	} else {
		detail += " Cancelled in time, so no strike."
	}
	if p.jobStatus == models.JobStatusOpen {
		detail += " The job was reopened for new proposals."
	} else {
		detail += " The job was closed."
	}
	if p.hasMoney {
		detail += " Client refunded " + cur(p.refund) + "."
		if p.kept.IsPositive() {
			detail += " Platform kept " + cur(p.kept) + " in fees."
		}
		switch {
		case p.comp.IsPositive():
			detail += " Freelancer compensation " + cur(p.comp) + " (" + compStatus + ")."
		case p.late && p.role == "client":
			detail += " No freelancer compensation, because the compensation setting is " + p.compPercent.String() + "%."
		}
	}
	refund := p.refund
	audit.Record(s.db, audit.Event{
		Type: "contract.cancelled", ActorID: userID, ContractID: contract.ID, Amount: &refund, Currency: p.currency,
		Detail: detail,
		Meta: map[string]any{
			"reason_code": reasonCode, "reason_text": reasonText, "late": p.late, "starts_at": p.startsAt,
			"refund": p.refund.StringFixed(2), "platform_kept": p.kept.StringFixed(2),
			"freelancer_compensation": p.comp.StringFixed(2), "compensation_status": compStatus, "job_status_after": p.jobStatus,
		},
	})
	if p.late {
		audit.Record(s.db, audit.Event{
			Type: "strike.issued", ActorID: userID, ContractID: contract.ID,
			Detail: fmt.Sprintf("Strike %d of %d.", used, models.MaxStrikes),
		})
	}
	if suspended {
		audit.Record(s.db, audit.Event{Type: "account.suspended", ActorID: userID, ContractID: contract.ID,
			Detail: "Account suspended: the user cannot log in until an admin restores it."})
	}
}

// moneyMovedErr is used when Stripe has already been settled but saving the result failed.
func (s *Service) moneyMovedErr(contractID string, err error) error {
	logger.Log.Error("cancellation: money moved but the contract could not be updated",
		zap.String("contract_id", contractID), zap.Error(err))
	return fmt.Errorf("the payment was settled but the cancellation could not be saved; please contact support: %w", err)
}

func (s *Service) notifyAfter(contract *models.Contract, p *plan, cancellerID string, used int, suspended bool, compStatus string) {
	if s.notif == nil {
		return
	}
	other := contract.FreelancerID
	if cancellerID == contract.FreelancerID {
		other = contract.ClientID
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		comp := ""
		if p.comp.IsPositive() && compStatus == models.CompensationPaid {
			comp = "£" + p.comp.StringFixed(2)
		}
		_ = s.notif.NotifyContractCancelled(ctx, other, contract.Title, p.role, contract.ID, contract.JobPostID, comp, p.role == "freelancer" && p.jobStatus == models.JobStatusOpen)
		if p.late {
			_ = s.notif.NotifyStrikeReceived(ctx, cancellerID, contract.Title, contract.ID, used, models.MaxStrikes, suspended)
		}
	}()
}

func toFloat(d decimal.Decimal) float64 { return d.InexactFloat64() }
