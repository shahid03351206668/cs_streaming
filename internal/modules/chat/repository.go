package chat

import (
	"errors"
	"tasksy/models"
	"tasksy/pkg/logger"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

type Repository interface {
	CreateConversation(participants []string, jobID string) (*models.ChatConversation, error)
	FindPrivateChat(userA, userB, jobID string) (*models.ChatConversation, error)
	FindOrCreatePrivateChat(userA, userB, jobID string) (*models.ChatConversation, error)
	GetUserConversations(userID string) ([]models.ChatConversation, error)
	SaveMessage(msg *models.ChatMessage) error
	GetHistory(conversationID string, limit, offset int) ([]models.ChatMessage, error)
	GetParticipantIDs(conversationID string) ([]string, error) // <--- Add this
	GetUserByID(userID string) (*models.User, error)
	IsUserParticipant(conversationID, userID string) (bool, error)
	IncrementUnreadCount(conversationID, senderID string) error
	MarkConversationRead(conversationID, userID string) (int64, error)
	GetUnreadMessages(conversationID, userID string, limit, offset int) ([]models.ChatMessage, error)
	GetDeviceTokensByUserID(userID string) ([]string, error)
	SearchMessages(userID, query, conversationID string, limit, offset int) ([]models.ChatMessage, int64, error)
	SearchConversations(userID, query string) ([]models.ChatConversation, error)
}

type chatRepository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) Repository {
	return &chatRepository{db: db}
}

func (r *chatRepository) GetUserByID(id string) (*models.User, error) {
	var user models.User
	err := r.db.Where("id = ?", id).First(&user).Error

	if err != nil {
		return nil, err
	}

	return &user, nil

}

func (r *chatRepository) GetParticipantIDs(conversationID string) ([]string, error) {
	var userIDs []string
	err := r.db.Model(&models.ChatParticipant{}).
		Where("conversation_id = ?", conversationID).
		Pluck("user_id", &userIDs).Error
	return userIDs, err
}

func (r *chatRepository) GetHistory(conversationID string, limit, offset int) ([]models.ChatMessage, error) {
	var msgs []models.ChatMessage

	err := r.db.Where("conversation_id = ?", conversationID).
		Preload("Attachments").
		Preload("Sender").
		Order("created_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&msgs).Error

	return msgs, err

}

func (r *chatRepository) GetUnreadMessages(conversationID, userID string, limit, offset int) ([]models.ChatMessage, error) {
	var msgs []models.ChatMessage
	err := r.db.
		Where("conversation_id = ? AND sender_id <> ? AND is_read = ?", conversationID, userID, false).
		Preload("Attachments").
		Preload("Sender").
		Order("created_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&msgs).Error
	return msgs, err
}

func (r *chatRepository) SearchMessages(userID, query, conversationID string, limit, offset int) ([]models.ChatMessage, int64, error) {
	base := r.db.Model(&models.ChatMessage{}).
		Joins("JOIN chat_participants cp ON cp.conversation_id = chat_message.conversation_id AND cp.user_id = ?", userID).
		Where("chat_message.content ILIKE ?", "%"+query+"%")

	if conversationID != "" {
		base = base.Where("chat_message.conversation_id = ?", conversationID)
	}

	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var msgs []models.ChatMessage
	err := base.
		Preload("Sender").
		Preload("Attachments").
		Order("chat_message.created_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&msgs).Error

	return msgs, total, err
}

func (r *chatRepository) IsUserParticipant(conversationID, userID string) (bool, error) {
	var count int64
	err := r.db.Model(&models.ChatParticipant{}).
		Where("conversation_id = ? AND user_id = ?", conversationID, userID).
		Count(&count).Error
	return count > 0, err
}

func (r *chatRepository) IncrementUnreadCount(conversationID, senderID string) error {
	return r.db.Model(&models.ChatParticipant{}).
		Where("conversation_id = ? AND user_id <> ?", conversationID, senderID).
		UpdateColumn("unread_count", gorm.Expr("unread_count + ?", 1)).Error
}

func (r *chatRepository) MarkConversationRead(conversationID, userID string) (int64, error) {
	tx := r.db.Begin()

	msgRes := tx.Model(&models.ChatMessage{}).
		Where("conversation_id = ? AND sender_id <> ? AND is_read = ?", conversationID, userID, false).
		Update("is_read", true)
	if msgRes.Error != nil {
		tx.Rollback()
		return 0, msgRes.Error
	}

	if err := tx.Model(&models.ChatParticipant{}).
		Where("conversation_id = ? AND user_id = ?", conversationID, userID).
		Update("unread_count", 0).Error; err != nil {
		tx.Rollback()
		return 0, err
	}

	if err := tx.Commit().Error; err != nil {
		return 0, err
	}

	return msgRes.RowsAffected, nil
}

func (r *chatRepository) GetDeviceTokensByUserID(userID string) ([]string, error) {
	var tokens []string
	err := r.db.Model(&models.DeviceToken{}).Where("user_id = ?", userID).Pluck("token", &tokens).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []string{}, nil
	}
	return tokens, err
}

func (r *chatRepository) CreateConversation(participants []string, jobID string) (*models.ChatConversation, error) {
	tx := r.db.Begin()

	logger.Log.Info("creating conversation", zap.Strings("participants", participants), zap.String("job_id", jobID))

	chat := models.ChatConversation{LastSentAt: time.Now(), JobPostID: jobID}

	if err := tx.Create(&chat).Error; err != nil {
		tx.Rollback()
		return nil, err
	}

	for _, uid := range participants {
		err := tx.Create(&models.ChatParticipant{
			ConversationID: chat.ID, UserID: uid, JoinedAt: time.Now(),
		}).Error

		if err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	return &chat, tx.Commit().Error
}

// findPrivateChat looks for the chat between two users about one job.
// If older duplicates exist, it prefers the one that has messages, then the most recently active.
func findPrivateChat(db *gorm.DB, userA, userB, jobID string) (*models.ChatConversation, error) {
	var chat models.ChatConversation
	query := `
		SELECT c.* FROM chat_conversation c
		JOIN chat_participants p1 ON c.id = p1.conversation_id AND p1.user_id = ?
		JOIN chat_participants p2 ON c.id = p2.conversation_id AND p2.user_id = ?
		WHERE c.job_post_id = ? AND c.deleted_at IS NULL
		ORDER BY (c.last_message <> '') DESC, c.last_sent_at DESC, c.created_at ASC
		LIMIT 1`

	if err := db.Raw(query, userA, userB, jobID).Scan(&chat).Error; err != nil {
		return nil, err
	}
	if chat.ID == "" {
		return nil, gorm.ErrRecordNotFound
	}
	return &chat, nil
}

func (r *chatRepository) FindPrivateChat(userA, userB, jobID string) (*models.ChatConversation, error) {
	return findPrivateChat(r.db, userA, userB, jobID)
}

// FindOrCreatePrivateChat returns the one chat for this pair of users and job, creating it only
// if none exists. A database lock per pair+job stops two simultaneous requests creating two chats.
func (r *chatRepository) FindOrCreatePrivateChat(userA, userB, jobID string) (*models.ChatConversation, error) {
	a, b := userA, userB
	if a > b {
		a, b = b, a
	}
	var result *models.ChatConversation
	err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", a+"|"+b+"|"+jobID).Error; err != nil {
			return err
		}
		existing, err := findPrivateChat(tx, userA, userB, jobID)
		if err == nil {
			result = existing
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		chat := models.ChatConversation{LastSentAt: time.Now(), JobPostID: jobID}
		if err := tx.Create(&chat).Error; err != nil {
			return err
		}
		for _, uid := range []string{userA, userB} {
			if err := tx.Create(&models.ChatParticipant{
				ConversationID: chat.ID, UserID: uid, JoinedAt: time.Now(),
			}).Error; err != nil {
				return err
			}
		}
		result = &chat
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (r *chatRepository) SearchConversations(userID, query string) ([]models.ChatConversation, error) {
	like := "%" + query + "%"
	var chats []models.ChatConversation
	err := r.db.
		Table("chat_conversation").
		Joins("JOIN chat_participants cp ON cp.conversation_id = chat_conversation.id").
		Where("cp.user_id = ?", userID).
		Where(`chat_conversation.id NOT IN (
			SELECT cp2.conversation_id FROM chat_participants cp2
			WHERE cp2.user_id <> ? AND cp2.user_id IN (
				SELECT blocked_id FROM user_blocks WHERE blocker_id = ?
				UNION
				SELECT blocker_id FROM user_blocks WHERE blocked_id = ?
			)
		)`, userID, userID, userID).
		Where(`(
			chat_conversation.last_message ILIKE ?
			OR EXISTS (
				SELECT 1 FROM chat_participants cp3
				JOIN users u ON u.id = cp3.user_id
				WHERE cp3.conversation_id = chat_conversation.id AND cp3.user_id <> ?
				AND (u.first_name ILIKE ? OR u.last_name ILIKE ?)
			)
			OR EXISTS (
				SELECT 1 FROM job_posts jp
				WHERE jp.id = chat_conversation.job_post_id AND jp.title ILIKE ?
			)
		)`, like, userID, like, like, like).
		Preload("Participants").
		Preload("Participants.User").
		Preload("JobPost").
		Preload("JobPost.CreatedBy").
		Order("last_sent_at DESC").
		Find(&chats).Error

	return chats, err
}

func (r *chatRepository) SaveMessage(msg *models.ChatMessage) error {
	tx := r.db.Begin()
	if err := tx.Create(msg).Error; err != nil {
		tx.Rollback()
		return err
	}
	// Update Conversation Last Message
	err := tx.Model(&models.ChatConversation{}).Where("id = ?", msg.ConversationID).
		Updates(map[string]interface{}{
			"last_message": msg.Content, "last_sent_at": time.Now(),
		}).Error
	if err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit().Error
}

func (r *chatRepository) GetUserConversations(userID string) ([]models.ChatConversation, error) {
	var chats []models.ChatConversation
	err := r.db.
		Table("chat_conversation"). // Use explicit table name
		Joins("JOIN chat_participants cp ON cp.conversation_id = chat_conversation.id").
		Where("cp.user_id = ?", userID).
		Where(`chat_conversation.id NOT IN (
			SELECT cp2.conversation_id FROM chat_participants cp2
			WHERE cp2.user_id <> ? AND cp2.user_id IN (
				SELECT blocked_id FROM user_blocks WHERE blocker_id = ?
				UNION
				SELECT blocker_id FROM user_blocks WHERE blocked_id = ?
			)
		)`, userID, userID, userID).
		Preload("Participants").
		Preload("Participants.User").
		Preload("JobPost").
		Preload("JobPost.CreatedBy").
		Order("last_sent_at DESC").
		Find(&chats).Error

	return chats, err
}
