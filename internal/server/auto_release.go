package server

import (
	"context"
	"os"
	"strconv"
	"time"

	"tasksy/config"
	"tasksy/internal/modules/email"
	"tasksy/internal/modules/notifications"
	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/models"
	"tasksy/pkg/logger"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

const defaultAutoReleaseInterval = 5 * time.Minute

// autoReleaseInterval is how often the sweeper looks for due releases and reminders.
// AUTO_RELEASE_CHECK_SECONDS overrides it (minimum 10) so short test holds are timely.
func autoReleaseInterval() time.Duration {
	if v := os.Getenv("AUTO_RELEASE_CHECK_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 10 {
			return time.Duration(n) * time.Second
		}
	}
	return defaultAutoReleaseInterval
}

// Releases escrow automatically once the post-completion hold (48h by default) has passed,
// sends the freelancer the "payment released" email, and sends the "payment will be released soon"
// reminders (24h and 6h before release by default).
func startAutoRelease(db *gorm.DB, appConfig *config.Config, emailService *email.Service, notifService *notifications.Service) {
	paymentsv3.NewService(db).StartAutoRelease(
		context.Background(),
		appConfig.Stripe.SecretKey,
		autoReleaseInterval(),
		func(contractID string) { sendPaymentReleasedEmail(db, emailService, contractID) },
		func(r paymentsv3.ReleaseReminder) { sendReleaseReminder(db, notifService, r) },
	)
}

func sendReleaseReminder(db *gorm.DB, notifService *notifications.Service, r paymentsv3.ReleaseReminder) {
	if notifService == nil {
		return
	}

	var contract models.Contract
	if err := db.Select("id, job_post_id").First(&contract, "id = ?", r.ContractID).Error; err != nil {
		logger.Log.Error("release reminder: contract lookup failed", zap.String("contract_id", r.ContractID), zap.Error(err))
		return
	}

	jobTitle := "your job"
	var jobPost models.JobPost
	if err := db.Select("title").First(&jobPost, "id = ?", contract.JobPostID).Error; err == nil {
		jobTitle = jobPost.Title
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := notifService.NotifyPaymentReleaseReminder(ctx, r.FreelancerID, jobTitle, r.ContractID, contract.JobPostID, r.TimeLeft); err != nil {
		logger.Log.Error("release reminder failed", zap.String("contract_id", r.ContractID), zap.Error(err))
	}
}

func sendPaymentReleasedEmail(db *gorm.DB, emailService *email.Service, contractID string) {
	if emailService == nil {
		return
	}

	var contract models.Contract
	if err := db.Select("id, job_post_id, freelancer_id").First(&contract, "id = ?", contractID).Error; err != nil {
		logger.Log.Error("payment-released email: contract lookup failed", zap.String("contract_id", contractID), zap.Error(err))
		return
	}

	jobTitle := "your job"
	var jobPost models.JobPost
	if err := db.Select("title").First(&jobPost, "id = ?", contract.JobPostID).Error; err == nil {
		jobTitle = jobPost.Title
	}

	var freelancer models.User
	if err := db.Select("email, first_name").First(&freelancer, "id = ?", contract.FreelancerID).Error; err != nil || freelancer.Email == "" {
		return
	}

	if err := emailService.SendTemplatedEmail("payment_released", freelancer.Email, map[string]string{
		"first_name": freelancer.FirstName,
		"job_title":  jobTitle,
	}); err != nil {
		logger.Log.Error("payment-released email failed", zap.String("contract_id", contractID), zap.Error(err))
	}
}
