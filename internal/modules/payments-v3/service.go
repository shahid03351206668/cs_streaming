package paymentsv3

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"tasksy/internal/modules/audit"
	"time"

	"tasksy/models"
	"tasksy/pkg/logger"

	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v84"
	"github.com/stripe/stripe-go/v84/bankaccount"
	"github.com/stripe/stripe-go/v84/customer"
	"github.com/stripe/stripe-go/v84/paymentintent"
	"github.com/stripe/stripe-go/v84/token"
	"github.com/stripe/stripe-go/v84/transferreversal"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

type SystemSetting struct {
	AppFee               float64
	ClientCommission     float64
	FreelancerCommission float64
}

type TypeWalletTransaction struct {
	Amount      float64   `json:"amount"`
	Type        string    `json:"type"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	Date        time.Time `json:"date"`
	ID          string    `json:"id"`
}

type UserWalletVal struct {
	Balance           float64
	InProcess         float64
	PendingSettlement float64
	EscrowAmount      float64
	TotalBalance      float64
	TotalEarned       float64
	TotalWithdrawn    float64
	Transactions      []TypeWalletTransaction
}

type Service struct {
	db *gorm.DB
}

func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

func (s *Service) GetSystemSettings() (*SystemSetting, error) {
	var settings models.SystemSettings

	if err := s.db.First(&settings).Error; err != nil {
		return nil, err
	}

	return &SystemSetting{
		AppFee:               settings.ApplicationFeeAmount,
		FreelancerCommission: settings.FreelancerCommissionPercentage,
		ClientCommission:     settings.ClientCommissionPercentage,
	}, nil
}

var (
	ErrBidBelowFees        = errors.New("bid amount is too low to cover the freelancer commission and platform fee")
	ErrAlreadyPaid         = errors.New("this proposal has already been paid for")
	ErrProposalNotAccepted = errors.New("only an accepted proposal can be paid for")
	ErrProposalClosed      = errors.New("this proposal was rejected or withdrawn and can't be paid for")
)

func (s *Service) CreatePaymentIntent(client, freelancer *models.User, proposal *models.Proposal) (*stripe.PaymentIntent, *FeeBreakdown, error) {
	if proposal.Status == models.ProposalStatusRejected || proposal.Status == models.ProposalStatusWithdrawn {
		return nil, nil, ErrProposalClosed
	}
	if freelancer.StripeConnectAccountID == "" {
		return nil, nil, errors.New("freelancer does not have a stripe account")
	}

	var contract models.Contract
	if err := s.db.Where("proposal_id = ?", proposal.ID).First(&contract).Error; err == nil {
		var existing int64
		s.db.Model(&models.PaymentTransactionV3{}).
			Where("contract_id = ? AND status IN ?", contract.ID, []string{escrowHeld, escrowReleasing, escrowReleased, escrowChargeback}).
			Count(&existing)
		if existing > 0 {
			return nil, nil, ErrAlreadyPaid
		}
	}

	settings, err := s.GetSystemSettings()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load system settings: %w", err)
	}

	fees := CalculateFees(proposal.BidAmount, settings)
	if !fees.FreelancerNet.IsPositive() {
		return nil, nil, ErrBidBelowFees
	}

	// The intent saved on the proposal is the source of truth: a paid one blocks
	// a second charge (even before a contract exists), an unpaid one is reused.
	if proposal.StripePaymentIntentID != "" {
		existing, err := paymentintent.Get(proposal.StripePaymentIntentID, nil)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to check the existing payment: %w", err)
		}
		switch existing.Status {
		case stripe.PaymentIntentStatusSucceeded, stripe.PaymentIntentStatusProcessing, stripe.PaymentIntentStatusRequiresCapture:
			return nil, nil, ErrAlreadyPaid
		case stripe.PaymentIntentStatusCanceled:
		default:
			if existing.Amount == ToPence(fees.ClientTotal) {
				return existing, &fees, nil
			}
			if _, err := paymentintent.Cancel(existing.ID, nil); err != nil {
				return nil, nil, fmt.Errorf("failed to replace the outdated payment: %w", err)
			}
		}
	}

	customerID, err := s.ensureStripeCustomer(client)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to set up stripe customer: %w", err)
	}

	metadata := fees.Metadata()
	metadata["proposal_id"] = proposal.ID
	metadata["from_user_id"] = client.ID
	metadata["to_user_id"] = freelancer.ID
	metadata["freelancer_connect_id"] = freelancer.StripeConnectAccountID

	params := &stripe.PaymentIntentParams{
		Amount:   stripe.Int64(ToPence(fees.ClientTotal)),
		Currency: stripe.String(string(stripe.CurrencyGBP)),
		Customer: stripe.String(customerID),
		Metadata: metadata,
	}

	// Keyed on the intent being replaced, so concurrent taps share one key.
	params.IdempotencyKey = stripe.String("v3-intent-" + proposal.ID + "-" + proposal.StripePaymentIntentID)
	intent, err := paymentintent.New(params)
	for wait := 300 * time.Millisecond; isIdempotencyKeyInUse(err) && wait <= 2400*time.Millisecond; wait *= 2 {
		time.Sleep(wait)
		intent, err = paymentintent.New(params)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := s.db.Model(&models.Proposal{}).Where("id = ?", proposal.ID).
		Update("stripe_payment_intent_id", intent.ID).Error; err != nil {
		return nil, nil, fmt.Errorf("failed to save payment intent on proposal: %w", err)
	}
	return intent, &fees, nil
}

func isIdempotencyKeyInUse(err error) bool {
	var se *stripe.Error
	return errors.As(err, &se) && se.Code == stripe.ErrorCodeIdempotencyKeyInUse
}

// Created on first use so charges link to a customer in the Dashboard.
func (s *Service) ensureStripeCustomer(client *models.User) (string, error) {
	if client.StripeCustomerID != "" {
		return client.StripeCustomerID, nil
	}

	params := &stripe.CustomerParams{
		Email: stripe.String(client.Email),
		Name:  stripe.String(strings.TrimSpace(client.FirstName + " " + client.LastName)),
		Metadata: map[string]string{
			"user_id": client.ID,
		},
	}
	// Per-user key so a double-tapped first payment can't create two customers.
	params.SetIdempotencyKey("v3-customer-" + client.ID)
	cust, err := customer.New(params)
	for wait := 300 * time.Millisecond; isIdempotencyKeyInUse(err) && wait <= 2400*time.Millisecond; wait *= 2 {
		time.Sleep(wait)
		cust, err = customer.New(params)
	}
	if err != nil {
		return "", err
	}

	if err := s.db.Model(&models.User{}).Where("id = ?", client.ID).
		Update("stripe_customer_id", cust.ID).Error; err != nil {
		return "", fmt.Errorf("failed to save stripe customer id: %w", err)
	}

	client.StripeCustomerID = cust.ID
	return cust.ID, nil
}

func (s *Service) tokenizeBankAccount(accountHolderName, sortCode, accountNumber string) (*stripe.Token, error) {
	return token.New(&stripe.TokenParams{
		BankAccount: &stripe.BankAccountParams{
			Country:           stripe.String("GB"),
			Currency:          stripe.String("gbp"),
			AccountHolderName: stripe.String(accountHolderName),
			AccountHolderType: stripe.String("individual"),
			RoutingNumber:     stripe.String(sortCode),
			AccountNumber:     stripe.String(accountNumber),
		},
	})
}

func (s *Service) AddBankAccount(user *models.User, accountHolderName, sortCode, accountNumber string) (*models.UserBankAccount, error) {
	if user.StripeConnectAccountID == "" {
		return nil, errors.New("stripe account not provisioned for this user")
	}

	tok, err := s.tokenizeBankAccount(accountHolderName, sortCode, accountNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to tokenize bank account: %w", err)
	}

	ba, err := bankaccount.New(&stripe.BankAccountParams{
		Account: stripe.String(user.StripeConnectAccountID),
		Token:   stripe.String(tok.ID),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to attach bank account: %w", err)
	}

	var count int64
	s.db.Model(&models.UserBankAccount{}).Where("user_id = ?", user.ID).Count(&count)

	record := models.UserBankAccount{
		UserID:                 user.ID,
		StripeConnectAccountID: user.StripeConnectAccountID,
		StripeBankAccountID:    ba.ID,
		AccountHolderName:      accountHolderName,
		AccountNumber:          accountNumber,
		SortCode:               sortCode,
		AccountNumberLast4:     ba.Last4,
		BankName:               ba.BankName,
		Currency:               string(ba.Currency),
		IsDefault:              count == 0,
	}

	if err := s.db.Create(&record).Error; err != nil {
		return nil, fmt.Errorf("failed to save bank account: %w", err)
	}

	s.db.Model(&models.User{}).Where("id = ?", user.ID).Update("stripe_connect_onboarded", true)
	return &record, nil
}

func (s *Service) UpdateBankAccount(user *models.User, bankAccountID, accountHolderName, sortCode, accountNumber string) (*models.UserBankAccount, error) {
	var existing models.UserBankAccount
	if err := s.db.First(&existing, "id = ? AND user_id = ?", bankAccountID, user.ID).Error; err != nil {
		return nil, errors.New("bank account not found")
	}

	oldBA, err := bankaccount.Get(existing.StripeBankAccountID, &stripe.BankAccountParams{
		Account: stripe.String(user.StripeConnectAccountID),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to fetch old bank account: %w", err)
	}

	tok, err := s.tokenizeBankAccount(accountHolderName, sortCode, accountNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to tokenize bank account: %w", err)
	}

	ba, err := bankaccount.New(&stripe.BankAccountParams{
		Account: stripe.String(user.StripeConnectAccountID),
		Token:   stripe.String(tok.ID),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to attach new bank account: %w", err)
	}

	if oldBA.DefaultForCurrency {
		if _, err := bankaccount.Update(ba.ID, &stripe.BankAccountParams{
			Account:            stripe.String(user.StripeConnectAccountID),
			DefaultForCurrency: stripe.Bool(true),
		}); err != nil {
			bankaccount.Del(ba.ID, &stripe.BankAccountParams{Account: stripe.String(user.StripeConnectAccountID)})
			return nil, fmt.Errorf("failed to set new bank account as default: %w", err)
		}
	}

	if _, err := bankaccount.Del(existing.StripeBankAccountID, &stripe.BankAccountParams{
		Account: stripe.String(user.StripeConnectAccountID),
	}); err != nil {
		return nil, fmt.Errorf("failed to remove old bank account from stripe: %w", err)
	}

	if err := s.db.Model(&existing).Updates(map[string]any{
		"stripe_bank_account_id": ba.ID,
		"account_holder_name":    accountHolderName,
		"account_number":         accountNumber,
		"sort_code":              sortCode,
		"account_number_last4":   ba.Last4,
		"bank_name":              ba.BankName,
	}).Error; err != nil {
		return nil, err
	}

	s.db.First(&existing, "id = ?", bankAccountID)
	return &existing, nil
}

func (s *Service) DeleteBankAccount(user *models.User, bankAccountID string) error {
	var existing models.UserBankAccount
	if err := s.db.First(&existing, "id = ? AND user_id = ?", bankAccountID, user.ID).Error; err != nil {
		return errors.New("bank account not found")
	}

	oldBA, err := bankaccount.Get(existing.StripeBankAccountID, &stripe.BankAccountParams{
		Account: stripe.String(user.StripeConnectAccountID),
	})
	if err != nil {
		return fmt.Errorf("failed to fetch bank account: %w", err)
	}

	var next models.UserBankAccount
	hasNext := s.db.Where("user_id = ? AND id != ?", user.ID, bankAccountID).
		Order("created_at DESC").First(&next).Error == nil

	// Stripe refuses to delete a currency's default bank account, so promote another first.
	if oldBA.DefaultForCurrency && hasNext {
		if _, err := bankaccount.Update(next.StripeBankAccountID, &stripe.BankAccountParams{
			Account:            stripe.String(user.StripeConnectAccountID),
			DefaultForCurrency: stripe.Bool(true),
		}); err != nil {
			return fmt.Errorf("failed to set new default bank account: %w", err)
		}
	}

	if _, err := bankaccount.Del(existing.StripeBankAccountID, &stripe.BankAccountParams{
		Account: stripe.String(user.StripeConnectAccountID),
	}); err != nil {
		return fmt.Errorf("failed to remove bank account from stripe: %w", err)
	}

	if err := s.db.Delete(&existing).Error; err != nil {
		return fmt.Errorf("failed to delete bank account: %w", err)
	}

	if existing.IsDefault && hasNext {
		s.db.Model(&next).Update("is_default", true)
	}

	return nil
}

func (s *Service) GetBankAccounts(user *models.User) ([]models.UserBankAccount, error) {
	var accounts []models.UserBankAccount
	err := s.db.Where("user_id = ?", user.ID).Order("is_default DESC, created_at DESC").Find(&accounts).Error
	return accounts, err
}

func (s *Service) GetUserWallet(user *models.User) (*UserWalletVal, error) {
	s.syncWithdrawalStatuses(user.ID)

	var escrows []models.EscrowTransactionV3
	if err := s.db.Where("user_id = ?", user.ID).Find(&escrows).Error; err != nil {
		return nil, fmt.Errorf("failed to fetch escrows: %w", err)
	}
	var paid []models.PaymentTransactionV3
	if err := s.db.Where("from_user_id = ?", user.ID).Find(&paid).Error; err != nil {
		return nil, fmt.Errorf("failed to fetch payments: %w", err)
	}
	var withdrawals []models.WithdrawalV3
	if err := s.db.Where("user_id = ?", user.ID).Find(&withdrawals).Error; err != nil {
		return nil, fmt.Errorf("failed to fetch withdrawals: %w", err)
	}

	paymentIDs := make([]string, 0, len(escrows))
	for _, e := range escrows {
		paymentIDs = append(paymentIDs, e.PaymentTransactionID)
	}
	received := make(map[string]models.PaymentTransactionV3, len(escrows))
	if len(paymentIDs) > 0 {
		var rows []models.PaymentTransactionV3
		if err := s.db.Where("id IN ?", paymentIDs).Find(&rows).Error; err != nil {
			return nil, fmt.Errorf("failed to fetch received payments: %w", err)
		}
		for _, p := range rows {
			received[p.ID] = p
		}
	}

	transactions := make([]TypeWalletTransaction, 0, len(escrows)+len(paid)+len(withdrawals))
	line := func(id, kind, desc, status string, amount decimal.Decimal, date time.Time) {
		transactions = append(transactions, TypeWalletTransaction{
			ID: id, Type: kind, Description: desc, Status: status, Amount: amount.InexactFloat64(), Date: date,
		})
	}

	// Money earned as a freelancer, driven by the escrow rows that credit this user.
	held, earned := decimal.Zero, decimal.Zero
	for _, e := range escrows {
		p := received[e.PaymentTransactionID]
		switch e.Status {
		case escrowHeld, escrowReleasing, escrowChargeback:
			held = held.Add(e.Amount)
			line(e.PaymentTransactionID, "credit", "Payment received (held in escrow)", e.Status, e.Amount, p.CreatedAt)
		case escrowReleased:
			earned = earned.Add(e.Amount)
			line(e.PaymentTransactionID, "credit", "Escrow released", escrowReleased, e.Amount, releasedAt(e))
		case escrowRefunded:
			if e.StripeTransferID == "" {
				continue
			}
			line(e.PaymentTransactionID, "credit", "Escrow released", escrowReleased, e.Amount, releasedAt(e))
			reversedAt := p.CreatedAt
			if p.RefundedAt != nil {
				reversedAt = *p.RefundedAt
			}
			line(e.PaymentTransactionID+"-reversal", "debit", "Payment reversed (refunded)", escrowRefunded, e.Amount, reversedAt)
		}
	}

	// Money paid as a client. A refund is its own credit line, so a refunded
	// payment shows the debit and the money coming back, not just a debit.
	for _, p := range paid {
		line(p.ID, "debit", "Contract payment sent", p.Status, p.GrossAmount, p.CreatedAt)
		if p.Status == escrowRefunded && p.RefundedAmount.IsPositive() {
			refundedAt := p.CreatedAt
			if p.RefundedAt != nil {
				refundedAt = *p.RefundedAt
			}
			line(p.ID+"-refund", "credit", "Refund received", escrowRefunded, p.RefundedAmount, refundedAt)
		}
	}

	withdrawn := decimal.Zero
	for _, w := range withdrawals {
		desc := "Withdrawal to bank"
		if w.Status == string(stripe.PayoutStatusFailed) || w.Status == string(stripe.PayoutStatusCanceled) {
			desc += " (" + w.Status + ")"
		} else {
			withdrawn = withdrawn.Add(w.Amount)
		}
		line(w.ID, "debit", desc, w.Status, w.Amount, w.CreatedAt)
	}

	sort.Slice(transactions, func(i, j int) bool {
		return transactions[i].Date.After(transactions[j].Date)
	})

	// Our ledger is the source of truth for what the user has earned. Stripe
	// only decides how much of it can leave right now: money released to the
	// freelancer but still settling stays "in process" instead of vanishing.
	ledger := earned.Sub(withdrawn)
	available := decimal.Zero
	if user.StripeConnectAccountID != "" {
		if bal, err := s.connectBalance(user.StripeConnectAccountID); err == nil {
			available = withdrawableNow(ledger, bal.Available)
		}
	}
	pending := decimal.Max(ledger.Sub(available), decimal.Zero)

	return &UserWalletVal{
		Balance:           available.InexactFloat64(),
		InProcess:         held.Add(pending).InexactFloat64(),
		PendingSettlement: pending.InexactFloat64(),
		EscrowAmount:      held.InexactFloat64(),
		TotalBalance:      ledger.InexactFloat64(),
		TotalEarned:       earned.InexactFloat64(),
		TotalWithdrawn:    withdrawn.InexactFloat64(),
		Transactions:      transactions,
	}, nil
}

// withdrawableNow is the part of what the user has earned that Stripe will let out right now.
func withdrawableNow(ledger, stripeAvailable decimal.Decimal) decimal.Decimal {
	if !ledger.IsPositive() || !stripeAvailable.IsPositive() {
		return decimal.Zero
	}
	return decimal.Min(ledger, stripeAvailable)
}

func ledgerBalance(db *gorm.DB, userID string) (decimal.Decimal, error) {
	var earned, withdrawn decimal.Decimal
	if err := db.Model(&models.EscrowTransactionV3{}).
		Where("user_id = ? AND status = ?", userID, escrowReleased).
		Select("COALESCE(SUM(amount::numeric), 0)").Scan(&earned).Error; err != nil {
		return decimal.Zero, err
	}
	if err := db.Model(&models.WithdrawalV3{}).
		Where("user_id = ? AND status NOT IN ?", userID, []string{string(stripe.PayoutStatusFailed), string(stripe.PayoutStatusCanceled)}).
		Select("COALESCE(SUM(amount::numeric), 0)").Scan(&withdrawn).Error; err != nil {
		return decimal.Zero, err
	}
	return earned.Sub(withdrawn), nil
}

func releasedAt(e models.EscrowTransactionV3) time.Time {
	if e.ReleasedAt != nil {
		return *e.ReleasedAt
	}
	return e.HeldAt
}

func (s *Service) handleChargeSucceededV3(event *stripe.Event) error {
	var charge stripe.Charge

	if err := json.Unmarshal(event.Data.Raw, &charge); err != nil {
		return err
	}

	return s.recordCharge(&charge, event.ID)
}

var ErrContractNotCreatedYet = errors.New("no contract for this proposal yet; the payment will be recorded when the contract is created")

func (s *Service) paymentRecorded(paymentIntentID string) bool {
	var n int64
	s.db.Model(&models.PaymentTransactionV3{}).Where("stripe_payment_intent_id = ?", paymentIntentID).Count(&n)
	return n > 0
}

func (s *Service) RecordProposalPayment(proposalID string) error {
	var proposal models.Proposal
	if err := s.db.Select("id", "stripe_payment_intent_id").First(&proposal, "id = ?", proposalID).Error; err != nil {
		return err
	}
	if proposal.StripePaymentIntentID == "" || s.paymentRecorded(proposal.StripePaymentIntentID) {
		return nil
	}

	params := &stripe.PaymentIntentParams{}
	params.AddExpand("latest_charge")
	pi, err := paymentintent.Get(proposal.StripePaymentIntentID, params)
	if err != nil {
		return fmt.Errorf("failed to fetch payment intent: %w", err)
	}
	if pi.Status != stripe.PaymentIntentStatusSucceeded || pi.LatestCharge == nil {
		return nil
	}
	if pi.LatestCharge.PaymentIntent == nil {
		pi.LatestCharge.PaymentIntent = &stripe.PaymentIntent{ID: pi.ID}
	}
	return s.recordCharge(pi.LatestCharge, "reconciled:"+pi.LatestCharge.ID)
}

func (s *Service) recordCharge(charge *stripe.Charge, eventID string) error {
	proposalID := charge.Metadata["proposal_id"]
	if proposalID == "" {
		return nil
	}

	stripePaymentIntentID := ""
	if charge.PaymentIntent != nil {
		stripePaymentIntentID = charge.PaymentIntent.ID
	}
	if stripePaymentIntentID != "" && s.paymentRecorded(stripePaymentIntentID) {
		return nil
	}

	var contract models.Contract
	if err := s.db.Where("proposal_id = ?", proposalID).First(&contract).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrContractNotCreatedYet
		}
		return err
	}

	// The contract decides who pays and who is paid; metadata is only a cross-check.
	fromUserID, toUserID := contract.ClientID, contract.FreelancerID
	if charge.Metadata["from_user_id"] != fromUserID || charge.Metadata["to_user_id"] != toUserID {
		logger.Log.Warn("charge metadata disagrees with the contract; using the contract's parties",
			zap.String("charge_id", charge.ID), zap.String("contract_id", contract.ID))
	}

	fees, ok := FeesFromMetadata(charge.Metadata)
	if !ok {
		var proposal models.Proposal
		if err := s.db.First(&proposal, "id = ?", proposalID).Error; err != nil {
			return fmt.Errorf("proposal not found: %w", err)
		}
		settings, err := s.GetSystemSettings()
		if err != nil {
			return fmt.Errorf("failed to load system settings: %w", err)
		}
		fees = CalculateFees(proposal.BidAmount, settings)
	}

	grossAmount := fromPence(charge.Amount)
	clientFee := fees.ClientCommission.Add(fees.ClientPlatformFee)
	freelancerFee := fees.FreelancerCommission.Add(fees.FreelancerPlatformFee)
	netAmount := fees.FreelancerNet
	platformFee := grossAmount.Sub(netAmount)

	tx := s.db.Begin()
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	transaction := models.PaymentTransactionV3{
		StripePaymentIntentID: stripePaymentIntentID,
		StripeChargeID:        charge.ID,
		StripeEventID:         eventID,
		FromUserID:            fromUserID,
		ToUserID:              toUserID,
		ContractID:            contract.ID,
		GrossAmount:           grossAmount,
		ClientFee:             clientFee,
		FreelancerFee:         freelancerFee,
		PlatformFee:           platformFee,
		NetAmount:             netAmount,
		Currency:              string(charge.Currency),
		Status:                "held",
		FlowVersion:           "v3",
	}

	if err := tx.Create(&transaction).Error; err != nil {
		tx.Rollback()
		// The webhook and RecordProposalPayment can race; the unique payment-intent index lets one win.
		if stripePaymentIntentID != "" && s.paymentRecorded(stripePaymentIntentID) {
			return nil
		}
		return fmt.Errorf("failed to create v3 transaction: %w", err)
	}

	escrow := models.EscrowTransactionV3{
		PaymentTransactionID: transaction.ID,
		ContractID:           contract.ID,
		UserID:               toUserID,
		Amount:               netAmount,
		Currency:             string(charge.Currency),
		Status:               "held",
		HeldAt:               time.Now(),
	}

	if err := tx.Create(&escrow).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to create v3 escrow: %w", err)
	}

	if err := tx.Commit().Error; err != nil {
		return err
	}
	audit.Record(s.db, audit.Event{
		Type: "payment.received", ActorID: fromUserID, ActorRole: "client", ContractID: contract.ID,
		PaymentID: transaction.ID, StripeRef: stripePaymentIntentID, Amount: &grossAmount, Currency: string(charge.Currency),
		Detail: "Held in escrow until the job is completed.",
		Meta: map[string]any{
			"stripe_charge_id": charge.ID, "client_fees": clientFee.StringFixed(2), "freelancer_fees": freelancerFee.StringFixed(2),
			"freelancer_receives": netAmount.StringFixed(2), "platform_earns": platformFee.StringFixed(2),
		},
	})
	return nil
}

func (s *Service) handleTransferPaidV3(event *stripe.Event) error {
	var tr stripe.Transfer

	if err := json.Unmarshal(event.Data.Raw, &tr); err != nil {
		return err
	}

	var escrow models.EscrowTransactionV3
	err := s.db.Where("stripe_transfer_id = ?", tr.ID).First(&escrow).Error
	if err != nil && tr.Metadata["escrow_id"] != "" {
		err = s.db.Where("id = ?", tr.Metadata["escrow_id"]).First(&escrow).Error
	}
	if err != nil {
		return nil
	}

	if escrow.Status != escrowHeld && escrow.Status != escrowReleasing {
		return nil
	}

	return s.markReleased(escrow.ID, escrow.PaymentTransactionID, tr.ID)
}

func (s *Service) handleAccountUpdatedV3(event *stripe.Event) error {
	var acc stripe.Account
	if err := json.Unmarshal(event.Data.Raw, &acc); err != nil {
		return fmt.Errorf("failed to parse account.updated payload: %w", err)
	}

	// Only flip onboarded when account has no outstanding requirements and is not restricted.
	reqs := acc.Requirements
	if !acc.DetailsSubmitted ||
		(reqs != nil && len(reqs.CurrentlyDue) > 0) ||
		(reqs != nil && len(reqs.EventuallyDue) > 0) ||
		(reqs != nil && reqs.DisabledReason != "") {
		return nil
	}

	return s.db.Model(&models.User{}).
		Where("stripe_connect_account_id = ?", acc.ID).
		Update("stripe_connect_onboarded", true).Error
}

func (s *Service) handleChargeRefundedV3(event *stripe.Event) error {
	var charge stripe.Charge
	if err := json.Unmarshal(event.Data.Raw, &charge); err != nil {
		return err
	}

	var transaction models.PaymentTransactionV3
	if err := s.db.Where("stripe_charge_id = ?", charge.ID).First(&transaction).Error; err != nil {
		return nil
	}

	if transaction.Status == "refunded" {
		return nil
	}

	// charge.refunded also fires for partial refunds; only a full refund ends the escrow.
	if !charge.Refunded {
		logger.Log.Warn("partial refund made outside the app; escrow left held",
			zap.String("transaction_id", transaction.ID), zap.String("charge_id", charge.ID),
			zap.Int64("amount_refunded_pence", charge.AmountRefunded))
		return nil
	}

	var escrow models.EscrowTransactionV3
	if err := s.db.Where("payment_transaction_id = ?", transaction.ID).First(&escrow).Error; err != nil {
		return err
	}
	if escrow.Status == escrowReleasing {
		return errors.New("release in progress; retry once it settles")
	}

	// Refunded straight from the Stripe Dashboard after the freelancer was paid:
	// pull the transfer back, or the freelancer keeps money the client got back.
	reversalID := ""
	if escrow.Status == escrowReleased && escrow.StripeTransferID != "" {
		params := &stripe.TransferReversalParams{ID: stripe.String(escrow.StripeTransferID)}
		params.SetIdempotencyKey("v3-reversal-" + escrow.ID)
		rev, err := transferreversal.New(params)
		if err != nil {
			logger.Log.Error("client refunded in Stripe but the freelancer's transfer could not be reversed; escrow left released",
				zap.String("transaction_id", transaction.ID), zap.String("transfer_id", escrow.StripeTransferID), zap.Error(err))
			return s.db.Model(&transaction).Updates(map[string]any{
				"refunded_amount": fromPence(charge.AmountRefunded),
				"refund_reason":   "refunded in Stripe; transfer reversal failed: " + err.Error(),
			}).Error
		}
		reversalID = rev.ID
	}

	tx := s.db.Begin()
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	now := time.Now()
	updates := map[string]any{
		"status":          escrowRefunded,
		"refunded_amount": fromPence(charge.AmountRefunded),
		"refunded_at":     &now,
	}
	if reversalID != "" {
		updates["stripe_reversal_id"] = reversalID
	}
	if err := tx.Model(&transaction).Updates(updates).Error; err != nil {
		tx.Rollback()
		return err
	}

	if err := tx.Model(&models.EscrowTransactionV3{}).
		Where("payment_transaction_id = ?", transaction.ID).
		Update("status", "refunded").Error; err != nil {
		tx.Rollback()
		return err
	}

	return tx.Commit().Error
}
