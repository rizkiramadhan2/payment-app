package handlers

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"payment-service/internal/services"
)

type CallbackActionHandler struct {
	Service       *services.CallbackActionService
	InternalToken string
}

func NewCallbackActionHandler(service *services.CallbackActionService, internalToken string) *CallbackActionHandler {
	return &CallbackActionHandler{Service: service, InternalToken: internalToken}
}

func (h *CallbackActionHandler) Authorize(c *gin.Context) {
	providedToken := c.GetHeader("X-Internal-Token")
	if h.InternalToken == "" || providedToken == "" || len(providedToken) != len(h.InternalToken) ||
		subtle.ConstantTimeCompare([]byte(providedToken), []byte(h.InternalToken)) != 1 {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	c.Next()
}

func (h *CallbackActionHandler) Create(c *gin.Context) {
	var request struct {
		TrxID string `json:"trx_id"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	token, created, err := h.Service.Create(c.Request.Context(), c.Param("token"), request.TrxID)
	if err != nil {
		h.writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": token, "created": created})
}

func (h *CallbackActionHandler) Get(c *gin.Context) {
	action, err := h.Service.Get(c.Request.Context(), c.Param("token"))
	if err != nil {
		h.writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, action)
}

func (h *CallbackActionHandler) Claim(c *gin.Context) {
	claimed, err := h.Service.Claim(c.Request.Context(), c.Param("token"))
	if err != nil {
		h.writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"claimed": claimed})
}

func (h *CallbackActionHandler) writeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrCallbackActionNotFound), errors.Is(err, sql.ErrNoRows):
		c.JSON(http.StatusNotFound, gin.H{"error": "callback action not found"})
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	}
}
