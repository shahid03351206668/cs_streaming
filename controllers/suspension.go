package controllers

import (
	"net/http"

	"tasksy/models"

	"github.com/gin-gonic/gin"
)

// refuseSuspended answers a suspended user with the account_suspended code the mobile app
// uses to log them out. It reports whether the request was refused.
func refuseSuspended(c *gin.Context, user models.User, status int) bool {
	if !user.Suspended {
		return false
	}
	if status == 0 {
		status = http.StatusForbidden
	}
	c.JSON(status, gin.H{
		"code":    "account_suspended",
		"error":   "Your account has been suspended",
		"message": "Your account has been suspended after repeated late cancellations. Please contact support.",
	})
	return true
}
