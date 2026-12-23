package paymentsv3

import (
	"context"
	"time"

	"tasksy/pkg/logger"

	"github.com/stripe/stripe-go/v84"
	"go.uber.org/zap"
)

// StartAutoRelease checks for due escrows every `every` until ctx is cancelled.
// State lives entirely in the database (contract.completed_at + escrow status), so a restart loses nothing:
// the next pass picks up whatever came due while the server was down.
func (s *Service) StartAutoRelease(ctx context.Context, stripeKey string, every time.Duration, onReleased func(contractID string)) {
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
