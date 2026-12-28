package dispute

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"tasksy/internal/modules/audit"
	"time"
	"unicode/utf8"

	"tasksy/models"
	"tasksy/pkg/logger"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

const (
	MaxCommentChars     = 2000
	MaxImageBytes       = 10 << 20
	MaxVideoBytes       = 50 << 20
	MaxCommentsPerUser  = 100 // per dispute, so one party can't flood the case
	commentOrder        = "created_at ASC, id ASC"
	maxCommentUploadMem = MaxVideoBytes + (1 << 20) // media plus form fields
)

var (
	ErrDisputeNotFound  = errors.New("dispute not found")
	ErrAccessDenied     = errors.New("access denied")
	ErrDisputeClosed    = errors.New("this dispute is no longer open")
	ErrEmptyComment     = errors.New("add some text or an image or video")
	ErrCommentTooLong   = errors.New("comment text is too long (max 2000 characters)")
	ErrUnsupportedMedia = errors.New("only JPEG, PNG, WebP or GIF images and MP4 or MOV videos are allowed")
	ErrMediaTooLarge    = errors.New("file is too large (images max 10 MB, videos max 50 MB)")
	ErrUploadFailed     = errors.New("could not upload the file, try again")
	ErrTooManyComments  = errors.New("comment limit reached for this dispute")
	ErrCommentNotFound  = errors.New("comment not found")
	ErrNotCommentAuthor = errors.New("you can only delete your own comments")
)

// CommentUser is the author as shown on a comment: no contact details.
type CommentUser struct {
	ID        string `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Photo     string `json:"photo"`
}

// CommentVal is a comment as the API returns it.
type CommentVal struct {
	ID        string      `json:"id"`
	DisputeID string      `json:"dispute_id"`
	User      CommentUser `json:"user"`
	Role      string      `json:"role"`
	Type      string      `json:"type"` // text, image or video
	Text      string      `json:"text"`
	URL       string      `json:"url,omitempty"`
	FileName  string      `json:"file_name,omitempty"`
	FileSize  int64       `json:"file_size,omitempty"`
	MediaType string      `json:"media_type,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
}

func toCommentVal(c models.DisputeComment) CommentVal {
	return CommentVal{
		ID:        c.ID,
		DisputeID: c.DisputeID,
		User:      CommentUser{ID: c.UserID, FirstName: c.User.FirstName, LastName: c.User.LastName, Photo: c.User.ProfilePhoto},
		Role:      c.Role,
		Type:      c.Type,
		Text:      c.Text,
		URL:       c.URL,
		FileName:  c.FileName,
		FileSize:  c.FileSize,
		MediaType: c.MediaType,
		CreatedAt: c.CreatedAt,
	}
}

func toCommentVals(list []models.DisputeComment) []CommentVal {
	out := make([]CommentVal, 0, len(list))
	for _, c := range list {
		out = append(out, toCommentVal(c))
	}
	return out
}

// preloadComments loads comments oldest first, with their authors.
func preloadComments(db *gorm.DB) *gorm.DB {
	return db.Order(commentOrder).Preload("User")
}

// mediaKind says what an upload really is, from its bytes rather than its
// declared type, which the client controls.
func mediaKind(head []byte) (kind, contentType string) {
	ct := http.DetectContentType(head)
	switch ct {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return models.DisputeCommentImage, ct
	}
	// MP4 and MOV start with a box size, then "ftyp" and a brand.
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		if string(head[8:12]) == "qt  " {
			return models.DisputeCommentVideo, "video/quicktime"
		}
		return models.DisputeCommentVideo, "video/mp4"
	}
	return "", ""
}

func sniff(f multipart.File) ([]byte, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return head[:n], nil
}

// AddComment adds text, an image or a video (optionally with a caption) to an
// open dispute. Only the two parties to the contract may comment.
func (s *Service) AddComment(disputeID, userID, text string, file *multipart.FileHeader) (*CommentVal, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > MaxCommentChars {
		return nil, ErrCommentTooLong
	}
	if text == "" && file == nil {
		return nil, ErrEmptyComment
	}

	var d models.Dispute
	if err := s.db.Preload("Contract").First(&d, "id = ?", disputeID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrDisputeNotFound
		}
		return nil, err
	}
	role := ""
	switch userID {
	case d.Contract.ClientID:
		role = "client"
	case d.Contract.FreelancerID:
		role = "freelancer"
	default:
		return nil, ErrAccessDenied
	}
	if d.Status != models.DisputeStatusOpen {
		return nil, ErrDisputeClosed
	}

	var mine int64
	s.db.Model(&models.DisputeComment{}).Where("dispute_id = ? AND user_id = ?", disputeID, userID).Count(&mine)
	if mine >= MaxCommentsPerUser {
		return nil, ErrTooManyComments
	}

	c := models.DisputeComment{DisputeID: disputeID, UserID: userID, Role: role, Type: models.DisputeCommentText, Text: text}

	if file != nil {
		f, err := file.Open()
		if err != nil {
			return nil, ErrUnsupportedMedia
		}
		defer f.Close()
		head, err := sniff(f)
		if err != nil {
			return nil, ErrUnsupportedMedia
		}
		kind, contentType := mediaKind(head)
		if kind == "" {
			return nil, ErrUnsupportedMedia
		}
		limit := int64(MaxImageBytes)
		if kind == models.DisputeCommentVideo {
			limit = MaxVideoBytes
		}
		if file.Size > limit {
			return nil, ErrMediaTooLarge
		}
		if s.s3Client == nil {
			return nil, ErrUploadFailed
		}
		name := filepath.Base(file.Filename)
		url, key, err := s.s3Client.UploadFile(f, name, contentType, "", "") // f is seekable: S3 needs the length up front
		if err != nil {
			logger.Log.Warn("dispute comment upload failed", zap.String("dispute_id", disputeID), zap.Error(err))
			return nil, ErrUploadFailed
		}
		c.Type, c.URL, c.ObjectKey, c.FileName, c.FileSize, c.MediaType = kind, url, key, name, file.Size, contentType
	}

	if err := s.db.Create(&c).Error; err != nil {
		s.deleteMedia(c.ObjectKey)
		return nil, err
	}
	if err := s.db.Preload("User").First(&c, "id = ?", c.ID).Error; err != nil {
		return nil, err
	}

	audit.Record(s.db, audit.Event{
		Type: "dispute.comment_added", ActorID: userID, ActorRole: role,
		ContractID: d.ContractID, DisputeID: d.ID, Detail: c.Type,
		Meta: map[string]any{"comment_id": c.ID, "text": c.Text, "file_name": c.FileName, "url": c.URL, "media_type": c.MediaType},
	})

	go s.notifyComment(d, userID)

	val := toCommentVal(c)
	return &val, nil
}

func (s *Service) notifyComment(d models.Dispute, authorID string) {
	if s.notif == nil {
		return
	}
	other := d.Contract.FreelancerID
	if authorID == d.Contract.FreelancerID {
		other = d.Contract.ClientID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.notif.NotifyDisputeEvidence(ctx, other, d.Contract.Title, d.ID, d.ContractID); err != nil {
		logger.Log.Warn("failed to notify dispute evidence", zap.String("dispute_id", d.ID), zap.Error(err))
	}
}

// DeleteComment removes a comment and its file. Authors delete their own
// comments, and only while the dispute is open: evidence can't be taken back
// once an admin has ruled.
func (s *Service) DeleteComment(disputeID, commentID, userID string) error {
	var c models.DisputeComment
	if err := s.db.First(&c, "id = ? AND dispute_id = ?", commentID, disputeID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrCommentNotFound
		}
		return err
	}
	if c.UserID != userID {
		// Parties to the dispute get "not yours"; everyone else learns nothing.
		var n int64
		s.db.Model(&models.Dispute{}).
			Joins("JOIN contracts ON contracts.id = disputes.contract_id").
			Where("disputes.id = ? AND (contracts.client_id = ? OR contracts.freelancer_id = ?)", disputeID, userID, userID).
			Count(&n)
		if n == 0 {
			return ErrCommentNotFound
		}
		return ErrNotCommentAuthor
	}

	var d models.Dispute
	if err := s.db.First(&d, "id = ?", disputeID).Error; err != nil {
		return err
	}
	if d.Status != models.DisputeStatusOpen {
		return ErrDisputeClosed
	}

	if err := s.db.Unscoped().Delete(&models.DisputeComment{}, "id = ?", c.ID).Error; err != nil {
		return err
	}
	s.deleteMedia(c.ObjectKey)
	// The comment is gone from the dispute, but the audit log keeps what it said.
	audit.Record(s.db, audit.Event{
		Type: "dispute.comment_deleted", ActorID: userID,
		ContractID: d.ContractID, DisputeID: d.ID, Detail: c.Type,
		Meta: map[string]any{"comment_id": c.ID, "text": c.Text, "file_name": c.FileName, "url": c.URL, "media_type": c.MediaType},
	})
	return nil
}

func (s *Service) deleteMedia(key string) {
	if key == "" || s.s3Client == nil {
		return
	}
	if err := s.s3Client.DeleteObject(key); err != nil {
		logger.Log.Warn("failed to delete dispute comment file", zap.String("key", key), zap.Error(err))
	}
}

// Summary is the dispute a contract list entry points at.
type Summary struct {
	ID          string       `json:"id"`
	Status      string       `json:"status"`
	Reason      string       `json:"reason"`
	Description string       `json:"description"`
	FiledByID   string       `json:"filed_by_id"`
	FiledByRole string       `json:"filed_by_role"`
	CreatedAt   time.Time    `json:"created_at"`
	Comments    []CommentVal `json:"comments"`
}

// OpenSummaries returns, for each contract, its newest open dispute with the
// comments on it. Contracts without an open dispute are absent. The choice is
// per contract, so both parties are pointed at the same dispute.
func OpenSummaries(db *gorm.DB, contractIDs []string) (map[string]Summary, error) {
	out := map[string]Summary{}
	if len(contractIDs) == 0 {
		return out, nil
	}
	var disputes []models.Dispute
	if err := db.
		Where("contract_id IN ? AND status = ?", contractIDs, models.DisputeStatusOpen).
		Order("created_at DESC").
		Preload("Comments", preloadComments).
		Find(&disputes).Error; err != nil {
		return nil, err
	}
	for _, d := range disputes {
		if _, seen := out[d.ContractID]; seen {
			continue
		}
		out[d.ContractID] = Summary{
			ID: d.ID, Status: d.Status, Reason: d.Reason, Description: d.Description,
			FiledByID: d.FiledByID, FiledByRole: d.FiledByRole, CreatedAt: d.CreatedAt,
			Comments: toCommentVals(d.Comments),
		}
	}
	return out, nil
}
