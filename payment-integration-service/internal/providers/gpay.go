package providers

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	entity "github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/entity"
)

const (
	gpayCallbackTolerance = 5 * time.Minute
	gpayMaxResponseBody   = 1 << 20
)

type ProviderGPay struct {
	StaticQRIS       string
	Sandbox          bool
	PublicKey        string
	PrivateKey       string
	PublicBaseURL    string
	TelegramBotToken string
	TelegramChatID   string
	CallbackActions  CallbackActionClient
	HTTPClient       *http.Client
	Now              func() time.Time
}

func NewProviderGPay(staticQRIS, publicKey, privateKey, publicBaseURL, telegramBotToken, telegramChatID string, callbackActions CallbackActionClient) *ProviderGPay {
	return &ProviderGPay{
		StaticQRIS:       strings.TrimSpace(staticQRIS),
		PublicKey:        normalizePEM(publicKey),
		PrivateKey:       normalizePEM(privateKey),
		PublicBaseURL:    strings.TrimRight(publicBaseURL, "/"),
		TelegramBotToken: strings.TrimSpace(telegramBotToken),
		TelegramChatID:   strings.TrimSpace(telegramChatID),
		CallbackActions:  callbackActions,
		HTTPClient:       &http.Client{Timeout: 10 * time.Second},
		Now:              time.Now,
	}
}

func (p *ProviderGPay) Name() string {
	return "gpay"
}

// ConfigureSandbox uses a process-local signing key so sandbox callbacks still
// pass the normal signature verifier without requiring configured RSA keys.
func (p *ProviderGPay) ConfigureSandbox() error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate GPay sandbox signing key: %w", err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal GPay sandbox private key: %w", err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return fmt.Errorf("marshal GPay sandbox public key: %w", err)
	}
	p.PrivateKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}))
	p.PublicKey = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
	p.Sandbox = true
	return nil
}

func (p *ProviderGPay) CreatePayment(ctx context.Context, req entity.CreatePaymentRequest) (*entity.CreatePaymentResponse, error) {
	if req.TrxID == "" {
		return nil, errors.New("trx_id is required")
	}
	if req.OrderID == "" {
		return nil, errors.New("order_id is required")
	}
	if req.Amount <= 0 {
		return nil, errors.New("amount must be greater than zero")
	}
	if req.Method == "" {
		req.Method = "qris"
	}
	if !strings.EqualFold(req.Method, "qris") {
		return nil, fmt.Errorf("unsupported GPay payment method: %s", req.Method)
	}
	if req.Currency != "" && !strings.EqualFold(req.Currency, "IDR") {
		return nil, fmt.Errorf("unsupported currency: %s", req.Currency)
	}
	if p.StaticQRIS == "" {
		return nil, errors.New("GPAY_STATIC_QRIS is required")
	}
	if p.CallbackActions == nil {
		return nil, errors.New("callback action client is not configured")
	}
	if p.Sandbox && p.PublicBaseURL == "" {
		return nil, errors.New("GPAY_PUBLIC_BASE_URL is required in sandbox mode")
	}

	dynamicQRIS, err := convertStaticQRISToDynamic(p.StaticQRIS, req.Amount)
	if err != nil {
		return nil, fmt.Errorf("convert GPay static QRIS: %w", err)
	}

	token, err := generateGPayToken()
	if err != nil {
		return nil, fmt.Errorf("generate GPay action token: %w", err)
	}
	storedToken, created, err := p.CallbackActions.Create(ctx, token, req.TrxID)
	if err != nil {
		return nil, fmt.Errorf("create callback action: %w", err)
	}
	callbackURL := ""
	if p.Sandbox {
		callbackURL = p.sandboxCallbackURL(storedToken, req.Amount)
	} else if created {
		request := req
		request.Currency = "IDR"
		request.Method = "qris"
		go p.notifyPaymentCreated(request, storedToken)
	}

	return &entity.CreatePaymentResponse{
		Provider:            p.Name(),
		ProviderReferenceID: strconv.FormatInt(req.Amount, 10),
		Method:              "qris",
		PaymentURL:          dynamicQRIS,
		CallbackURL:         callbackURL,
		Status:              StatusPending,
		TotalAmount:         req.Amount,
		RawResponse: map[string]any{
			"qr_string": dynamicQRIS,
		},
	}, nil
}

func (p *ProviderGPay) sandboxCallbackURL(token string, amount int64) string {
	return p.PublicBaseURL + "/v1/gpay/sandbox/callbacks/" + url.PathEscape(token) + "/" + strconv.FormatInt(amount, 10)
}

func (p *ProviderGPay) GetPaymentStatus(context.Context, string, ...interface{}) (*entity.ProviderPaymentStatus, error) {
	return nil, errors.New("GPay payment status is owned by payment-service; use GET /v1/payments/:trx_id")
}

func (p *ProviderGPay) VerifyAndNormalizeCallback(_ context.Context, headers map[string]string, rawBody []byte) (*entity.NormalizedCallback, error) {
	if err := p.verifyCallback(headers, rawBody); err != nil {
		return nil, err
	}

	var callback gpayCallback
	if err := json.Unmarshal(rawBody, &callback); err != nil {
		return nil, fmt.Errorf("decode GPay callback: %w", err)
	}
	if callback.TrxID == "" {
		return nil, errors.New("GPay callback is missing trx_id")
	}
	if callback.Amount <= 0 {
		return nil, errors.New("GPay callback amount must be greater than zero")
	}
	amountReference := strconv.FormatInt(callback.Amount, 10)
	if callback.TrxID != amountReference {
		return nil, errors.New("GPay callback trx_id must match the payable amount")
	}
	if callback.ProviderReferenceID != "" && callback.ProviderReferenceID != amountReference {
		return nil, errors.New("GPay callback provider_reference_id must match the payable amount")
	}
	if callback.Currency == "" {
		callback.Currency = "IDR"
	}
	if !strings.EqualFold(callback.Currency, "IDR") {
		return nil, fmt.Errorf("unsupported GPay currency: %s", callback.Currency)
	}
	status, err := normalizeGPayStatus(callback.Status)
	if err != nil {
		return nil, err
	}
	if callback.Method == "" {
		callback.Method = "qris"
	}
	if callback.ProviderReferenceID == "" {
		callback.ProviderReferenceID = callback.TrxID
	}

	return &entity.NormalizedCallback{
		Provider:            p.Name(),
		TrxID:               callback.TrxID,
		OrderID:             callback.OrderID,
		ProviderReferenceID: callback.ProviderReferenceID,
		Method:              callback.Method,
		Status:              status,
		Amount:              callback.Amount,
		Currency:            strings.ToUpper(callback.Currency),
		PaidAt:              callback.PaidAt,
		RawPayload:          callback,
	}, nil
}

func (p *ProviderGPay) SendManualCallback(ctx context.Context, token string, nominal ...string) (*GPayManualCallbackResult, error) {
	if token == "" {
		return nil, errors.New("GPay action token is required")
	}
	if p.CallbackActions == nil {
		return nil, errors.New("callback action client is not configured")
	}
	if p.PrivateKey == "" {
		return nil, errors.New("GPAY_PRIVATE_KEY is required")
	}

	action, err := p.CallbackActions.Get(ctx, token)
	if err != nil {
		return nil, err
	}
	payment := gpayPaymentFromAction(action.Payment)
	if action.Payment.Provider != p.Name() {
		return nil, errors.New("callback action provider mismatch")
	}
	if p.Sandbox {
		if len(nominal) != 1 || nominal[0] != strconv.FormatInt(payment.Amount, 10) {
			return nil, errors.New("sandbox callback nominal does not match payment")
		}
	} else if len(nominal) != 0 {
		return nil, errors.New("sandbox callback is disabled")
	}
	if action.Consumed {
		return &GPayManualCallbackResult{AlreadyUsed: true, Payment: payment}, nil
	}

	consumedAt := p.now().UTC()
	claimed, err := p.CallbackActions.Claim(ctx, token)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return &GPayManualCallbackResult{AlreadyUsed: true, Payment: payment}, nil
	}

	callback := gpayCallback{
		TrxID:               strconv.FormatInt(payment.Amount, 10),
		OrderID:             payment.OrderID,
		ProviderReferenceID: strconv.FormatInt(payment.Amount, 10),
		Method:              "qris",
		Status:              StatusPaid,
		Amount:              payment.Amount,
		Currency:            payment.Currency,
		PaidAt:              consumedAt.Format(time.RFC3339Nano),
	}
	body, err := json.Marshal(callback)
	if err != nil {
		return nil, err
	}
	timestamp := consumedAt.Format(time.RFC3339Nano)
	signature, err := signGPayCallback(p.PrivateKey, timestamp, body)
	if err != nil {
		return nil, err
	}

	callbackURL, err := p.CallbackActions.CallbackURL(p.Name())
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, callbackURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-TIMESTAMP", timestamp)
	request.Header.Set("X-SIGNATURE", signature)

	response, err := p.httpClient().Do(request)
	if err != nil {
		return nil, fmt.Errorf("deliver GPay callback: %w", err)
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, gpayMaxResponseBody))
	if readErr != nil {
		return nil, fmt.Errorf("read GPay callback response: %w", readErr)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		deliveryErr := fmt.Errorf("GPay callback returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(responseBody)))
		return nil, deliveryErr
	}
	return &GPayManualCallbackResult{Sent: true, Payment: payment}, nil
}

type GPayPayment struct {
	TrxID               string
	OrderID             string
	ProviderReferenceID string
	Method              string
	Status              string
	Amount              int64
	Currency            string
}

func gpayPaymentFromAction(payment CallbackActionPayment) GPayPayment {
	return GPayPayment{
		TrxID:               payment.TrxID,
		OrderID:             payment.OrderID,
		ProviderReferenceID: payment.ProviderReferenceID,
		Method:              payment.Method,
		Status:              payment.Status,
		Amount:              payment.Amount,
		Currency:            payment.Currency,
	}
}

type GPayManualCallbackResult struct {
	Sent        bool
	AlreadyUsed bool
	Payment     GPayPayment
}

type gpayCallback struct {
	TrxID               string `json:"trx_id"`
	OrderID             string `json:"order_id"`
	ProviderReferenceID string `json:"provider_reference_id"`
	Method              string `json:"method"`
	Status              string `json:"status"`
	Amount              int64  `json:"amount"`
	Currency            string `json:"currency"`
	PaidAt              string `json:"paid_at,omitempty"`
}

func (p *ProviderGPay) verifyCallback(headers map[string]string, rawBody []byte) error {
	timestampValue := headerValue(headers, "X-TIMESTAMP")
	if timestampValue == "" {
		return errors.New("missing X-TIMESTAMP header")
	}
	timestamp, err := time.Parse(time.RFC3339Nano, timestampValue)
	if err != nil {
		return errors.New("invalid X-TIMESTAMP header")
	}
	difference := p.now().Sub(timestamp)
	if difference < 0 {
		difference = -difference
	}
	if difference > gpayCallbackTolerance {
		return errors.New("GPay callback timestamp is outside the allowed five-minute window")
	}

	signatureValue := headerValue(headers, "X-SIGNATURE")
	if signatureValue == "" {
		return errors.New("missing X-SIGNATURE header")
	}
	signature, err := base64.StdEncoding.DecodeString(signatureValue)
	if err != nil {
		return errors.New("invalid GPay callback signature encoding")
	}
	publicKey, err := parseRSAPublicKey(p.PublicKey)
	if err != nil {
		return fmt.Errorf("parse GPay public key: %w", err)
	}

	digest := gpayDigest(timestampValue, rawBody)
	if err := rsa.VerifyPKCS1v15(publicKey, crypto.SHA256, digest[:], signature); err != nil {
		return errors.New("invalid GPay callback signature")
	}
	return nil
}

func signGPayCallback(privateKeyPEM, timestamp string, rawBody []byte) (string, error) {
	privateKey, err := parseRSAPrivateKey(privateKeyPEM)
	if err != nil {
		return "", fmt.Errorf("parse GPay private key: %w", err)
	}
	digest := gpayDigest(timestamp, rawBody)
	signature, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign GPay callback: %w", err)
	}
	return base64.StdEncoding.EncodeToString(signature), nil
}

func gpayDigest(timestamp string, rawBody []byte) [sha256.Size]byte {
	value := make([]byte, 0, len(timestamp)+1+len(rawBody))
	value = append(value, timestamp...)
	value = append(value, ':')
	value = append(value, rawBody...)
	return sha256.Sum256(value)
}

func normalizeGPayStatus(status string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "paid", "completed", "success", "succeeded":
		return StatusPaid, nil
	case "pending":
		return StatusPending, nil
	case "failed":
		return StatusFailed, nil
	case "expired":
		return StatusExpired, nil
	case "cancelled", "canceled":
		return StatusCancelled, nil
	case "refunded":
		return "refunded", nil
	default:
		return "", fmt.Errorf("unsupported GPay payment status: %s", status)
	}
}

func (p *ProviderGPay) notifyPaymentCreated(req entity.CreatePaymentRequest, token string) {
	if p.TelegramBotToken == "" || p.TelegramChatID == "" {
		log.Printf("GPay Telegram notification skipped: trx_id=%s Telegram is not configured", req.TrxID)
		return
	}
	if p.PublicBaseURL == "" {
		log.Printf("GPay Telegram notification skipped: trx_id=%s GPAY_PUBLIC_BASE_URL is not configured", req.TrxID)
		return
	}

	actionURL := p.PublicBaseURL + "/v1/gpay/actions/" + url.PathEscape(token) + "/send-webhook"
	payload := map[string]any{
		"chat_id":    p.TelegramChatID,
		"parse_mode": "HTML",
		"text": fmt.Sprintf(
			"💳 <b>GPay QRIS created</b>\nTransaction: <code>%s</code>\nOrder: <code>%s</code>\nAmount: <b>Rp %s</b>",
			html.EscapeString(req.TrxID),
			html.EscapeString(req.OrderID),
			html.EscapeString(formatGPayAmount(req.Amount)),
		),
		"reply_markup": map[string]any{
			"inline_keyboard": [][]map[string]string{{
				{"text": "Send paid webhook", "url": actionURL},
			}},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		log.Printf("GPay Telegram notification marshal failed: trx_id=%s error=%v", req.TrxID, err)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	endpoint := "https://api.telegram.org/bot" + p.TelegramBotToken + "/sendMessage"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		log.Printf("GPay Telegram notification request failed: trx_id=%s error=%v", req.TrxID, err)
		return
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := p.httpClient().Do(request)
	if err != nil {
		log.Printf("GPay Telegram notification failed: trx_id=%s error=%v", req.TrxID, err)
		return
	}
	defer response.Body.Close()
	responseBody, _ := io.ReadAll(io.LimitReader(response.Body, gpayMaxResponseBody))
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		log.Printf("GPay Telegram notification failed: trx_id=%s status=%d body=%s", req.TrxID, response.StatusCode, strings.TrimSpace(string(responseBody)))
	}
}

func generateGPayToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func formatGPayAmount(amount int64) string {
	value := strconv.FormatInt(amount, 10)
	if len(value) <= 3 {
		return value
	}
	var builder strings.Builder
	first := len(value) % 3
	if first == 0 {
		first = 3
	}
	builder.WriteString(value[:first])
	for index := first; index < len(value); index += 3 {
		builder.WriteByte('.')
		builder.WriteString(value[index : index+3])
	}
	return builder.String()
}

func (p *ProviderGPay) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *ProviderGPay) httpClient() *http.Client {
	if p.HTTPClient != nil {
		return p.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}
