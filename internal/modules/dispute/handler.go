package dispute

import (
	"errors"
	"math"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	paymentsv3 "tasksy/internal/modules/payments-v3"
	"tasksy/models"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v84"
)

type Handler struct {
	service *Service
}

func NewHandler(s *Service) *Handler {
	return &Handler{service: s}
}

func (h *Handler) CreateDispute(c *gin.Context) {
	user := c.MustGet("user").(models.User)

	var body struct {
		ContractID  string `form:"contract_id" binding:"required"`
		Reason      string `form:"reason"      binding:"required,max=255"`
		Description string `form:"description" binding:"required,min=10"`
	}
	if err := c.ShouldBind(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": err.Error()})
		return
	}

	var files []*multipart.FileHeader
	if form, err := c.MultipartForm(); err == nil && form != nil {
		files = form.File["file"]
	}
	if len(files) > 5 {
		files = files[:5]
	}

	dispute, err := h.service.CreateDispute(body.ContractID, user.ID, body.Reason, body.Description, files)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": err.Error()})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"message": "success", "data": dispute})
}

func (h *Handler) ListMyDisputes(c *gin.Context) {
	user := c.MustGet("user").(models.User)

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "10"))
	status := c.Query("status")

	disputes, total, err := h.service.ListMyDisputes(user.ID, page, limit, status)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data":    disputes,
		"meta": gin.H{
			"page":        page,
			"limit":       limit,
			"total":       total,
			"total_pages": int(math.Ceil(float64(total) / float64(limit))),
		},
	})
}

func (h *Handler) GetDispute(c *gin.Context) {
	user := c.MustGet("user").(models.User)
	id := c.Param("id")

	dispute, err := h.service.GetDispute(id, user.ID)
	if err != nil {
		switch err.Error() {
		case "dispute not found":
			c.JSON(http.StatusNotFound, gin.H{"message": "error", "error": err.Error()})
		case "access denied":
			c.JSON(http.StatusForbidden, gin.H{"message": "error", "error": err.Error()})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": dispute})
}

// AddComment: POST /api/v1/disputes/:id/comments
// multipart or form fields: text (optional if a file is sent), file (one image or video).
func (h *Handler) AddComment(c *gin.Context) {
	user := c.MustGet("user").(models.User)

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxCommentUploadMem)

	// Parse the multipart body first: c.PostForm would parse it too, but swallow
	// the error that says the body was too big.
	var text string
	var file *multipart.FileHeader
	if strings.HasPrefix(c.GetHeader("Content-Type"), "multipart/") {
		if form, err := c.MultipartForm(); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": "error", "error": ErrMediaTooLarge.Error()})
			} else {
				c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": "invalid multipart body"})
			}
			return
		} else if form != nil {
			if files := form.File["file"]; len(files) > 1 {
				c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": "send one file per comment"})
				return
			} else if len(files) == 1 {
				file = files[0]
			}
		}
		text = c.PostForm("text")
	} else if strings.HasPrefix(c.GetHeader("Content-Type"), "application/json") {
		var body struct {
			Text string `json:"text"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": "invalid body"})
			return
		}
		text = body.Text
	} else {
		text = c.PostForm("text") // application/x-www-form-urlencoded
	}

	comment, err := h.service.AddComment(c.Param("id"), user.ID, text, file)
	if err != nil {
		c.JSON(commentErrorStatus(err), gin.H{"message": "error", "error": commentErrorMessage(err)})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"message": "success", "data": comment})
}

// DeleteComment: DELETE /api/v1/disputes/:id/comments/:comment_id
func (h *Handler) DeleteComment(c *gin.Context) {
	user := c.MustGet("user").(models.User)

	if err := h.service.DeleteComment(c.Param("id"), c.Param("comment_id"), user.ID); err != nil {
		c.JSON(commentErrorStatus(err), gin.H{"message": "error", "error": commentErrorMessage(err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "success"})
}

func commentErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrDisputeNotFound), errors.Is(err, ErrCommentNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrAccessDenied), errors.Is(err, ErrNotCommentAuthor):
		return http.StatusForbidden
	case errors.Is(err, ErrDisputeClosed):
		return http.StatusConflict
	case errors.Is(err, ErrMediaTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrUnsupportedMedia):
		return http.StatusUnsupportedMediaType
	case errors.Is(err, ErrTooManyComments):
		return http.StatusTooManyRequests
	case errors.Is(err, ErrUploadFailed):
		return http.StatusBadGateway
	case errors.Is(err, ErrEmptyComment), errors.Is(err, ErrCommentTooLong):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// commentErrorMessage keeps database errors out of responses.
func commentErrorMessage(err error) string {
	if commentErrorStatus(err) == http.StatusInternalServerError {
		return "something went wrong"
	}
	return err.Error()
}

func (h *Handler) AdminGetDispute(c *gin.Context) {
	id := c.Param("id")

	dispute, err := h.service.AdminGetDispute(id)
	if err != nil {
		if err.Error() == "dispute not found" {
			c.JSON(http.StatusNotFound, gin.H{"message": "error", "error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}

	payment, err := h.service.PaymentSummary(dispute.ContractID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}

	timeline, err := h.service.ContractTimeline(dispute.ContractID, dispute.ID)
	if err != nil {
		timeline = nil // the page still works without it
	}

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": dispute, "payment": payment, "timeline": timeline})
}

// AdminGetDisputeChat shows an admin the conversation between the two parties.
func (h *Handler) AdminGetDisputeChat(c *gin.Context) {
	messages, found, err := h.service.AdminGetDisputeChat(c.Param("id"))
	if err != nil {
		if err.Error() == "dispute not found" {
			c.JSON(http.StatusNotFound, gin.H{"message": "error", "error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}
	if messages == nil {
		messages = []models.ChatMessage{}
	}
	c.JSON(http.StatusOK, gin.H{"message": "success", "found": found, "data": messages})
}

func (h *Handler) AdminListDisputes(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	status := c.Query("status")
	contractID := c.Query("contract_id")

	disputes, total, err := h.service.AdminListDisputes(page, limit, status, contractID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "error", "error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data":    disputes,
		"meta": gin.H{
			"page":        page,
			"limit":       limit,
			"total":       total,
			"total_pages": int(math.Ceil(float64(total) / float64(limit))),
		},
	})
}

func (h *Handler) AdminResolveDispute(c *gin.Context) {
	user := c.MustGet("user").(models.User)
	id := c.Param("id")

	var body struct {
		Resolution string `json:"resolution" binding:"required,min=5"`
		Outcome    string `json:"outcome"`
		RefundFees *bool  `json:"refund_fees"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": err.Error()})
		return
	}

	refundFees := body.RefundFees == nil || *body.RefundFees

	dispute, err := h.service.AdminResolveDispute(id, user.ID, body.Resolution, body.Outcome, refundFees)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case err.Error() == "dispute not found":
			status = http.StatusNotFound
		case errors.Is(err, paymentsv3.ErrRefundStateChanged), errors.Is(err, paymentsv3.ErrAlreadyRefunded),
			errors.Is(err, paymentsv3.ErrContractClosed), errors.Is(err, paymentsv3.ErrChargebackOpen):
			status = http.StatusConflict
		case isStripeFailure(err):
			status = http.StatusBadGateway
		}
		c.JSON(status, gin.H{"message": "error", "error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": dispute})
}

func (h *Handler) AdminRefundDispute(c *gin.Context) {
	user := c.MustGet("user").(models.User)

	var body struct {
		Reason string   `json:"reason" binding:"required,min=5"`
		Amount *float64 `json:"amount"`
		// "client" (default) or "freelancer": who receives the amount.
		Recipient string `json:"recipient"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": err.Error()})
		return
	}
	if body.Recipient != "" && body.Recipient != "client" && body.Recipient != "freelancer" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": "recipient must be client or freelancer"})
		return
	}

	var amount *decimal.Decimal
	if body.Amount != nil {
		d := decimal.NewFromFloat(*body.Amount)
		amount = &d
	}

	dispute, err := h.service.AdminRefundDispute(c.Param("id"), user.ID, body.Reason, amount, body.Recipient)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case err.Error() == "dispute not found":
			status = http.StatusNotFound
		case errors.Is(err, paymentsv3.ErrRefundStateChanged), errors.Is(err, paymentsv3.ErrAlreadyRefunded),
			errors.Is(err, paymentsv3.ErrChargebackOpen):
			status = http.StatusConflict
		case isStripeFailure(err):
			status = http.StatusBadGateway
		}
		c.JSON(status, gin.H{"message": "error", "error": err.Error()})
		return
	}

	payment, _ := h.service.PaymentSummary(dispute.ContractID)
	c.JSON(http.StatusOK, gin.H{"message": "dispute settled", "data": dispute, "payment": payment})
}

// AdminSplitDispute divides the held payment between client and freelancer by percentage.
func (h *Handler) AdminSplitDispute(c *gin.Context) {
	user := c.MustGet("user").(models.User)

	var body struct {
		Reason        string  `json:"reason" binding:"required,min=5"`
		ClientPercent float64 `json:"client_percent"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "error", "error": err.Error()})
		return
	}

	dispute, err := h.service.AdminSplitDispute(c.Param("id"), user.ID, body.Reason, decimal.NewFromFloat(body.ClientPercent))
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case err.Error() == "dispute not found":
			status = http.StatusNotFound
		case errors.Is(err, paymentsv3.ErrRefundStateChanged), errors.Is(err, paymentsv3.ErrAlreadyRefunded),
			errors.Is(err, paymentsv3.ErrChargebackOpen):
			status = http.StatusConflict
		case isStripeFailure(err):
			status = http.StatusBadGateway
		}
		c.JSON(status, gin.H{"message": "error", "error": err.Error()})
		return
	}

	payment, _ := h.service.PaymentSummary(dispute.ContractID)
	c.JSON(http.StatusOK, gin.H{"message": "payment split", "data": dispute, "payment": payment})
}

func isStripeFailure(err error) bool {
	var se *stripe.Error
	return errors.As(err, &se)
}
