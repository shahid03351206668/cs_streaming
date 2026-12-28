package server

import (
	"tasksy/config"
	"tasksy/controllers"
	"tasksy/internal/modules/chat"
	"tasksy/internal/modules/dispute"
	"tasksy/internal/modules/email"
	"tasksy/internal/modules/job"
	"tasksy/internal/modules/notifications"
	"tasksy/internal/modules/payments"
	"tasksy/internal/modules/audit"
	"tasksy/internal/modules/cancellation"
	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/internal/modules/promotions"
	"tasksy/internal/modules/referrals"
	"tasksy/internal/modules/user"
	"tasksy/middleware"
	aws_services "tasksy/pkg"
	"tasksy/pkg/fcm"

	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stripe/stripe-go/v84"
	"gorm.io/gorm"
)

func MakeRouter(db *gorm.DB, appConfig *config.Config, fcmClient *fcm.FCMClient, redisClient *redis.Client) *gin.Engine {
	// nolint:funlen
	router := gin.Default()

	router.Static("/media", "./media")

	s3Client := aws_services.NewS3Client(appConfig)
	notifService := notifications.NewService(db, fcmClient)
	notifHandler := notifications.NewHandler(notifService)
	controllers.SetNotificationService(notifService)
	emailService := email.NewService(db, redisClient)
	controllers.SetEmailService(emailService)

	redisOpt := asynq.RedisClientOpt{
		Addr: appConfig.Redis.Addr,
	}

	queueClient := asynq.NewClient(redisOpt)

	router.Use(func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Length, Content-Type, Authorization")
		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	})

	router.Use(middleware.LoggerMiddleware())
	router.GET("/ping", func(c *gin.Context) {
		settings, _ := payments.GetSystemSettings()
		c.JSON(200, gin.H{"message": "pong", "settings": settings})
	})

	emailHandler := email.NewHandler(emailService)
	emailAdmin := router.Group("/api/v1/admin/email-accounts", middleware.AdminOnly()...)
	{
		emailAdmin.GET("", emailHandler.ListEmailAccounts)
		emailAdmin.POST("", emailHandler.CreateEmailAccount)
		emailAdmin.PUT("/:id", emailHandler.UpdateEmailAccount)
		emailAdmin.DELETE("/:id", emailHandler.DeleteEmailAccount)
		emailAdmin.PUT("/:id/default", emailHandler.SetDefaultEmailAccount)
	}
	emailTemplateAdmin := router.Group("/api/v1/admin/email-templates", middleware.AdminOnly()...)
	{
		emailTemplateAdmin.GET("", emailHandler.ListEmailTemplates)
		emailTemplateAdmin.POST("", emailHandler.CreateEmailTemplate)
		emailTemplateAdmin.PUT("/:id", emailHandler.UpdateEmailTemplate)
		emailTemplateAdmin.DELETE("/:id", emailHandler.DeleteEmailTemplate)
	}
	router.Group("/api/v1/admin", middleware.AdminOnly()...).POST("/email/test", emailHandler.SendTestEmail)

	emailSend := router.Group("/api/v1/email")
	{
		emailSend.POST("/send", emailHandler.SendEmail)
	}

	userService := user.NewService(db, appConfig, s3Client)
	userHandler := user.NewHandler(userService)
	controllers.SetUserService(userService)
	jobPostService := job.NewService(db, s3Client, queueClient, notifService)
	jobPostHandler := job.NewHandler(jobPostService)

	promotionService := promotions.NewService(db)
	promotionHandler := promotions.NewHandler(promotionService)

	disputeService := dispute.NewService(db, notifService, s3Client)
	disputeHandler := dispute.NewHandler(disputeService)

	stripe.Key = appConfig.Stripe.SecretKey

	paymentV3Service := paymentsv3.NewService(db)
	auditHandler := audit.NewHandler(db)
	cancellationHandler := cancellation.NewHandler(cancellation.NewService(db, paymentV3Service, notifService))
	paymentV3Handler := paymentsv3.NewHandler(appConfig, paymentV3Service)

	router.POST("/api/v3/webhooks/stripe/payment", paymentV3Handler.HandleStripeWebhookV3)

	v3Routes := router.Group("/api/v3/payments")
	v3Routes.Use(middleware.AuthMiddleware())
	{
		v3Routes.POST("/intent", paymentV3Handler.HandleCreatePaymentIntent)
		v3Routes.GET("/transactions", paymentV3Handler.HandleListTransactions)
	}

	v3Escrow := router.Group("/api/v3/escrow")
	v3Escrow.Use(middleware.AuthMiddleware())
	{
		v3Escrow.POST("/:id/release", paymentV3Handler.HandleReleaseEscrow)
		v3Escrow.POST("/contracts/:id/release", paymentV3Handler.HandleReleaseContract)
	}

	v3AdminPayouts := router.Group("/api/v3/admin/payouts", middleware.AdminOnly()...)
	{
		v3AdminPayouts.GET("/escrows", paymentV3Handler.HandleAdminListEscrows)
		v3AdminPayouts.POST("/escrows/:id/release", paymentV3Handler.HandleAdminReleaseEscrow)
		v3AdminPayouts.GET("/withdrawals", paymentV3Handler.HandleAdminListWithdrawals)
		v3AdminPayouts.POST("/transactions/:id/refund", paymentV3Handler.HandleRefund)
		v3AdminPayouts.POST("/contracts/:id/refund", paymentV3Handler.HandleAdminRefundContract)
	}

	v3AdminPayments := router.Group("/api/v3/admin/payments", middleware.AdminOnly()...)
	{
		v3AdminPayments.GET("/transactions", paymentV3Handler.HandleAdminListTransactions)
		v3AdminPayments.GET("/transactions/:id", paymentV3Handler.HandleAdminGetTransaction)
		v3AdminPayments.GET("/stats", paymentV3Handler.HandleAdminPaymentStats)
	}

	v3Wallet := router.Group("/api/v3/wallet")
	v3Wallet.Use(middleware.AuthMiddleware())
	{
		v3Wallet.GET("", paymentV3Handler.HandleGetWallet)
		v3Wallet.GET("/payout-balance", paymentV3Handler.HandleGetPayoutBalance)
		v3Wallet.POST("/withdraw", paymentV3Handler.HandleWithdraw)
		v3Wallet.GET("/withdrawals", paymentV3Handler.HandleListWithdrawals)
	}

	v3Bank := router.Group("/api/v3/bank-account")
	v3Bank.Use(middleware.AuthMiddleware())
	{
		v3Bank.GET("", paymentV3Handler.HandleGetBankAccounts)
		v3Bank.POST("", paymentV3Handler.HandleAddBankAccount)
		v3Bank.PUT("/:id", paymentV3Handler.HandleUpdateBankAccount)
		v3Bank.DELETE("/:id", paymentV3Handler.HandleDeleteBankAccount)
	}

	referralHandler := referrals.NewHandler(referrals.NewService(db))
	referralRoutes := router.Group("/api/v1/referrals")
	{
		referralRoutes.GET("/validate/:code", referralHandler.ValidateReferralCode)
	}

	referralProtected := router.Group("/api/v1/referrals")
	referralProtected.Use(middleware.AuthMiddleware())
	{
		referralProtected.POST("/codes", referralHandler.CreateReferralCode)
		referralProtected.GET("/codes/my", referralHandler.GetMyReferralCodes)
		referralProtected.GET("/codes/:id", referralHandler.GetReferralCodeByID)
		referralProtected.PUT("/codes/:id", referralHandler.UpdateReferralCode)
		referralProtected.DELETE("/codes/:id", referralHandler.DeleteReferralCode)
		referralProtected.GET("/my", referralHandler.GetMyReferrals)
		referralProtected.GET("/status", referralHandler.GetMyReferralStatus)
	}

	referralAdmin := router.Group("/api/v1/admin/referrals", middleware.AdminOnly()...)
	{
		referralAdmin.GET("/codes", referralHandler.GetAllReferralCodes)
		referralAdmin.GET("/usages", referralHandler.GetAllReferralUsages)
	}

	router.GET("/api/v1/promotions", promotionHandler.ListActiveOffers)

	promoProtected := router.Group("/api/v1/promotions")
	promoProtected.Use(middleware.AuthMiddleware())
	{
		promoProtected.GET("/my-eligibility", promotionHandler.CheckMyEligibility)
	}

	router.GET("/api/v1/get-settings", controllers.GetSystemSettings)
	adminRoutes := router.Group("/api/v1/admin", middleware.AdminOnly()...)
	{
		adminRoutes.GET("/users", controllers.AdminUserListController)
		adminRoutes.GET("/users/:id", controllers.AdminGetUserController)
		adminRoutes.PUT("/users/:id", controllers.AdminUpdateUserController)
		adminRoutes.DELETE("/users/:id", controllers.AdminDeleteUserController)
		adminRoutes.PUT("/users/:id/password", controllers.AdminChangeUserPasswordController)
		adminRoutes.GET("/users/:id/wallet", controllers.AdminUserWalletController)
		adminRoutes.GET("/audit", auditHandler.List)
		adminRoutes.GET("/audit/export", auditHandler.Export)
		adminRoutes.GET("/users/:id/strikes", cancellationHandler.AdminUserStrikes)
		adminRoutes.POST("/users/:id/restore", cancellationHandler.AdminRestoreUser)
		adminRoutes.GET("/logs", controllers.AdminListLogsController)
		adminRoutes.GET("/jobs", controllers.AdminListJobsController)
		adminRoutes.GET("/jobs/:id", controllers.AdminGetJobDetailController)
		adminRoutes.PUT("/jobs/:id", controllers.AdminUpdateJobController)
		adminRoutes.GET("/job-reports", controllers.AdminListJobReportsController)
		adminRoutes.PUT("/job-reports/:id", controllers.AdminUpdateJobReportController)

		adminRoutes.GET("/settings", controllers.GetSystemSettings)
		adminRoutes.PUT("/settings", controllers.UpdateSystemSettings)
		adminRoutes.GET("/banks", controllers.AdminListBanks)
		adminRoutes.POST("/banks", controllers.AdminCreateBank)
		adminRoutes.PUT("/banks/:id", controllers.AdminUpdateBank)
		adminRoutes.DELETE("/banks/:id", controllers.AdminDeleteBank)
	}

	disputeRoutes := router.Group("/api/v1/disputes")
	disputeRoutes.Use(middleware.AuthMiddleware())
	{
		disputeRoutes.POST("", disputeHandler.CreateDispute)
		disputeRoutes.GET("", disputeHandler.ListMyDisputes)
		disputeRoutes.GET("/:id", disputeHandler.GetDispute)
		disputeRoutes.POST("/:id/comments", disputeHandler.AddComment)
		disputeRoutes.DELETE("/:id/comments/:comment_id", disputeHandler.DeleteComment)
	}

	disputeAdmin := router.Group("/api/v1/admin/disputes", middleware.AdminOnly()...)
	{
		disputeAdmin.GET("", disputeHandler.AdminListDisputes)
		disputeAdmin.GET("/:id", disputeHandler.AdminGetDispute)
		disputeAdmin.GET("/:id/chat", disputeHandler.AdminGetDisputeChat)
		disputeAdmin.PUT("/:id/resolve", disputeHandler.AdminResolveDispute)
		disputeAdmin.POST("/:id/refund", disputeHandler.AdminRefundDispute)
		disputeAdmin.POST("/:id/split", disputeHandler.AdminSplitDispute)
	}

	promoAdmin := router.Group("/api/v1/admin/promotions", middleware.AdminOnly()...)
	{
		promoAdmin.POST("", promotionHandler.CreateOffer)
		promoAdmin.GET("", promotionHandler.ListOffers)
		promoAdmin.PUT("/:id", promotionHandler.UpdateOffer)
		promoAdmin.DELETE("/:id", promotionHandler.DeleteOffer)
	}

	authRoutes := router.Group("/api/auth")
	{

		authRoutes.POST("/user/stripe/connect", userHandler.HandleStripeUserAccount)
		authRoutes.POST("/reset-password", userHandler.ResetUserPassword)
		authRoutes.POST("/register", userHandler.RegisterUser)
		authRoutes.POST("/login", controllers.LoginController)
		authRoutes.POST("/admin/login", controllers.AdminLoginController)
		authRoutes.POST("/user/auth-token", controllers.GetUserAuthToken)
		authRoutes.POST("/verify-user", userHandler.VerifyUser)
		authRoutes.POST("/refresh", controllers.RefreshTokenController)
		authRoutes.POST("/google-auth", controllers.GoogleSignInFirebaseController)
		authRoutes.POST("/apple-auth", controllers.AppleSignInController)
	}

	proposalRoutes := router.Group("/api/proposals")
	proposalRoutes.Use(middleware.AuthMiddleware())
	{
		proposalRoutes.POST("/:id/decision", controllers.ManageProposalDecision)
		proposalRoutes.GET("/:id/payment-summary", paymentV3Handler.GetProposalPaymentDetails)
	}

	jobRoutes := router.Group("/api/job")
	jobRoutes.Use(middleware.AuthMiddleware())
	{
		jobRoutes.POST("/create", jobPostHandler.CreateJobPost)
		jobRoutes.GET("/my", controllers.GetMyJobs)
		jobRoutes.GET("/proposals/my", controllers.GetMyProposals)
		jobRoutes.POST("/send-proposal", controllers.CreateProposal)
		jobRoutes.GET("/:id/contract", controllers.GetContracts)
		jobRoutes.GET("/:id/proposal", controllers.GetJobProposals)
		jobRoutes.POST("/update/:id", controllers.UpdateJob)
		jobRoutes.DELETE("/:id", jobPostHandler.DeleteJobPost)
		jobRoutes.POST("/:id/report", jobPostHandler.ReportJob)
	}

	router.GET("/api/v1/get/system-settings", userHandler.GetSystemSettings)
	publicRoutes := router.Group("/api/v1")
	{
		userGroup := publicRoutes.Group("/user/:id")
		{
			userGroup.GET("/profile", userHandler.GetUserProfile)
			userGroup.GET("/portfolio", userHandler.GetPortfolio)
			userGroup.GET("/certifications", userHandler.GetCertifications)

			protected := userGroup.Use(middleware.AuthMiddleware())
			{
				protected.GET("/feed/preferences", userHandler.GetUserFeedPreferences)
				protected.POST("/feed/preferences", userHandler.UpdateUserFeedPreferences)
				protected.POST("/certifications", userHandler.AddCertification)
				protected.PUT("/certifications", userHandler.UpdateCertification)
				protected.DELETE("/certifications", userHandler.DeleteCertification)
				protected.PUT("portfolio", userHandler.UpdatePortfolio)
				protected.POST("/portfolio", userHandler.AddPortfolio)
				protected.DELETE("/portfolio", userHandler.DeletePortfolio)
				protected.GET("/addresses", userHandler.GetAddresses)
				protected.POST("/addresses", userHandler.AddAddress)
				protected.PUT("/addresses/:addr-id", userHandler.UpdateAddress)
				protected.DELETE("/addresses/:addr-id", userHandler.DeleteAddress)
				protected.POST("/bank-account", userHandler.AddBankAccount)
			}
		}

		publicRoutes.GET("/category/list", controllers.GetCategories)
		publicRoutes.GET("/category/:id", controllers.GetCategoryByID)
		publicRoutes.GET("/job/feed", jobPostHandler.JobFeedHandler)
		publicRoutes.GET("/job/:id", controllers.GetJobDetail)
		publicRoutes.GET("/banks", controllers.ListBanks)

		categoryAdmin := publicRoutes.Group("/category", middleware.AdminOnly()...)
		categoryAdmin.PUT("/update/:id", controllers.UpdateCategory)
		categoryAdmin.PUT("/reorder", controllers.ReorderCategories)
		categoryAdmin.POST("/create", controllers.CreateCategory)
		categoryAdmin.DELETE("/delete/:id", controllers.DeleteCategory)
	}

	protected := router.Group("/")
	protected.Use(middleware.AuthMiddleware())
	{
		protected.GET("/api/jobs/:id/payment-details", paymentV3Handler.GetJobPaymentDetails)
		protected.GET("/api/user/profile", userHandler.GetAuthProfile)
		protected.GET("/api/user/stripe-connect-status", userHandler.GetStripeConnectStatus)
		protected.POST("/api/user/stripe-connect-status", userHandler.SubmitStripeConnectRequirements)
		protected.POST("/api/user/device-token", userHandler.SaveDeviceToken)
		protected.DELETE("/api/user/device-token", userHandler.DeleteDeviceToken)
		protected.POST("/api/user/verify-credentials", userHandler.VerifyUserCredential)
		protected.POST("/api/user/update", userHandler.UpdateProfile)
		protected.POST("/api/user/change-password", userHandler.ChangePassword)
		protected.DELETE("/api/user/account", userHandler.DeleteAccount)
		protected.POST("/api/user/block", userHandler.BlockUser)
		protected.DELETE("/api/user/block/:id", userHandler.UnblockUser)
		protected.GET("/api/user/blocked", userHandler.GetBlockedUsers)
		protected.GET("/api/v1/notifications", notifHandler.ListNotifications)
		protected.GET("/api/v1/notifications/preferences", notifHandler.GetPreferences)
		protected.PUT("/api/v1/notifications/preferences", notifHandler.UpsertPreferences)
		protected.GET("/api/proposals/get-contract", controllers.GetContracts)
		protected.POST("/api/proposals/create-contract", controllers.CreateContract)

		protected.GET("/api/proposals/:id", controllers.GetProposal)
		protected.POST("/api/proposals/:id/withdraw", controllers.WithdrawProposal)
		protected.PUT("/api/proposals/:id", controllers.UpdateProposal)
		protected.DELETE("/api/proposals/:id", controllers.DeleteProposal)

		protected.GET("/api/contracts/list", controllers.GetContracts)
		protected.POST("/api/contracts/:id/complete", controllers.CompleteContract)
		protected.GET("/api/contracts/:id/cancel-preview", cancellationHandler.Preview)
		protected.POST("/api/contracts/:id/cancel", cancellationHandler.Cancel)
		protected.POST("/api/contracts/:id/review", controllers.AddReview)
	}

	chatRepo := chat.NewRepository(db)
	chatService := chat.NewService(chatRepo, appConfig, notifService, db)
	chatHandler := chat.NewHandler(chatService)

	chatGroup := router.Group("/chat")
	chatGroup.GET("/chat/ws", chatHandler.WSHandler)
	chatProtected := chatGroup.Group("/")
	chatProtected.Use(middleware.AuthMiddleware())
	{
		chatProtected.GET("/inbox", chatHandler.GetInbox)
		chatProtected.GET("/inbox/search", chatHandler.SearchInbox)
		chatProtected.GET("/search", chatHandler.SearchMessages)
		chatProtected.POST("/init", chatHandler.InitiateChat)
		chatProtected.GET("/:id/history", chatHandler.GetChatHistory)
		chatProtected.GET("/:id/unread", chatHandler.GetUnreadMessages)
		chatProtected.POST("/:id/read", chatHandler.MarkConversationRead)
		chatProtected.POST("/:id/message", chatHandler.SendMessage)
	}

	startAutoRelease(db, appConfig, emailService, notifService)

	return router
}
