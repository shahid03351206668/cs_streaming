package paymentsv3

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"tasksy/internal/modules/audit"
	"time"

	"tasksy/models"

	"github.com/stripe/stripe-go/v84"
	"github.com/stripe/stripe-go/v84/transfer"
	"gorm.io/gorm"
)

const (
	escrowHeld      = "held"
	escrowReleasing = "releasing"
	escrowReleased  = "released"
	escrowRefunded  = "refunded"
	// Frozen while the client's bank disputes the card payment (a chargeback).
	escrowChargeback = "chargeback"
)

var (
	ErrContractNotCompleted = errors.New("both parties must mark the contract complete before payment is released")
	ErrContractDisputed     = errors.New("contract has an open dispute; payment is on hold until it is resolved")
	ErrContractClosed       = errors.New("payment cannot be released for a cancelled or terminated contract")
	ErrNothingToRelease     = errors.New("no held payment to release for this contract")
	ErrNotContractParty     = errors.New("you are not a party to this contract")
	// Auto-release never touches a contract that has had a dispute; those payments are settled by hand.
	ErrDisputeManualOnly = errors.New("this contract had a dispute; its payment is settled manually and is not released automatically")
	ErrReleaseNotDue     = errors.New("payment is held until the release period after completion has passed")
)

const defaultReleaseDelay = 48 * time.Hour

// Contracts completed before this moment are never picked up by the automatic release job.
// Older held payments are left for an admin to release by hand.
var defaultAutoReleaseFrom = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

// AutoReleaseFrom is the earliest completion time the automatic job will act on.
// AUTO_RELEASE_FROM overrides it (RFC 3339, or just YYYY-MM-DD, taken as UTC); an invalid value keeps the default.
func AutoReleaseFrom() time.Time {
	v := strings.TrimSpace(os.Getenv("AUTO_RELEASE_FROM"))
	if v == "" {
		return defaultAutoReleaseFrom
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t
		}
	}
	return defaultAutoReleaseFrom
}

// ReleaseDelay is how long funds stay in escrow after both sides complete.
// RELEASE_DELAY_HOURS overrides the 48h default (fractions allowed, e.g. 0.02 for testing).
func ReleaseDelay() time.Duration {
	if v := strings.TrimSpace(os.Getenv("RELEASE_DELAY_HOURS")); v != "" {
		if h, err := strconv.ParseFloat(v, 64); err == nil && h >= 0 {
			return time.Duration(h * float64(time.Hour))
		}
	}
	return defaultReleaseDelay
}

// reminderLead reads "hours before release" from an environment variable, falling back to def.
func reminderLead(envKey string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
		if h, err := strconv.ParseFloat(v, 64); err == nil && h > 0 {
			return time.Duration(h * float64(time.Hour))
		}
	}
	return def
}

// FirstReminderLead is how long before release the first reminder goes out (REMINDER_FIRST_HOURS, default 24).
func FirstReminderLead() time.Duration { return reminderLead("REMINDER_FIRST_HOURS", 24*time.Hour) }

// FinalReminderLead is how long before release the last reminder goes out (REMINDER_FINAL_HOURS, default 6).
func FinalReminderLead() time.Duration { return reminderLead("REMINDER_FINAL_HOURS", 6*time.Hour) }

// reminderDue reports whether a reminder `lead` before release should be sent now:
// the release is no more than `lead` away, but has not happened yet. A lead as long as the whole hold
// is never due, because the completion notice already says how long the wait is.
func reminderDue(completedAt, now time.Time, delay, lead time.Duration) bool {
	if lead >= delay {
		return false
	}
	releaseAt := completedAt.Add(delay)
	return !now.Before(releaseAt.Add(-lead)) && now.Before(releaseAt)
}

// releaseDue reports whether the post-completion hold has elapsed. The hold starts at CompletedAt,
// which is set only once both sides have completed.
func releaseDue(contract *models.Contract, now time.Time, delay time.Duration) error {
	if contract.CompletedAt == nil {
		return ErrReleaseNotDue
	}
	if now.Before(contract.CompletedAt.Add(delay)) {
		return ErrReleaseNotDue
	}
	return nil
}

// Checks completion flags, not contract.status, because dispute resolution can reset status to "active".
func (s *Service) ReleaseContractFunds(contractID string) (int, error) {
	var contract models.Contract
	if err := s.db.First(&contract, "id = ?", contractID).Error; err != nil {
		return 0, fmt.Errorf("contract not found: %w", err)
	}

	if err := s.checkReleasable(&contract, true); err != nil {
		return 0, err
	}

	var escrows []models.EscrowTransactionV3
	if err := s.db.Where("contract_id = ? AND status = ?", contractID, escrowHeld).Find(&escrows).Error; err != nil {
		return 0, err
	}
	if len(escrows) == 0 {
		var frozen int64
		s.db.Model(&models.EscrowTransactionV3{}).Where("contract_id = ? AND status = ?", contractID, escrowChargeback).Count(&frozen)
		if frozen > 0 {
			return 0, ErrChargebackOpen
		}
		return 0, ErrNothingToRelease
	}

	released := 0
	for i := range escrows {
		ok, err := s.releaseEscrow(&escrows[i], &contract, "")
		if err != nil {
			return released, err
		}
		if ok {
			released++
		}
	}
	return released, nil
}

// requireCompletion is false only for the admin override; disputes and closed contracts always block.
func (s *Service) checkReleasable(contract *models.Contract, requireCompletion bool) error {
	if contract.Status == models.ContractStatusCancelled || contract.Status == models.ContractStatusTerminated {
		return ErrContractClosed
	}

	openDisputes, err := s.openDisputeCount(contract.ID)
	if err != nil {
		return err
	}
	if openDisputes > 0 || contract.Status == models.ContractStatusDisputed {
		return ErrContractDisputed
	}

	if !requireCompletion {
		return nil
	}

	if !contract.ClientCompleted || !contract.FreelancerCompleted {
		return ErrContractNotCompleted
	}

	var anyDispute int64
	if err := s.db.Model(&models.Dispute{}).Where("contract_id = ?", contract.ID).Count(&anyDispute).Error; err != nil {
		return err
	}
	if anyDispute > 0 {
		return ErrDisputeManualOnly
	}

	return releaseDue(contract, time.Now(), ReleaseDelay())
}

// HasHeldEscrow tells the completion handler whether a payment is waiting to be released later.
func (s *Service) HasHeldEscrow(contractID string) (bool, error) {
	var n int64
	err := s.db.Model(&models.EscrowTransactionV3{}).
		Where("contract_id = ? AND status = ?", contractID, escrowHeld).Count(&n).Error
	return n > 0, err
}

// ReleaseDue releases every held escrow whose hold has elapsed and returns the contracts it paid out.
// Only contracts completed on or after AutoReleaseFrom() are considered.
// It is safe to run repeatedly and from several processes: each escrow is claimed with a conditional update,
// and contracts that are disputed, had a dispute, or are not yet due are skipped by ReleaseContractFunds itself.
func (s *Service) ReleaseDue(now time.Time) ([]string, error) {
	cutoff := now.Add(-ReleaseDelay())
	dueContracts := s.db.Model(&models.Contract{}).Select("id").
		Where("client_completed = ? AND freelancer_completed = ? AND completed_at IS NOT NULL AND completed_at <= ? AND completed_at >= ?",
			true, true, cutoff, AutoReleaseFrom())

	var contractIDs []string
	if err := s.db.Model(&models.EscrowTransactionV3{}).
		Where("status = ? AND contract_id IN (?)", escrowHeld, dueContracts).
		Distinct().Pluck("contract_id", &contractIDs).Error; err != nil {
		return nil, err
	}

	var released []string
	var firstErr error
	for _, id := range contractIDs {
		n, err := s.ReleaseContractFunds(id)
		switch {
		case err == nil && n > 0:
			released = append(released, id)
		case err == nil,
			errors.Is(err, ErrReleaseNotDue), errors.Is(err, ErrDisputeManualOnly),
			errors.Is(err, ErrContractDisputed), errors.Is(err, ErrContractClosed),
			errors.Is(err, ErrNothingToRelease), errors.Is(err, ErrChargebackOpen):
			// expected: not releasable by the automatic path
		default:
			if firstErr == nil {
				firstErr = fmt.Errorf("contract %s: %w", id, err)
			}
		}
	}
	return released, firstErr
}

func (s *Service) openDisputeCount(contractID string) (int64, error) {
	var n int64
	err := s.db.Model(&models.Dispute{}).
		Where("contract_id = ? AND status = ?", contractID, models.DisputeStatusOpen).
		Count(&n).Error
	return n, err
}

func (s *Service) AdminReleaseEscrow(escrowID, adminID, note string) error {
	var escrow models.EscrowTransactionV3
	if err := s.db.First(&escrow, "id = ?", escrowID).Error; err != nil {
		return fmt.Errorf("escrow not found: %w", err)
	}
	if escrow.Status != escrowHeld {
		return fmt.Errorf("%w (current status: %s)", ErrNothingToRelease, escrow.Status)
	}

	var contract models.Contract
	if err := s.db.First(&contract, "id = ?", escrow.ContractID).Error; err != nil {
		return fmt.Errorf("contract not found: %w", err)
	}
	if err := s.checkReleasable(&contract, false); err != nil {
		return err
	}
	return s.releaseHeld(&escrow, &contract, adminID, note)
}

func (s *Service) releaseHeld(escrow *models.EscrowTransactionV3, contract *models.Contract, adminID, note string) error {
	ok, err := s.releaseEscrow(escrow, contract, adminID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNothingToRelease
	}
	return s.db.Model(&models.EscrowTransactionV3{}).Where("id = ?", escrow.ID).
		Updates(map[string]any{"released_by": adminID, "release_note": note}).Error
}

func (s *Service) ReleaseEscrow(escrowID, requestingUserID string) (int, error) {
	var escrow models.EscrowTransactionV3
	if err := s.db.First(&escrow, "id = ?", escrowID).Error; err != nil {
		return 0, fmt.Errorf("escrow not found: %w", err)
	}
	return s.ReleaseForParty(escrow.ContractID, requestingUserID)
}

func (s *Service) ReleaseForParty(contractID, requestingUserID string) (int, error) {
	var contract models.Contract
	if err := s.db.First(&contract, "id = ?", contractID).Error; err != nil {
		return 0, fmt.Errorf("contract not found: %w", err)
	}
	if requestingUserID != contract.ClientID && requestingUserID != contract.FreelancerID {
		return 0, ErrNotContractParty
	}
	return s.ReleaseContractFunds(contractID)
}

// held -> releasing -> released; the conditional claim and per-escrow idempotency key prevent a double payout.
// by is the admin who ordered the release, or empty for the automatic release after the hold period.
func (s *Service) releaseEscrow(e *models.EscrowTransactionV3, contract *models.Contract, by string) (bool, error) {
	claim := s.db.Model(&models.EscrowTransactionV3{}).
		Where("id = ? AND status = ?", e.ID, escrowHeld).
		Update("status", escrowReleasing)
	if claim.Error != nil {
		return false, claim.Error
	}
	if claim.RowsAffected == 0 {
		return false, nil
	}

	unclaim := func() {
		s.db.Model(&models.EscrowTransactionV3{}).
			Where("id = ? AND status = ?", e.ID, escrowReleasing).
			Update("status", escrowHeld)
	}

	var freelancer models.User
	if err := s.db.First(&freelancer, "id = ?", e.UserID).Error; err != nil {
		unclaim()
		return false, fmt.Errorf("freelancer not found: %w", err)
	}
	if freelancer.StripeConnectAccountID == "" {
		unclaim()
		return false, errors.New("freelancer has no stripe account to receive the payment")
	}

	var payment models.PaymentTransactionV3
	if err := s.db.First(&payment, "id = ?", e.PaymentTransactionID).Error; err != nil {
		unclaim()
		return false, fmt.Errorf("payment transaction not found: %w", err)
	}

	// A transfer may exist already (our DB write failed, webhook missed); record it instead of paying twice.
	if existing := findEscrowTransfer(contract.ID, e.ID); existing != "" {
		if err := s.markReleased(e.ID, e.PaymentTransactionID, existing); err != nil {
			return false, fmt.Errorf("transfer %s exists but failed to record release: %w", existing, err)
		}
		s.auditRelease(e, contract, by, existing)
		return true, nil
	}

	params := &stripe.TransferParams{
		Amount:        stripe.Int64(ToPence(e.Amount)),
		Currency:      stripe.String(e.Currency),
		Destination:   stripe.String(freelancer.StripeConnectAccountID),
		TransferGroup: stripe.String(contract.ID),
		Metadata: map[string]string{
			"escrow_id":   e.ID,
			"contract_id": contract.ID,
		},
	}
	// Tie the transfer to the charge so it doesn't depend on the platform's available balance.
	if payment.StripeChargeID != "" {
		params.SourceTransaction = stripe.String(payment.StripeChargeID)
	}

	attempt := e.TransferAttempt
	for tries := 0; ; tries++ {
		params.SetIdempotencyKey(transferIdempotencyKey(e.ID, attempt))
		tr, err := transfer.New(params)
		if err == nil {
			// If this write fails the escrow stays "releasing" and the transfer.created webhook reconciles it.
			if err := s.markReleased(e.ID, e.PaymentTransactionID, tr.ID); err != nil {
				return false, fmt.Errorf("transfer %s created but failed to record release: %w", tr.ID, err)
			}
			s.auditRelease(e, contract, by, tr.ID)
			return true, nil
		}

		rejected, replayed := rejectedByStripe(err)
		if rejected {
			// Stripe replays a rejected request under the same idempotency key for 24h, so use a new key.
			attempt++
			s.db.Model(&models.EscrowTransactionV3{}).Where("id = ?", e.ID).Update("transfer_attempt", attempt)
			if replayed && tries == 0 {
				continue // the error was an earlier attempt's cached result; try for real
			}
		}
		unclaim()
		return false, fmt.Errorf("failed to create stripe transfer: %w", err)
	}
}

func (s *Service) auditRelease(e *models.EscrowTransactionV3, contract *models.Contract, by, transferID string) {
	amount := e.Amount
	ev := audit.Event{
		Type: "payment.released", ContractID: contract.ID, PaymentID: e.PaymentTransactionID,
		StripeRef: transferID, Amount: &amount, Currency: e.Currency,
		Meta: map[string]any{"escrow_id": e.ID},
	}
	if by == "" {
		ev.ActorRole = audit.ActorSystem
		ev.Detail = "Released automatically."
	} else {
		ev.ActorID, ev.ActorRole = by, "admin"
		ev.Detail = "Released by an administrator."
	}
	audit.Record(s.db, ev)
}

// Stable per attempt so a timed-out call that Stripe completed can't pay twice.
func transferIdempotencyKey(escrowID string, attempt int) string {
	if attempt == 0 {
		return "v3-transfer-" + escrowID
	}
	return fmt.Sprintf("v3-transfer-%s-%d", escrowID, attempt)
}

// Reports a 4xx (no transfer exists, so a new key is safe) and whether it replayed an earlier request.
func rejectedByStripe(err error) (rejected, replayed bool) {
	var se *stripe.Error
	if !errors.As(err, &se) || se.HTTPStatusCode < 400 || se.HTTPStatusCode >= 500 {
		return false, false
	}
	replayed = se.LastResponse != nil && se.LastResponse.Header.Get("Idempotent-Replayed") == "true"
	return true, replayed
}

func findEscrowTransfer(contractID, escrowID string) string {
	it := transfer.List(&stripe.TransferListParams{TransferGroup: stripe.String(contractID)})
	for it.Next() {
		if t := it.Transfer(); t.Metadata["escrow_id"] == escrowID && !t.Reversed {
			return t.ID
		}
	}
	return ""
}

func (s *Service) markReleased(escrowID, paymentTransactionID, transferID string) error {
	now := time.Now()
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.EscrowTransactionV3{}).
			Where("id = ?", escrowID).
			Updates(map[string]any{
				"status":             escrowReleased,
				"stripe_transfer_id": transferID,
				"released_at":        &now,
			}).Error; err != nil {
			return err
		}
		return tx.Model(&models.PaymentTransactionV3{}).
			Where("id = ?", paymentTransactionID).
			Update("status", escrowReleased).Error
	})
}
