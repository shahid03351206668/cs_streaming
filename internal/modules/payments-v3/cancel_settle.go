package paymentsv3

import (
	"errors"
	"fmt"

	"tasksy/models"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

var ErrPaymentNotHeld = errors.New("the contract's payment is no longer held, so it cannot be cancelled this way")

// CancelPayment is what the client paid for a contract, read from the recorded payment
// (not today's settings) so a later fee change never alters a cancellation.
type CancelPayment struct {
	Gross      decimal.Decimal
	ClientFees decimal.Decimal // client commission + app fee, as charged
	Currency   string
}

// Bid is the job amount the client agreed to, without fees.
func (p CancelPayment) Bid() decimal.Decimal { return p.Gross.Sub(p.ClientFees) }

// CancellationPayment returns the contract's recorded payment, or nil when none was made.
func (s *Service) CancellationPayment(contractID string) (*CancelPayment, error) {
	var payment models.PaymentTransactionV3
	err := s.db.Where("contract_id = ?", contractID).Order("created_at DESC").First(&payment).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &CancelPayment{Gross: payment.GrossAmount, ClientFees: payment.ClientFee, Currency: payment.Currency}, nil
}

// SettleCancellation moves the money for a cancelled contract: refund is returned to the client and
// comp is paid to the freelancer; whatever is left stays with the platform. It returns the
// compensation status. If the freelancer has no Stripe account the client is still refunded and the
// compensation is reported as unpaid for an admin to handle. Safe to call again after a partial failure.
func (s *Service) SettleCancellation(contractID, note string, refund, comp decimal.Decimal) (string, error) {
	var payment models.PaymentTransactionV3
	if err := s.db.Where("contract_id = ?", contractID).Order("created_at DESC").First(&payment).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return models.CompensationNone, nil
		}
		return "", err
	}
	if payment.Status == escrowRefunded {
		return "", ErrAlreadyRefunded
	}
	var escrow models.EscrowTransactionV3
	if err := s.db.Where("payment_transaction_id = ?", payment.ID).First(&escrow).Error; err != nil {
		return "", fmt.Errorf("escrow not found: %w", err)
	}
	if escrow.Status != escrowHeld {
		return "", ErrPaymentNotHeld
	}
	var contract models.Contract
	if err := s.db.First(&contract, "id = ?", contractID).Error; err != nil {
		return "", err
	}

	refund, comp = refund.Round(2), comp.Round(2)
	if refund.IsNegative() || comp.IsNegative() || refund.Add(comp).GreaterThan(payment.GrossAmount) {
		return "", ErrInvalidRefundAmount
	}

	if comp.IsPositive() {
		var freelancer models.User
		if err := s.db.First(&freelancer, "id = ?", contract.FreelancerID).Error; err == nil && freelancer.StripeConnectAccountID != "" {
			if !refund.IsPositive() {
				partial := escrow
				partial.Amount = comp
				if err := s.releaseHeld(&partial, &contract, "", note); err != nil {
					return "", err
				}
				return models.CompensationPaid, nil
			}
			if err := s.refundAndPay(&payment, &escrow, &contract, "", note, refund, comp); err != nil {
				return "", err
			}
			return models.CompensationPaid, nil
		}
	}

	status := models.CompensationNone
	if comp.IsPositive() {
		status = models.CompensationUnpaid
	}
	if refund.IsPositive() {
		var amount *decimal.Decimal
		if !refund.Equal(payment.GrossAmount) {
			amount = &refund
		}
		if _, err := s.AdminRefundContract(contractID, "", note, amount); err != nil {
			return "", err
		}
	}
	return status, nil
}
