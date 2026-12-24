package paymentsv3

import (
	"context"
	"errors"
	"time"

	"tasksy/models"
	"tasksy/pkg/logger"

	"github.com/stripe/stripe-go/v84"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// StartAutoRelease checks for due escrows every `every` until ctx is cancelled.
// State lives entirely in the database (contract.completed_at + escrow status), so a restart loses nothing:
// the next pass picks up whatever came due while the server was down.
func (s *Service) StartAutoRelease(ctx context.Context, stripeKey string, every time.Duration, onReleased func(contractID string), onReminder func(ReleaseReminder)) {
	go func() {
		logger.Log.Info("auto-release started",
			zap.Duration("check_every", every), zap.Duration("hold", ReleaseDelay()))

		// A short pause lets the server finish starting before the first pass.
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				s.autoReleasePass(stripeKey, onReleased)
				s.reminderPass(onReminder)
				timer.Reset(every)
			}
		}
	}()
}

func (s *Service) autoReleasePass(stripeKey string, onReleased func(contractID string)) {
	defer func() {
		if r := recover(); r != nil {
			logger.Log.Error("auto-release pass panicked", zap.Any("panic", r))
		}
	}()

	stripe.Key = stripeKey
	released, err := s.ReleaseDue(time.Now())
	if err != nil {
		logger.Log.Error("auto-release pass had a failure", zap.Error(err))
	}
	for _, contractID := range released {
		logger.Log.Info("auto-released escrow", zap.String("contract_id", contractID))
		if onReleased != nil {
			onReleased(contractID)
		}
	}
}

// ReleaseReminder describes one "your payment is released soon" message that is due to a freelancer.
type ReleaseReminder struct {
	ContractID   string
	FreelancerID string
	Final        bool
	TimeLeft     time.Duration
}

func (s *Service) reminderPass(onReminder func(ReleaseReminder)) {
	if onReminder == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logger.Log.Error("reminder pass panicked", zap.Any("panic", r))
		}
	}()

	reminders, err := s.DueReminders(time.Now())
	if err != nil {
		logger.Log.Error("reminder pass had a failure", zap.Error(err))
	}
	for _, r := range reminders {
		logger.Log.Info("release reminder due", zap.String("contract_id", r.ContractID), zap.Bool("final", r.Final))
		onReminder(r)
	}
}

// DueReminders finds held payments that are close to release and have not been reminded yet.
// Each reminder is stamped on the escrow row BEFORE it is returned, so it is sent at most once.
// Contracts the automatic release would skip (disputed, ever disputed, cancelled, completed before the
// cutoff) get no reminder, because no automatic release is coming for them.
func (s *Service) DueReminders(now time.Time) ([]ReleaseReminder, error) {
	delay := ReleaseDelay()
	first, final := FirstReminderLead(), FinalReminderLead()
	if first <= final {
		first = 0 // a mistyped config must not send the same reminder twice
	}

	activeContracts := s.db.Model(&models.Contract{}).Select("id").
		Where("client_completed = ? AND freelancer_completed = ? AND completed_at IS NOT NULL AND completed_at >= ? AND completed_at > ?",
			true, true, AutoReleaseFrom(), now.Add(-delay))

	var escrows []models.EscrowTransactionV3
	if err := s.db.Where("status = ? AND contract_id IN (?) AND (first_reminder_sent_at IS NULL OR final_reminder_sent_at IS NULL)",
		escrowHeld, activeContracts).Find(&escrows).Error; err != nil {
		return nil, err
	}

	var out []ReleaseReminder
	for i := range escrows {
		e := &escrows[i]

		var contract models.Contract
		if err := s.db.First(&contract, "id = ?", e.ContractID).Error; err != nil {
			continue
		}
		if contract.CompletedAt == nil || s.checkAutoReleasable(&contract) != nil {
			continue
		}

		switch {
		case e.FinalReminderSentAt == nil && reminderDue(*contract.CompletedAt, now, delay, final):
			// The final reminder also covers the first one if that was missed (e.g. the server was down).
			if s.stampReminder(e.ID, now, true) {
				out = append(out, ReleaseReminder{ContractID: e.ContractID, FreelancerID: e.UserID, Final: true,
					TimeLeft: contract.CompletedAt.Add(delay).Sub(now)})
			}
		case first > 0 && e.FirstReminderSentAt == nil && e.FinalReminderSentAt == nil &&
			reminderDue(*contract.CompletedAt, now, delay, first):
			if s.stampReminder(e.ID, now, false) {
				out = append(out, ReleaseReminder{ContractID: e.ContractID, FreelancerID: e.UserID, Final: false,
					TimeLeft: contract.CompletedAt.Add(delay).Sub(now)})
			}
		}
	}
	return out, nil
}

// checkAutoReleasable is the part of the release rules that decides whether a release is still coming.
func (s *Service) checkAutoReleasable(contract *models.Contract) error {
	if err := s.checkReleasable(contract, true); err != nil && !errors.Is(err, ErrReleaseNotDue) {
		return err
	}
	return nil
}

// stampReminder records that a reminder is being sent, but only if it has not been claimed yet.
// It reports whether this call was the one that claimed it, so two overlapping passes cannot both send it.
// The final reminder also fills in the first one's stamp if that was missed (e.g. the server was down).
func (s *Service) stampReminder(escrowID string, now time.Time, final bool) bool {
	query := s.db.Model(&models.EscrowTransactionV3{}).Where("id = ?", escrowID)
	var res *gorm.DB
	if final {
		res = query.Where("final_reminder_sent_at IS NULL").Updates(map[string]any{
			"final_reminder_sent_at": now,
			"first_reminder_sent_at": gorm.Expr("COALESCE(first_reminder_sent_at, ?)", now),
		})
	} else {
		res = query.Where("first_reminder_sent_at IS NULL AND final_reminder_sent_at IS NULL").
			Update("first_reminder_sent_at", now)
	}
	return res.Error == nil && res.RowsAffected == 1
}
