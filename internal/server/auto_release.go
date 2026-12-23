package server

import (
	"context"
	"time"

	"tasksy/config"
	"tasksy/internal/modules/email"
	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/models"
	"tasksy/pkg/logger"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

const autoReleaseInterval = 5 * time.Minute

// Releases escrow automatically once the post-completion hold (48h by default) has passed,
// then sends the freelancer the "payment released" email that used to go out at completion time.
func startAutoRelease(db *gorm.DB, appConfig *config.Config, emailService *email.Service) {
	paymentsv3.NewService(db).StartAutoRelease(
		context.Background(),
		appConfig.Stripe.SecretKey,
		autoReleaseInterval,
		func(contractID string) { sendPaymentReleasedEmail(db, emailService, contractID) },
	)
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
