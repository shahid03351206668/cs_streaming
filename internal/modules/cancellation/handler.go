package cancellation

import (
	"errors"
	"io"
	"net/http"
	"tasksy/internal/modules/audit"
	"time"

	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/models"

	"github.com/gin-gonic/gin"
	"github.com/stripe/stripe-go/v84"
)

type Handler struct{ service *Service }

func NewHandler(s *Service) *Handler { return &Handler{service: s} }

func fail(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	var se *stripe.Error
	switch {
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrNotParty):
		status = http.StatusForbidden
	case errors.Is(err, ErrBadReason):
		status = http.StatusBadRequest
	case errors.Is(err, ErrNotActive), errors.Is(err, paymentsv3.ErrPaymentNotHeld),
		errors.Is(err, paymentsv3.ErrAlreadyRefunded), errors.Is(err, paymentsv3.ErrRefundStateChanged),
		errors.Is(err, paymentsv3.ErrChargebackOpen):
		status = http.StatusConflict
	case errors.As(err, &se):
		status = http.StatusBadGateway
	}
	c.JSON(status, gin.H{"message": "error", "error": err.Error()})
}

// Preview: GET /api/contracts/:id/cancel-preview
func (h *Handler) Preview(c *gin.Context) {
	user := c.MustGet("user").(models.User)
	out, err := h.service.Preview(c.Param("id"), user.ID)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// Cancel: POST /api/contracts/:id/cancel
func (h *Handler) Cancel(c *gin.Context) {
	user := c.MustGet("user").(models.User)
	var body struct {
		ReasonCode string `json:"reason_code"`
		ReasonText string `json:"reason_text"`
	}
	// The body is optional: a cancel with no reason is saved with the reason "other".
	if err := c.ShouldBindJSON(&body); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": "invalid request body"})
		return
	}
	res, err := h.service.Cancel(c.Param("id"), user, body.ReasonCode, body.ReasonText)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

type strikeRow struct {
	ID            string     `json:"id"`
	ContractID    string     `json:"contract_id"`
	ContractTitle string     `json:"contract_title"`
	Role          string     `json:"role"`
	ReasonCode    string     `json:"reason_code"`
	ReasonText    string     `json:"reason_text"`
	CreatedAt     time.Time  `json:"created_at"`
	ClearedAt     *time.Time `json:"cleared_at"`
}

// AdminUserStrikes: GET /api/v1/admin/users/:id/strikes
func (h *Handler) AdminUserStrikes(c *gin.Context) {
	userID := c.Param("id")
	var user models.User
	if err := h.service.db.Select("id", "suspended", "suspended_at").First(&user, "id = ?", userID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "error", "error": "user not found"})
		return
	}

	rows := []strikeRow{}
	err := h.service.db.Table("user_strikes s").
		Select("s.id, s.contract_id, c.title AS contract_title, s.role, s.reason_code, s.reason_text, s.created_at, s.cleared_at").
		Joins("LEFT JOIN contracts c ON c.id = s.contract_id").
		Where("s.user_id = ?", userID).
		Order("s.created_at DESC").
		Scan(&rows).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}

	used := 0
	for _, r := range rows {
		if r.ClearedAt == nil {
			used++
		}
	}
	left := models.MaxStrikes - used
	if left < 0 {
		left = 0
	}
	c.JSON(http.StatusOK, gin.H{
		"suspended":    user.Suspended,
		"suspended_at": user.SuspendedAt,
		"strikes_max":  models.MaxStrikes,
		"strikes_used": used,
		"strikes_left": left,
		"strikes":      rows,
	})
}

// AdminRestoreUser: POST /api/v1/admin/users/:id/restore
// Lifts the suspension and clears the active strikes (kept in the history) so the user starts again with a full set.
func (h *Handler) AdminRestoreUser(c *gin.Context) {
	admin := c.MustGet("user").(models.User)
	userID := c.Param("id")

	tx := h.service.db.Begin()
	defer tx.Rollback()

	res := tx.Model(&models.User{}).Where("id = ?", userID).
		Updates(map[string]any{"suspended": false, "suspended_at": nil})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": res.Error.Error()})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"message": "error", "error": "user not found"})
		return
	}
	now := time.Now()
	if err := tx.Model(&models.UserStrike{}).Where("user_id = ? AND cleared_at IS NULL", userID).
		Updates(map[string]any{"cleared_at": now, "cleared_by_id": admin.ID}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}
	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}
	audit.Record(h.service.db, audit.Event{
		Type: "account.restored", ActorID: admin.ID, ActorRole: "admin", AgainstID: userID,
		Detail: "The suspension was lifted and the strikes were cleared (kept in the history).",
	})
	c.JSON(http.StatusOK, gin.H{"message": "account restored", "strikes_left": models.MaxStrikes})
}
