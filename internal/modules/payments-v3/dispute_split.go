package paymentsv3

import (
	"errors"
	"fmt"
	"time"

	"tasksy/models"

	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v84"
	"github.com/stripe/stripe-go/v84/refund"
)

const PayoutSplit = "split_payment"

var ErrInvalidSplit = errors.New("the client's share must be between 0% and 100%")

// SplitPool is the money a dispute split divides: what the client paid minus the
// platform fees and charges, i.e. the held escrow amount.
func SplitPool(escrow *models.EscrowTransactionV3) decimal.Decimal {
	return escrow.Amount.Round(2)
}

// SplitAmounts divides pool by the client's percentage. The freelancer share is
// rounded to pence and the client gets the remainder, so the two always add up.
func SplitAmounts(pool, clientPercent decimal.Decimal) (client, freelancer decimal.Decimal) {
	freelancer = pool.Mul(decimal.NewFromInt(100).Sub(clientPercent)).Div(decimal.NewFromInt(100)).Round(2)
	return pool.Sub(freelancer), freelancer
}

// SettleDisputeSplit divides the held payment between client and freelancer.
// The client's share is refunded and the freelancer's share is transferred; fees stay with the platform.
// Safe to call again after a partial failure: a refund already made for this payment is not repeated.
func (s *Service) SettleDisputeSplit(contractID, adminID, note string, clientPercent decimal.Decimal) (string, error) {
	if clientPercent.IsNegative() || clientPercent.GreaterThan(decimal.NewFromInt(100)) {
		return "", ErrInvalidSplit
	}

	var payment models.PaymentTransactionV3
	if err := s.db.Where("contract_id = ?", contractID).Order("created_at DESC").First(&payment).Error; err != nil {
		return "", ErrNoPaymentForContract
	}
	if payment.Status == escrowRefunded {
		return "", ErrAlreadyRefunded
	}
	var escrow models.EscrowTransactionV3
	if err := s.db.Where("payment_transaction_id = ?", payment.ID).First(&escrow).Error; err != nil {
		return "", fmt.Errorf("escrow not found: %w", err)
	}
	if escrow.Status != escrowHeld {
		return "", fmt.Errorf("the payment is no longer held (status: %s), so it cannot be split", escrow.Status)
	}
	var contract models.Contract
	if err := s.db.First(&contract, "id = ?", contractID).Error; err != nil {
		return "", err
	}

	pool := SplitPool(&escrow)
	clientAmt, freelancerAmt := SplitAmounts(pool, clientPercent)

	// The edges are plain single-party settlements.
	if !clientAmt.IsPositive() {
		return s.settleForFreelancer(contractID, adminID, note, &pool, &payment)
	}
	if !freelancerAmt.IsPositive() {
		return s.settleForClient(contractID, adminID, note, false, &pool, &payment)
	}

	if err := s.refundAndPay(&payment, &escrow, &contract, adminID, note, clientAmt, freelancerAmt); err != nil {
		return "", err
	}
	return PayoutSplit, nil
}

// refundAndPay refunds clientAmt to the client and transfers freelancerAmt to the freelancer from
// the same held payment; whatever is left stays with the platform. Safe to call again after a
// partial failure: a refund already made for this payment is not repeated.
func (s *Service) refundAndPay(payment *models.PaymentTransactionV3, escrow *models.EscrowTransactionV3, contract *models.Contract, adminID, note string, clientAmt, freelancerAmt decimal.Decimal) error {
	var freelancer models.User
	if err := s.db.First(&freelancer, "id = ?", escrow.UserID).Error; err != nil {
		return fmt.Errorf("freelancer not found: %w", err)
	}
	if freelancer.StripeConnectAccountID == "" {
		return errors.New("freelancer has no stripe account to receive the payment")
	}

	// Block anything else from touching the escrow while the refund is made.
	claim := s.db.Model(&models.EscrowTransactionV3{}).
		Where("id = ? AND status = ?", escrow.ID, escrowHeld).
		Update("status", escrowRefunding)
	if claim.Error != nil {
		return claim.Error
	}
	if claim.RowsAffected == 0 {
		return ErrRefundStateChanged
	}
	back := func() {
		s.db.Model(&models.EscrowTransactionV3{}).
			Where("id = ? AND status = ?", escrow.ID, escrowRefunding).
			Update("status", escrowHeld)
	}

	if !(payment.StripeRefundID != "" && payment.RefundedAmount.Equal(clientAmt)) {
		params := &stripe.RefundParams{
			PaymentIntent: stripe.String(payment.StripePaymentIntentID),
			Amount:        stripe.Int64(ToPence(clientAmt)),
		}
		params.SetIdempotencyKey(fmt.Sprintf("v3-split-refund-%s-%d", payment.ID, ToPence(clientAmt)))
		ref, err := refund.New(params)
		if err != nil {
			back()
			return fmt.Errorf("stripe refund failed: %w", err)
		}
		now := time.Now()
		// The payment's own status stays as it is; releasing the freelancer's share completes it.
		if err := s.db.Model(payment).Updates(map[string]any{
			"refunded_amount":      clientAmt,
			"stripe_refund_id":     ref.ID,
			"refunded_by_admin_id": adminID,
			"refund_reason":        note,
			"refunded_at":          &now,
		}).Error; err != nil {
			back()
			return fmt.Errorf("refunded on stripe (refund %s) but failed to record it: %w", ref.ID, err)
		}
		auditRefund(s, payment, adminID, ref.ID, clientAmt, note, false)
	}
	back()

	// Pay the freelancer's share; releaseEscrow only reads Amount for the transfer.
	partial := *escrow
	partial.Amount = freelancerAmt
	if err := s.releaseHeld(&partial, contract, adminID, note); err != nil {
		return fmt.Errorf("the client's share was refunded but paying the freelancer failed (retry to finish): %w", err)
	}
	return nil
}
