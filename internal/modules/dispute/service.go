package dispute

import (
	"context"
	"errors"
	"mime/multipart"
	"path/filepath"
	"strings"
	"tasksy/internal/modules/audit"
	"time"

	"tasksy/internal/modules/notifications"
	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/models"
	aws_services "tasksy/pkg"
	"tasksy/pkg/logger"

	"github.com/shopspring/decimal"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

type UserProfileObject struct {
	ID          string `json:"id"`
	FirstName   string `json:"first_name"`
	LastName    string `json:"last_name"`
	Email       string `json:"email"`
	PhoneNumber string `json:"phone_no"`
	Photo       string `json:"photo"`
}

type JobPostObject struct {
	ID          string          `json:"id"`
	Category    models.Category `json:"category"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Budget      float64         `json:"budget"`
	OpenBudget  bool            `json:"open_budget"`
	Address     string          `json:"address"`
	Status      string          `json:"status"`
}

type ContractObject struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type DisputeVal struct {
	ID          string             `json:"id"`
	JobPost     JobPostObject      `json:"job_post"`
	ContractID  string             `json:"contract_id"`
	FiledByRole string             `json:"filed_by_role"`
	Reason      string             `json:"reason"`
	Description string             `json:"description"`
	Status      string             `json:"status"`
	Resolution  string             `json:"resolution,omitempty"`
	ResolvedAt  *time.Time         `json:"resolved_at,omitempty"`
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
	FiledBy     UserProfileObject  `json:"filed_by"`
	ResolvedBy  *UserProfileObject `json:"resolved_by,omitempty"`
	Contract    ContractObject     `json:"contract"`
	Attachments []models.File      `json:"attachments"`
	Comments    []CommentVal       `json:"comments"`
}

func toDisputeVal(d models.Dispute) DisputeVal {
	filer := UserProfileObject{
		ID:          d.FiledBy.ID,
		FirstName:   d.FiledBy.FirstName,
		LastName:    d.FiledBy.LastName,
		Email:       d.FiledBy.Email,
		PhoneNumber: d.FiledBy.PhoneNumber,
		Photo:       d.FiledBy.ProfilePhoto,
	}

	contract := ContractObject{
		ID:     d.ContractID,
		Title:  d.Contract.Title,
		Status: d.Contract.Status,
	}
	var jobPost JobPostObject

	if d.Contract.JobPost.ID != "" {
		jobPost = JobPostObject{
			ID:          d.Contract.JobPost.ID,
			Category:    d.Contract.JobPost.Category,
			Title:       d.Contract.JobPost.Title,
			Description: d.Contract.JobPost.Description,
			Budget:      d.Contract.JobPost.Budget,
			OpenBudget:  d.Contract.JobPost.OpenBudget,
			Address:     d.Contract.JobPost.Address,
			Status:      d.Contract.JobPost.Status,
		}
	}

	attachments := d.Attachments
	if attachments == nil {
		attachments = []models.File{}
	}

	val := DisputeVal{
		ID:          d.ID,
		ContractID:  d.ContractID,
		FiledByRole: d.FiledByRole,
		Reason:      d.Reason,
		Description: d.Description,
		JobPost:     jobPost,
		Status:      d.Status,
		Resolution:  d.Resolution,
		ResolvedAt:  d.ResolvedAt,
		CreatedAt:   d.CreatedAt,
		UpdatedAt:   d.UpdatedAt,
		FiledBy:     filer,
		Contract:    contract,
		Attachments: attachments,
		Comments:    toCommentVals(d.Comments),
	}

	if d.ResolvedBy != nil {
		rv := UserProfileObject{
			ID:          d.ResolvedBy.ID,
			FirstName:   d.ResolvedBy.FirstName,
			LastName:    d.ResolvedBy.LastName,
			Email:       d.ResolvedBy.Email,
			PhoneNumber: d.ResolvedBy.PhoneNumber,
			Photo:       d.ResolvedBy.ProfilePhoto,
		}
		val.ResolvedBy = &rv
	}

	return val
}

const entityType = "disputes"

type Service struct {
	db       *gorm.DB
	notif    *notifications.Service
	s3Client *aws_services.S3Client
	payments *paymentsv3.Service
}

func NewService(db *gorm.DB, notif *notifications.Service, s3Client *aws_services.S3Client) *Service {
	return &Service{db: db, notif: notif, s3Client: s3Client, payments: paymentsv3.NewService(db)}
}

func (s *Service) CreateDispute(
	contractID, filedByID, reason, description string,
	files []*multipart.FileHeader,
) (*DisputeVal, error) {
	var contract models.Contract
	if err := s.db.First(&contract, "id = ?", contractID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("contract not found")
		}
		return nil, err
	}

	if contract.ClientID != filedByID && contract.FreelancerID != filedByID {
		return nil, errors.New("you are not a party to this contract")
	}

	filedByRole := "client"
	if filedByID == contract.FreelancerID {
		filedByRole = "freelancer"
	}

	var existing int64
	s.db.Model(&models.Dispute{}).
		Where("contract_id = ? AND filed_by_id = ? AND status = ?", contractID, filedByID, models.DisputeStatusOpen).
		Count(&existing)
	if existing > 0 {
		return nil, errors.New("you already have an open dispute for this contract")
	}

	dispute := models.Dispute{
		ContractID:  contractID,
		FiledByID:   filedByID,
		FiledByRole: filedByRole,
		Reason:      reason,
		Description: description,
		Status:      models.DisputeStatusOpen,
	}

	tx := s.db.Begin()
	if err := tx.Create(&dispute).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Model(&models.Contract{}).Where("id = ?", contractID).
		Update("status", models.ContractStatusDisputed).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit().Error; err != nil {
		return nil, err
	}

	if len(files) > 0 && s.s3Client != nil {
		for _, fh := range files {
			f, err := fh.Open()
			if err != nil {
				logger.Log.Warn("dispute attachment open failed", zap.String("file", fh.Filename), zap.Error(err))
				continue
			}
			contentType := fh.Header.Get("Content-Type")
			if contentType == "" {
				contentType = mimeFromName(fh.Filename)
			}
			url, objectKey, err := s.s3Client.UploadFile(f, fh.Filename, contentType, "", "")
			f.Close()
			if err != nil {
				logger.Log.Warn("dispute attachment upload failed", zap.String("file", fh.Filename), zap.Error(err))
				continue
			}
			att := models.File{
				URL:        url,
				FileName:   fh.Filename,
				FileSize:   fh.Size,
				FileType:   contentType,
				ObjectKey:  objectKey,
				EntityID:   dispute.ID,
				EntityType: entityType,
			}
			if err := s.db.Create(&att).Error; err != nil {
				logger.Log.Warn("dispute attachment db save failed", zap.String("file", fh.Filename), zap.Error(err))
			}
		}
	}

	attachmentNames := []string{}
	{
		var atts []models.File
		s.db.Where("entity_id = ? AND entity_type = ?", dispute.ID, entityType).Find(&atts)
		for _, a := range atts {
			attachmentNames = append(attachmentNames, a.FileName)
		}
	}
	audit.Record(s.db, audit.Event{
		Type: "dispute.raised", ActorID: filedByID, ActorRole: filedByRole,
		ContractID: contractID, DisputeID: dispute.ID, Detail: reason,
		Meta: map[string]any{"description": description, "attachments": attachmentNames},
	})

	s.db.
		Preload("FiledBy").
		Preload("Contract").
		Preload("Contract.JobPost").
		Preload("Contract.JobPost.Category").
		Preload("Attachments", "entity_type = ?", entityType).
		Preload("Comments", preloadComments).
		First(&dispute, "id = ?", dispute.ID)

	go func() {
		if s.notif == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		otherPartyID := contract.FreelancerID
		if filedByID == contract.FreelancerID {
			otherPartyID = contract.ClientID
		}
		if err := s.notif.NotifyDisputeCreated(ctx, otherPartyID, contract.Title, dispute.ID, contractID); err != nil {
			logger.Log.Warn("failed to notify dispute created",
				zap.String("dispute_id", dispute.ID), zap.Error(err))
		}
	}()

	val := toDisputeVal(dispute)
	return &val, nil
}

func (s *Service) ListMyDisputes(userID string, page, limit int, status string) ([]DisputeVal, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 50 {
		limit = 10
	}

	query := s.db.Model(&models.Dispute{}).
		Joins("JOIN contracts ON contracts.id = disputes.contract_id").
		Where("disputes.filed_by_id = ? OR contracts.client_id = ? OR contracts.freelancer_id = ?",
			userID, userID, userID)
	if status != "" {
		query = query.Where("disputes.status = ?", status)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var disputes []models.Dispute
	offset := (page - 1) * limit
	if err := query.
		Preload("FiledBy").
		Preload("Contract").
		Preload("Contract.JobPost").
		Preload("Contract.JobPost.Category").
		Preload("Attachments", "entity_type = ?", entityType).
		Preload("Comments", preloadComments).
		Order("disputes.created_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&disputes).Error; err != nil {
		return nil, 0, err
	}

	result := make([]DisputeVal, 0, len(disputes))
	for _, d := range disputes {
		result = append(result, toDisputeVal(d))
	}
	return result, total, nil
}

func (s *Service) GetDispute(id, userID string) (*DisputeVal, error) {
	var dispute models.Dispute
	err := s.db.
		Preload("FiledBy").
		Preload("Contract").
		Preload("Contract.JobPost").
		Preload("Contract.JobPost.Category").
		Preload("ResolvedBy").
		Preload("Attachments", "entity_type = ?", entityType).
		Preload("Comments", preloadComments).
		First(&dispute, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("dispute not found")
		}
		return nil, err
	}

	c := dispute.Contract
	if c.ClientID != userID && c.FreelancerID != userID && dispute.FiledByID != userID {
		return nil, errors.New("access denied")
	}

	val := toDisputeVal(dispute)
	return &val, nil
}

func (s *Service) AdminGetDispute(id string) (*models.Dispute, error) {
	var dispute models.Dispute
	err := s.db.
		Preload("FiledBy").
		Preload("Contract").
		Preload("Contract.Client").
		Preload("Contract.Freelancer").
		Preload("ResolvedBy").
		Preload("Attachments", "entity_type = ?", entityType).
		Preload("Comments", preloadComments).
		First(&dispute, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("dispute not found")
		}
		return nil, err
	}
	return &dispute, nil
}

// AdminGetDisputeChat returns the chat between the contract's client and
// freelancer for the job, oldest message first. found is false when the two
// never started a conversation.
func (s *Service) AdminGetDisputeChat(id string) (messages []models.ChatMessage, found bool, err error) {
	var dispute models.Dispute
	if err := s.db.Preload("Contract").First(&dispute, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, errors.New("dispute not found")
		}
		return nil, false, err
	}
	c := dispute.Contract

	var conv models.ChatConversation
	err = s.db.Raw(`
		SELECT c.* FROM chat_conversation c
		JOIN chat_participants p1 ON c.id = p1.conversation_id AND p1.user_id = ?
		JOIN chat_participants p2 ON c.id = p2.conversation_id AND p2.user_id = ?
		WHERE c.job_post_id = ? AND c.deleted_at IS NULL
		ORDER BY c.created_at ASC
		LIMIT 1`, c.ClientID, c.FreelancerID, c.JobPostID).Scan(&conv).Error
	if err != nil {
		return nil, false, err
	}
	if conv.ID == "" {
		return nil, false, nil
	}

	err = s.db.Where("conversation_id = ?", conv.ID).
		Preload("Sender").
		Preload("Attachments").
		Order("created_at ASC").
		Find(&messages).Error
	return messages, true, err
}

func (s *Service) AdminListDisputes(page, limit int, status, contractID string) ([]models.Dispute, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}

	query := s.db.Model(&models.Dispute{})
	if status != "" {
		query = query.Where("status = ?", status)
	}
	if contractID != "" {
		query = query.Where("contract_id = ?", contractID)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var disputes []models.Dispute
	offset := (page - 1) * limit
	err := query.
		Preload("FiledBy").
		Preload("Contract").
		Preload("ResolvedBy").
		Preload("Attachments", "entity_type = ?", entityType).
		Preload("Comments", preloadComments).
		Order("created_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&disputes).Error

	return disputes, total, err
}

var ErrInvalidOutcome = errors.New("outcome must be one of: none, freelancer, client")

// outcome "freelancer" pays out and completes the job, "client" refunds and cancels it, "none" only reopens the contract; money moves first so a failure leaves the dispute open.
func (s *Service) AdminResolveDispute(id, resolvedByID, resolution, outcome string, refundFees bool) (*models.Dispute, error) {
	return s.resolve(id, resolvedByID, resolution, outcome, refundFees, nil, nil)
}

// AdminRefundDispute pays a custom amount to the client (refund) or, when recipient is
// "freelancer", to the freelancer, and resolves the dispute in that party's favour.
func (s *Service) AdminRefundDispute(id, adminID, reason string, amount *decimal.Decimal, recipient string) (*models.Dispute, error) {
	if recipient == "freelancer" {
		if amount == nil {
			return nil, errors.New("an amount is required when paying the freelancer")
		}
		return s.resolve(id, adminID, reason, models.DisputeOutcomeFreelancer, false, amount, nil)
	}
	return s.resolve(id, adminID, reason, models.DisputeOutcomeClient, true, amount, nil)
}

// AdminSplitDispute divides the held payment (paid minus fees and charges) between the two
// parties: clientPercent to the client, the rest to the freelancer.
func (s *Service) AdminSplitDispute(id, adminID, reason string, clientPercent decimal.Decimal) (*models.Dispute, error) {
	outcome := models.DisputeOutcomeFreelancer
	if clientPercent.GreaterThan(decimal.NewFromInt(50)) {
		outcome = models.DisputeOutcomeClient
	}
	return s.resolve(id, adminID, reason, outcome, false, nil, &clientPercent)
}

func (s *Service) resolve(id, resolvedByID, resolution, outcome string, refundFees bool, amount *decimal.Decimal, splitClientPercent *decimal.Decimal) (*models.Dispute, error) {
	if outcome == "" {
		outcome = models.DisputeOutcomeNone
	}
	switch outcome {
	case models.DisputeOutcomeNone, models.DisputeOutcomeFreelancer, models.DisputeOutcomeClient:
	default:
		return nil, ErrInvalidOutcome
	}

	var dispute models.Dispute
	if err := s.db.Preload("Contract").First(&dispute, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("dispute not found")
		}
		return nil, err
	}
	if dispute.Status == models.DisputeStatusResolved {
		return nil, errors.New("dispute is already resolved")
	}

	var payoutAction string
	var err error
	if splitClientPercent != nil {
		payoutAction, err = s.payments.SettleDisputeSplit(dispute.ContractID, resolvedByID, resolution, *splitClientPercent)
	} else {
		payoutAction, err = s.payments.SettleDispute(dispute.ContractID, resolvedByID, resolution, outcome, refundFees, amount)
	}
	if err != nil {
		return nil, err
	}

	now := time.Now()
	tx := s.db.Begin()
	updates := map[string]any{
		"status":         models.DisputeStatusResolved,
		"resolved_by_id": resolvedByID,
		"resolution":     resolution,
		"resolved_at":    now,
		"outcome":        outcome,
		"refund_fees":    refundFees,
		"payout_action":  payoutAction,
	}
	if err := tx.Model(&dispute).Updates(updates).Error; err != nil {
		tx.Rollback()
		return nil, err
	}

	contractOutcome := outcome
	if splitClientPercent != nil {
		// The payment is fully settled either way, so the contract ends as completed.
		contractOutcome = models.DisputeOutcomeFreelancer
	}
	if err := applyContractOutcome(tx, &dispute, contractOutcome, now); err != nil {
		tx.Rollback()
		return nil, err
	}

	if err := tx.Commit().Error; err != nil {
		return nil, err
	}

	meta := map[string]any{"outcome": outcome, "payout_action": payoutAction, "remarks": resolution, "refund_fees": refundFees}
	if amount != nil {
		meta["custom_amount"] = amount.StringFixed(2)
	}
	if splitClientPercent != nil {
		meta["client_percent"] = splitClientPercent.String()
	}
	audit.Record(s.db, audit.Event{
		Type: "dispute.resolved", ActorID: resolvedByID, ActorRole: "admin",
		ContractID: dispute.ContractID, DisputeID: dispute.ID,
		Detail: decisionText(payoutAction, outcome) + " Admin remarks: " + resolution,
		Meta:   meta,
	})

	s.db.
		Preload("FiledBy").
		Preload("Contract").
		Preload("ResolvedBy").
		Preload("Attachments", "entity_type = ?", entityType).
		Preload("Comments", preloadComments).
		First(&dispute, "id = ?", id)

	go func() {
		if s.notif == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c := dispute.Contract
		_ = s.notif.NotifyDisputeResolved(ctx, c.ClientID, c.Title, dispute.ID, c.ID)
		_ = s.notif.NotifyDisputeResolved(ctx, c.FreelancerID, c.Title, dispute.ID, c.ID)
	}()

	return &dispute, nil
}

// decisionText says in plain words what an admin's decision did with the money.
func decisionText(payoutAction, outcome string) string {
	labels := map[string]string{
		"refunded_in_full":        "The client was refunded in full.",
		"refunded_excluding_fees": "The client was refunded the job amount; the fees were kept as a penalty.",
		"refunded_custom_amount":  "The client was refunded a custom amount.",
		"already_refunded":        "The client had already been refunded.",
		"released_to_freelancer":  "The payment was released to the freelancer.",
		"released_custom_amount":  "A custom amount was paid to the freelancer.",
		"already_released":        "The payment had already been released to the freelancer.",
		"split_payment":           "The payment was split between the client and the freelancer.",
		"none":                    "No money moved; the contract was reopened.",
	}
	if l, ok := labels[payoutAction]; ok {
		return l
	}
	return "Outcome: " + outcome + "."
}

func applyContractOutcome(tx *gorm.DB, dispute *models.Dispute, outcome string, now time.Time) error {
	switch outcome {
	case models.DisputeOutcomeFreelancer:
		if err := tx.Model(&models.Contract{}).Where("id = ?", dispute.ContractID).Updates(map[string]any{
			"status":               models.ContractStatusCompleted,
			"client_completed":     true,
			"freelancer_completed": true,
			"completed_at":         now,
		}).Error; err != nil {
			return err
		}
		return tx.Model(&models.JobPost{}).Where("id = ?", dispute.Contract.JobPostID).
			Update("status", models.JobStatusCompleted).Error

	case models.DisputeOutcomeClient:
		if err := tx.Model(&models.Contract{}).Where("id = ?", dispute.ContractID).
			Update("status", models.ContractStatusCancelled).Error; err != nil {
			return err
		}
		return tx.Model(&models.JobPost{}).Where("id = ?", dispute.Contract.JobPostID).
			Update("status", models.JobStatusCancelled).Error
	}

	var openCount int64
	tx.Model(&models.Dispute{}).
		Where("contract_id = ? AND status = ? AND id != ?", dispute.ContractID, models.DisputeStatusOpen, dispute.ID).
		Count(&openCount)
	if openCount == 0 {
		return tx.Model(&models.Contract{}).Where("id = ?", dispute.ContractID).
			Update("status", models.ContractStatusActive).Error
	}
	return nil
}

func mimeFromName(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".pdf":
		return "application/pdf"
	case ".doc":
		return "application/msword"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".zip":
		return "application/zip"
	case ".mp4":
		return "video/mp4"
	default:
		return "application/octet-stream"
	}
}

func (s *Service) PaymentSummary(contractID string) (*paymentsv3.DisputePayment, error) {
	return s.payments.DisputePaymentSummary(contractID)
}
