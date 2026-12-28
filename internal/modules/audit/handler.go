package audit

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"tasksy/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type Handler struct{ db *gorm.DB }

func NewHandler(db *gorm.DB) *Handler { return &Handler{db: db} }

// filtered applies the Logs page filters: category, event type, date range, a user, a contract,
// a dispute, and free-text search over names, titles, summary and Stripe references.
func (h *Handler) filtered(c *gin.Context) *gorm.DB {
	q := h.db.Model(&models.AuditEvent{})
	if v := c.Query("category"); v != "" {
		q = q.Where("category = ?", v)
	}
	if v := c.Query("event_type"); v != "" {
		q = q.Where("event_type = ?", v)
	}
	if v := c.Query("contract_id"); v != "" {
		q = q.Where("contract_id = ?", v)
	}
	if v := c.Query("dispute_id"); v != "" {
		q = q.Where("dispute_id = ?", v)
	}
	if v := c.Query("user_id"); v != "" {
		q = q.Where("actor_id = ? OR against_id = ? OR client_id = ? OR freelancer_id = ?", v, v, v, v)
	}
	if v := c.Query("from_date"); v != "" {
		if t, err := time.Parse("2006-01-02", v); err == nil {
			q = q.Where("created_at >= ?", t)
		}
	}
	if v := c.Query("to_date"); v != "" {
		if t, err := time.Parse("2006-01-02", v); err == nil {
			q = q.Where("created_at < ?", t.Add(24*time.Hour))
		}
	}
	if v := strings.TrimSpace(c.Query("search")); v != "" {
		like := "%" + v + "%"
		q = q.Where(`summary ILIKE ? OR actor_name ILIKE ? OR against_name ILIKE ? OR client_name ILIKE ?
			OR freelancer_name ILIKE ? OR contract_title ILIKE ? OR stripe_ref ILIKE ?
			OR contract_id = ? OR dispute_id = ? OR payment_id = ?`,
			like, like, like, like, like, like, like, v, v, v)
	}
	return q
}

// List: GET /api/v1/admin/audit
func (h *Handler) List(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "25"))
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 25
	}

	var total int64
	if err := h.filtered(c).Count(&total).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}
	rows := []models.AuditEvent{}
	if err := h.filtered(c).Order("created_at DESC, id DESC").Limit(limit).Offset((page - 1) * limit).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data":    rows,
		"meta":    gin.H{"total": total, "page": page, "limit": limit, "total_pages": (total + int64(limit) - 1) / int64(limit)},
	})
}

// Export: GET /api/v1/admin/audit/export, a CSV of the same filters, oldest first, for auditors.
func (h *Handler) Export(c *gin.Context) {
	rows := []models.AuditEvent{}
	if err := h.filtered(c).Order("created_at ASC, id ASC").Limit(50000).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}

	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="tasksy-audit-log-%s.csv"`, time.Now().UTC().Format("2006-01-02")))
	w := csv.NewWriter(c.Writer)
	_ = w.Write([]string{
		"Time (UTC)", "Category", "Event", "What happened", "Done by", "Done by role", "Against", "Against role",
		"Client", "Freelancer", "Contract", "Contract ID", "Contract status", "Dispute ID", "Dispute status",
		"Amount", "Currency", "Total paid by client", "Payment status", "Escrow status", "Payment ID", "Stripe reference", "Details",
	})
	for _, r := range rows {
		amount, total := "", ""
		if r.Amount != nil {
			amount = r.Amount.StringFixed(2)
		}
		if r.PaymentTotal != nil {
			total = r.PaymentTotal.StringFixed(2)
		}
		_ = w.Write([]string{
			r.CreatedAt.UTC().Format("2006-01-02 15:04:05"), r.Category, r.EventType, r.Summary, r.ActorName, r.ActorRole,
			r.AgainstName, r.AgainstRole, r.ClientName, r.FreelancerName, r.ContractTitle, r.ContractID, r.ContractStatus,
			r.DisputeID, r.DisputeStatus, amount, strings.ToUpper(r.Currency), total, r.PaymentStatus, r.EscrowStatus,
			r.PaymentID, r.StripeRef, r.Detail,
		})
	}
	w.Flush()
}
