package handlers

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/entity"
	"github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/providers"
)

type IntegrationHandler struct {
	Registry *providers.Registry
	GPay     *providers.ProviderGPay
}

func NewIntegrationHandler(registry *providers.Registry, gpay ...*providers.ProviderGPay) *IntegrationHandler {
	handler := &IntegrationHandler{Registry: registry}
	if len(gpay) > 0 {
		handler.GPay = gpay[0]
	}
	return handler
}

func (h *IntegrationHandler) CreatePayment(c *gin.Context) {
	providerName := c.Param("provider")

	provider, err := h.Registry.Get(providerName)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"error": "provider not supported",
		})
		return
	}

	var req entity.CreatePaymentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "invalid request",
		})
		return
	}

	resp, err := provider.CreatePayment(c.Request.Context(), req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": "failed to create provider payment",
		})
		return
	}

	c.JSON(http.StatusOK, resp)
}

func (h *IntegrationHandler) VerifyCallback(c *gin.Context) {
	providerName := c.Param("provider")

	provider, err := h.Registry.Get(providerName)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"error": "provider not supported",
		})
		return
	}

	var req entity.VerifyCallbackRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "invalid request",
		})
		return
	}

	normalized, err := provider.VerifyAndNormalizeCallback(
		c.Request.Context(),
		req.Headers,
		[]byte(req.Body),
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, normalized)
}

func (h *IntegrationHandler) VerifyCallbackRaw(c *gin.Context) {
	providerName := c.Param("provider")

	provider, err := h.Registry.Get(providerName)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"error": "provider not supported",
		})
		return
	}

	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "failed to read body",
		})
		return
	}

	headers := map[string]string{}
	for key, values := range c.Request.Header {
		if len(values) > 0 {
			headers[key] = values[0]
		}
	}

	normalized, err := provider.VerifyAndNormalizeCallback(
		c.Request.Context(),
		headers,
		rawBody,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, normalized)
}

func (h *IntegrationHandler) ShowGPayWebhookAction(c *gin.Context) {
	if h.GPay == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "GPay is not configured"})
		return
	}

	c.Header("Cache-Control", "no-store")
	c.Header("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, "<!doctype html><meta name=viewport content='width=device-width'><title>GPay webhook</title><style>body{font:16px system-ui;max-width:32rem;margin:4rem auto;padding:0 1rem}button{background:#1677ff;color:white;border:0;border-radius:.5rem;padding:.8rem 1.1rem;font-weight:600}</style><h1>Send paid webhook?</h1><p>This action marks the payment as completed and can only be used once.</p><form method=post><button type=submit>Send paid webhook</button></form>")
}

func (h *IntegrationHandler) SendGPayWebhook(c *gin.Context) {
	if h.GPay == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "GPay is not configured"})
		return
	}

	result, err := h.GPay.SendManualCallback(c.Request.Context(), c.Param("token"))
	if err != nil {
		if errors.Is(err, providers.ErrCallbackActionNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "GPay action not found"})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	if result.AlreadyUsed {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusConflict, "<!doctype html><title>GPay webhook</title><h1>Webhook already sent</h1><p>This action can only be used once.</p>")
		return
	}

	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, "<!doctype html><title>GPay webhook</title><h1>Webhook sent</h1><p>The payment callback was delivered successfully.</p>")
}

func (h *IntegrationHandler) SendGPaySandboxCallback(c *gin.Context) {
	if h.GPay == nil || !h.GPay.Sandbox {
		c.JSON(http.StatusNotFound, gin.H{"error": "sandbox callback is disabled"})
		return
	}
	result, err := h.GPay.SendManualCallback(c.Request.Context(), c.Param("token"), c.Param("nominal"))
	if err != nil {
		if errors.Is(err, providers.ErrCallbackActionNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "callback action not found"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if result.AlreadyUsed {
		c.JSON(http.StatusConflict, gin.H{"error": "callback action already used"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "sandbox callback sent", "nominal": c.Param("nominal")})
}

func (h *IntegrationHandler) GetPaymentStatus(c *gin.Context) {
	providerName := c.Param("provider")
	providerReferenceID := c.Param("provider_reference_id")
	amount := c.Query("amount")
	amountInt64 := int64(0)
	err := error(nil)
	if amount != "" {
		amountInt64, err = strconv.ParseInt(amount, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "invalid amount",
			})
			return
		}
	}

	provider, err := h.Registry.Get(providerName)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"error": "provider not supported",
		})
		return
	}

	resp, err := provider.GetPaymentStatus(
		c.Request.Context(),
		providerReferenceID,
		amountInt64,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": "failed to get provider payment status",
		})
		return
	}

	c.JSON(http.StatusOK, resp)
}
