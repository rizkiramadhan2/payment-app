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
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	entity "github.com/rizkiramadhan2/pow-sdk/payment-integration-service/internal/entity"
)

const (
	binderPayCreateVAPath      = "/v1.0/transfer-va/create-va"
	binderPayVACallbackPath    = "/v1.0/transfer-va/payment"
	binderPayGenerateQRISPath  = "/v1.0/qr/qr-mpm-generate"
	binderPayQRISCallbackPath  = "/v1.0/qr/qr-mpm-notify"
	binderPayCallbackTolerance = 5 * time.Minute
)

var binderPayJakartaZone = time.FixedZone("Asia/Jakarta", 7*60*60)

var binderPayVAChannels = map[string]struct{}{
	"PERMATA":  {},
	"BRI":      {},
	"MANDIRI":  {},
	"CIMB":     {},
	"BNI":      {},
	"BCA":      {},
	"MUAMALAT": {},
	"BSI":      {},
	"SINARMAS": {},
	"BNC":      {},
}

type ProviderBinderPay struct {
	BaseURL       string
	PartnerID     string
	PrivateKey    string
	PublicKey     string
	DefaultVAName string
	HTTPClient    *http.Client
	Now           func() time.Time
}

func NewProviderBinderPay(baseURL, partnerID, privateKey, publicKey, defaultVAName string) *ProviderBinderPay {
	return &ProviderBinderPay{
		BaseURL:       strings.TrimRight(baseURL, "/"),
		PartnerID:     partnerID,
		PrivateKey:    normalizePEM(privateKey),
		PublicKey:     normalizePEM(publicKey),
		DefaultVAName: defaultVAName,
		HTTPClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		Now: time.Now,
	}
}

func (p *ProviderBinderPay) Name() string {
	return "binderpay"
}

func (p *ProviderBinderPay) CreatePayment(ctx context.Context, req entity.CreatePaymentRequest) (*entity.CreatePaymentResponse, error) {
	if req.TrxID == "" {
		return nil, errors.New("trx_id is required")
	}
	if req.Amount <= 0 {
		return nil, errors.New("amount must be greater than zero")
	}
	if req.Currency != "" && !strings.EqualFold(req.Currency, "IDR") {
		return nil, fmt.Errorf("unsupported currency: %s", req.Currency)
	}

	paymentType, channel, err := binderPayPaymentMethod(req.Method)
	if err != nil {
		return nil, err
	}

	switch paymentType {
	case "qris":
		return p.createQRIS(ctx, req)
	case "va":
		return p.createVA(ctx, req, channel)
	default:
		return nil, fmt.Errorf("unsupported BinderPay payment type: %s", paymentType)
	}
}

func (p *ProviderBinderPay) createVA(ctx context.Context, req entity.CreatePaymentRequest, channel string) (*entity.CreatePaymentResponse, error) {
	expiresAt := p.now().In(binderPayJakartaZone).Add(30 * time.Minute)
	requestBody := binderPayCreateVARequest{
		VirtualAccountName: binderPayVAName(req.Description, req.UserID, p.DefaultVAName),
		TrxID:              req.TrxID,
		TotalAmount: binderPayAmount{
			Value:    formatIDR(req.Amount),
			Currency: "IDR",
		},
		VirtualAccountTrxType: "C",
		ExpiredDate:           expiresAt.Format(time.RFC3339),
		AdditionalInfo: binderPayAdditionalInfo{
			Channel: channel,
		},
	}

	var response binderPayCreateVAResponse
	if err := p.postSigned(ctx, binderPayCreateVAPath, channel, req.TrxID, requestBody, &response); err != nil {
		return nil, err
	}
	if response.ResponseCode != "2002700" {
		return nil, binderPayResponseError(response.ResponseCode, response.ResponseMessage)
	}
	if response.VirtualAccountData.VirtualAccountNo == "" {
		return nil, errors.New("BinderPay response is missing virtualAccountNo")
	}

	providerReferenceID := response.VirtualAccountData.AdditionalInfo.ContractID
	if providerReferenceID == "" {
		providerReferenceID = response.VirtualAccountData.VirtualAccountNo
	}

	return &entity.CreatePaymentResponse{
		Provider:            p.Name(),
		ProviderReferenceID: providerReferenceID,
		Method:              req.Method,
		PaymentURL:          response.VirtualAccountData.VirtualAccountNo,
		Status:              StatusPending,
		TotalAmount:         parseOptionalIDR(response.VirtualAccountData.TotalAmount.Value, req.Amount),
		ExpiredAt:           response.VirtualAccountData.ExpiredDate,
		RawResponse:         response,
	}, nil
}

func (p *ProviderBinderPay) createQRIS(ctx context.Context, req entity.CreatePaymentRequest) (*entity.CreatePaymentResponse, error) {
	expiresAt := p.now().In(binderPayJakartaZone).Add(30 * time.Minute)
	requestBody := binderPayGenerateQRISRequest{
		PartnerReferenceNo: req.TrxID,
		Amount: binderPayAmount{
			Value:    formatIDR(req.Amount),
			Currency: "IDR",
		},
		ValidityPeriod: expiresAt.Format(time.RFC3339),
		AdditionalInfo: binderPayQRISGenerateAdditionalInfo{IsStatic: false},
	}

	var response binderPayGenerateQRISResponse
	if err := p.postSigned(ctx, binderPayGenerateQRISPath, "QRIS", req.TrxID, requestBody, &response); err != nil {
		return nil, err
	}
	if response.ResponseCode != "2004700" {
		return nil, binderPayResponseError(response.ResponseCode, response.ResponseMessage)
	}

	paymentURL := response.QRURL
	if paymentURL == "" {
		paymentURL = response.QRContent
	}
	if paymentURL == "" {
		return nil, errors.New("BinderPay response is missing qrUrl and qrContent")
	}

	providerReferenceID := response.AdditionalInfo.ContractID
	if providerReferenceID == "" {
		providerReferenceID = response.PartnerReferenceNo
	}

	return &entity.CreatePaymentResponse{
		Provider:            p.Name(),
		ProviderReferenceID: providerReferenceID,
		Method:              req.Method,
		PaymentURL:          paymentURL,
		Status:              StatusPending,
		TotalAmount:         parseOptionalIDR(response.Amount.Value, req.Amount),
		ExpiredAt:           response.expiredAt(),
		RawResponse:         response,
	}, nil
}

func (p *ProviderBinderPay) VerifyAndNormalizeCallback(_ context.Context, headers map[string]string, rawBody []byte) (*entity.NormalizedCallback, error) {
	callbackType, endpointPath, err := detectBinderPayCallback(rawBody)
	if err != nil {
		return nil, err
	}
	if err := p.verifyCallback(headers, rawBody, endpointPath); err != nil {
		return nil, err
	}

	switch callbackType {
	case "va":
		return p.normalizeVACallback(rawBody)
	case "qris":
		return p.normalizeQRISCallback(rawBody)
	default:
		return nil, errors.New("unsupported BinderPay callback type")
	}
}

func (p *ProviderBinderPay) GetPaymentStatus(context.Context, string, ...interface{}) (*entity.ProviderPaymentStatus, error) {
	return nil, errors.New("BinderPay payment status lookup requires channel-specific data and is not supported")
}

func (p *ProviderBinderPay) postSigned(
	ctx context.Context,
	endpointPath string,
	channelID string,
	externalID string,
	requestBody any,
	responseBody any,
) error {
	if p.BaseURL == "" {
		return errors.New("BINDERPAY_BASE_URL is required")
	}
	if p.PartnerID == "" {
		return errors.New("BINDERPAY_PARTNER_ID is required")
	}

	body, err := json.Marshal(requestBody)
	if err != nil {
		return fmt.Errorf("marshal BinderPay request: %w", err)
	}
	timestamp := p.now().In(binderPayJakartaZone).Format(time.RFC3339)
	signature, err := signBinderPayRequest(p.PrivateKey, http.MethodPost, endpointPath, timestamp, body)
	if err != nil {
		return err
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+endpointPath, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create BinderPay request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("X-TIMESTAMP", timestamp)
	httpRequest.Header.Set("X-SIGNATURE", signature)
	httpRequest.Header.Set("X-PARTNER-ID", p.PartnerID)
	httpRequest.Header.Set("X-EXTERNAL-ID", externalID)
	httpRequest.Header.Set("CHANNEL-ID", channelID)

	httpResponse, err := p.httpClient().Do(httpRequest)
	if err != nil {
		return fmt.Errorf("send BinderPay request: %w", err)
	}
	defer httpResponse.Body.Close()

	response, err := io.ReadAll(io.LimitReader(httpResponse.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read BinderPay response: %w", err)
	}
	if httpResponse.StatusCode < 200 || httpResponse.StatusCode >= 300 {
		return fmt.Errorf("BinderPay returned HTTP %d: %s", httpResponse.StatusCode, strings.TrimSpace(string(response)))
	}
	if err := json.Unmarshal(response, responseBody); err != nil {
		return fmt.Errorf("decode BinderPay response: %w", err)
	}
	return nil
}

func (p *ProviderBinderPay) verifyCallback(headers map[string]string, rawBody []byte, endpointPath string) error {
	timestampValue := headerValue(headers, "X-TIMESTAMP")
	if timestampValue == "" {
		return errors.New("missing X-TIMESTAMP header")
	}
	timestamp, err := time.Parse(time.RFC3339, timestampValue)
	if err != nil {
		return errors.New("invalid X-TIMESTAMP header")
	}
	difference := p.now().Sub(timestamp)
	if difference < 0 {
		difference = -difference
	}
	if difference > binderPayCallbackTolerance {
		return errors.New("BinderPay callback timestamp is outside the allowed five-minute window")
	}

	if partnerID := headerValue(headers, "X-PARTNER-ID"); partnerID == "" {
		return errors.New("missing X-PARTNER-ID header")
	} else if p.PartnerID != "" && partnerID != p.PartnerID {
		return errors.New("BinderPay callback partner ID mismatch")
	}
	if headerValue(headers, "X-EXTERNAL-ID") == "" {
		return errors.New("missing X-EXTERNAL-ID header")
	}

	signatureValue := headerValue(headers, "X-SIGNATURE")
	if signatureValue == "" {
		return errors.New("missing X-SIGNATURE header")
	}
	signature, err := base64.StdEncoding.DecodeString(signatureValue)
	if err != nil {
		return errors.New("invalid BinderPay callback signature encoding")
	}
	publicKey, err := parseRSAPublicKey(p.PublicKey)
	if err != nil {
		return fmt.Errorf("parse BinderPay public key: %w", err)
	}

	digest := sha256.Sum256([]byte(binderPayStringToSign(http.MethodPost, endpointPath, timestampValue, rawBody)))
	if err := rsa.VerifyPKCS1v15(publicKey, crypto.SHA256, digest[:], signature); err != nil {
		return errors.New("invalid BinderPay callback signature")
	}
	return nil
}

func (p *ProviderBinderPay) normalizeVACallback(rawBody []byte) (*entity.NormalizedCallback, error) {
	var callback binderPayVACallback
	if err := json.Unmarshal(rawBody, &callback); err != nil {
		return nil, fmt.Errorf("decode BinderPay VA callback: %w", err)
	}
	amount, err := binderPayTransactionAmount(callback.PaidAmount.Value, callback.FeeAmount.Value)
	if err != nil {
		return nil, fmt.Errorf("invalid BinderPay VA paid amount: %w", err)
	}
	if callback.TrxID == "" {
		return nil, errors.New("BinderPay VA callback is missing trxId")
	}
	if !strings.EqualFold(callback.PaidAmount.Currency, "IDR") {
		return nil, fmt.Errorf("unsupported BinderPay VA currency: %s", callback.PaidAmount.Currency)
	}

	providerReferenceID := callback.AdditionalInfo.ContractID
	if providerReferenceID == "" {
		providerReferenceID = callback.PaymentRequestID
	}
	return &entity.NormalizedCallback{
		Provider:            p.Name(),
		TrxID:               callback.TrxID,
		OrderID:             callback.TrxID,
		ProviderReferenceID: providerReferenceID,
		Method:              strings.ToLower(callback.AdditionalInfo.Channel),
		Status:              StatusPaid,
		Amount:              amount,
		Currency:            "IDR",
		PaidAt:              callback.TrxDateTime,
		RawPayload:          callback,
	}, nil
}

func (p *ProviderBinderPay) normalizeQRISCallback(rawBody []byte) (*entity.NormalizedCallback, error) {
	var callback binderPayQRISCallback
	if err := json.Unmarshal(rawBody, &callback); err != nil {
		return nil, fmt.Errorf("decode BinderPay QRIS callback: %w", err)
	}
	amount, err := binderPayTransactionAmount(callback.Amount.Value, callback.FeeAmount.Value)
	if err != nil {
		return nil, fmt.Errorf("invalid BinderPay QRIS amount: %w", err)
	}
	if callback.OriginalPartnerReferenceNo == "" {
		return nil, errors.New("BinderPay QRIS callback is missing originalPartnerReferenceNo")
	}
	if !strings.EqualFold(callback.Amount.Currency, "IDR") {
		return nil, fmt.Errorf("unsupported BinderPay QRIS currency: %s", callback.Amount.Currency)
	}
	status, err := normalizeBinderPayQRISStatus(callback.LatestTransactionStatus)
	if err != nil {
		return nil, err
	}

	providerReferenceID := callback.AdditionalInfo.ContractID
	if providerReferenceID == "" {
		providerReferenceID = callback.OriginalReferenceNo
	}
	return &entity.NormalizedCallback{
		Provider:            p.Name(),
		TrxID:               callback.OriginalPartnerReferenceNo,
		OrderID:             callback.OriginalPartnerReferenceNo,
		ProviderReferenceID: providerReferenceID,
		Method:              "qris",
		Status:              status,
		Amount:              amount,
		Currency:            "IDR",
		RawPayload:          callback,
	}, nil
}

func detectBinderPayCallback(rawBody []byte) (string, string, error) {
	var discriminator struct {
		TrxID                      string `json:"trxId"`
		PaymentRequestID           string `json:"paymentRequestId"`
		OriginalPartnerReferenceNo string `json:"originalPartnerReferenceNo"`
		LatestTransactionStatus    string `json:"latestTransactionStatus"`
	}
	if err := json.Unmarshal(rawBody, &discriminator); err != nil {
		return "", "", fmt.Errorf("decode BinderPay callback: %w", err)
	}
	if discriminator.TrxID != "" || discriminator.PaymentRequestID != "" {
		return "va", binderPayVACallbackPath, nil
	}
	if discriminator.OriginalPartnerReferenceNo != "" || discriminator.LatestTransactionStatus != "" {
		return "qris", binderPayQRISCallbackPath, nil
	}
	return "", "", errors.New("unrecognized BinderPay callback payload")
}

func binderPayPaymentMethod(method string) (paymentType string, channel string, err error) {
	normalized := strings.ToUpper(strings.TrimSpace(method))
	if normalized == "QRIS" {
		return "qris", "QRIS", nil
	}
	normalized = strings.TrimPrefix(normalized, "VA_")
	normalized = strings.TrimPrefix(normalized, "VA-")
	if _, ok := binderPayVAChannels[normalized]; !ok {
		return "", "", fmt.Errorf("unsupported BinderPay payment method: %s", method)
	}
	return "va", normalized, nil
}

func normalizeBinderPayQRISStatus(status string) (string, error) {
	switch status {
	case "00":
		return StatusPaid, nil
	case "01", "02", "03":
		return StatusPending, nil
	case "04":
		return "refunded", nil
	case "05", "06":
		return StatusFailed, nil
	case "07":
		return "", errors.New("BinderPay QRIS transaction was not found")
	default:
		return "", fmt.Errorf("unsupported BinderPay QRIS transaction status: %s", status)
	}
}

func signBinderPayRequest(privateKeyPEM, method, endpointPath, timestamp string, body []byte) (string, error) {
	privateKey, err := parseRSAPrivateKey(privateKeyPEM)
	if err != nil {
		return "", fmt.Errorf("parse BinderPay private key: %w", err)
	}
	digest := sha256.Sum256([]byte(binderPayStringToSign(method, endpointPath, timestamp, body)))
	signature, err := rsa.SignPKCS1v15(rand.Reader, privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign BinderPay request: %w", err)
	}
	return base64.StdEncoding.EncodeToString(signature), nil
}

func binderPayStringToSign(method, endpointPath, timestamp string, body []byte) string {
	bodyDigest := sha256.Sum256(body)
	return strings.ToUpper(method) + ":" + endpointPath + ":" + hex.EncodeToString(bodyDigest[:]) + ":" + timestamp
}

func parseRSAPrivateKey(value string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(normalizePEM(value)))
	if block == nil {
		return nil, errors.New("invalid PEM data")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return rsaKey, nil
		}
		return nil, errors.New("private key is not RSA")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	return key, nil
}

func parseRSAPublicKey(value string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(normalizePEM(value)))
	if block == nil {
		return nil, errors.New("invalid PEM data")
	}
	if publicKey, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		if rsaKey, ok := publicKey.(*rsa.PublicKey); ok {
			return rsaKey, nil
		}
		return nil, errors.New("public key is not RSA")
	}
	if publicKey, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return publicKey, nil
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	publicKey, ok := certificate.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("certificate public key is not RSA")
	}
	return publicKey, nil
}

func parseIDR(value string) (int64, error) {
	rational, ok := new(big.Rat).SetString(value)
	if !ok {
		return 0, fmt.Errorf("invalid amount %q", value)
	}
	if !rational.IsInt() {
		return 0, fmt.Errorf("amount %q contains fractional rupiah", value)
	}
	if !rational.Num().IsInt64() {
		return 0, fmt.Errorf("amount %q is outside int64 range", value)
	}
	amount := rational.Num().Int64()
	if amount <= 0 {
		return 0, fmt.Errorf("amount must be greater than zero")
	}
	return amount, nil
}

func binderPayTransactionAmount(totalValue, feeValue string) (int64, error) {
	total, err := parseIDR(totalValue)
	if err != nil {
		return 0, err
	}
	if feeValue == "" {
		return total, nil
	}
	fee, err := parseNonNegativeIDR(feeValue)
	if err != nil {
		return 0, fmt.Errorf("invalid fee amount: %w", err)
	}
	amount := total - fee
	if amount <= 0 {
		return 0, errors.New("transaction amount after fee must be greater than zero")
	}
	return amount, nil
}

func parseNonNegativeIDR(value string) (int64, error) {
	rational, ok := new(big.Rat).SetString(value)
	if !ok {
		return 0, fmt.Errorf("invalid amount %q", value)
	}
	if !rational.IsInt() {
		return 0, fmt.Errorf("amount %q contains fractional rupiah", value)
	}
	if !rational.Num().IsInt64() {
		return 0, fmt.Errorf("amount %q is outside int64 range", value)
	}
	amount := rational.Num().Int64()
	if amount < 0 {
		return 0, errors.New("amount must not be negative")
	}
	return amount, nil
}

func parseOptionalIDR(value string, fallback int64) int64 {
	amount, err := parseIDR(value)
	if err != nil {
		return fallback
	}
	return amount
}

func formatIDR(amount int64) string {
	return fmt.Sprintf("%d.00", amount)
}

func binderPayVAName(description, userID, fallback string) string {
	value := description
	if value == "" {
		value = userID
	}
	if value == "" {
		value = fallback
	}
	if value == "" {
		value = "Payment"
	}

	var builder strings.Builder
	for _, character := range value {
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '_' || character == '-' || character == ' ' {
			builder.WriteRune(character)
		}
	}
	value = strings.TrimSpace(builder.String())
	if len(value) > 24 {
		value = strings.TrimSpace(value[:24])
	}
	if len(value) < 5 {
		value = strings.TrimSpace(value + " Payment")
	}
	if len(value) > 24 {
		value = value[:24]
	}
	return value
}

func headerValue(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func normalizePEM(value string) string {
	return strings.ReplaceAll(strings.TrimSpace(value), `\n`, "\n")
}

func binderPayResponseError(code, message string) error {
	if code == "" && message == "" {
		return errors.New("BinderPay returned an empty response")
	}
	return fmt.Errorf("BinderPay error code=%s message=%s", code, message)
}

func (p *ProviderBinderPay) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *ProviderBinderPay) httpClient() *http.Client {
	if p.HTTPClient != nil {
		return p.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

type binderPayAmount struct {
	Value    string `json:"value"`
	Currency string `json:"currency"`
}

type binderPayAdditionalInfo struct {
	Channel    string `json:"channel"`
	ContractID string `json:"contractId,omitempty"`
}

type binderPayCreateVARequest struct {
	VirtualAccountName    string                  `json:"virtualAccountName"`
	TrxID                 string                  `json:"trxId"`
	TotalAmount           binderPayAmount         `json:"totalAmount"`
	VirtualAccountTrxType string                  `json:"virtualAccountTrxType"`
	ExpiredDate           string                  `json:"expiredDate"`
	AdditionalInfo        binderPayAdditionalInfo `json:"additionalInfo"`
}

type binderPayCreateVAResponse struct {
	ResponseCode       string `json:"responseCode"`
	ResponseMessage    string `json:"responseMessage"`
	VirtualAccountData struct {
		PartnerServiceID      string                  `json:"partnerServiceId"`
		CustomerNo            string                  `json:"customerNo"`
		VirtualAccountNo      string                  `json:"virtualAccountNo"`
		VirtualAccountName    string                  `json:"virtualAccountName"`
		TrxID                 string                  `json:"trxId"`
		TotalAmount           binderPayAmount         `json:"totalAmount"`
		FeeAmount             binderPayAmount         `json:"feeAmount"`
		VirtualAccountTrxType string                  `json:"virtualAccountTrxType"`
		ExpiredDate           string                  `json:"expiredDate"`
		AdditionalInfo        binderPayAdditionalInfo `json:"additionalInfo"`
	} `json:"virtualAccountData"`
}

type binderPayQRISGenerateAdditionalInfo struct {
	IsStatic   bool   `json:"isStatic"`
	ContractID string `json:"contractId,omitempty"`
	ExpiredAt  string `json:"expiredAt,omitempty"`
}

type binderPayGenerateQRISRequest struct {
	PartnerReferenceNo string                              `json:"partnerReferenceNo"`
	Amount             binderPayAmount                     `json:"amount"`
	ValidityPeriod     string                              `json:"validityPeriod"`
	AdditionalInfo     binderPayQRISGenerateAdditionalInfo `json:"additionalInfo"`
}

type binderPayGenerateQRISResponse struct {
	ResponseCode       string                              `json:"responseCode"`
	ResponseMessage    string                              `json:"responseMessage"`
	PartnerReferenceNo string                              `json:"partnerReferenceNo"`
	QRURL              string                              `json:"qrUrl"`
	QRContent          string                              `json:"qrContent"`
	Amount             binderPayAmount                     `json:"amount"`
	FeeAmount          binderPayAmount                     `json:"feeAmount"`
	AdditionalInfo     binderPayQRISGenerateAdditionalInfo `json:"additionalInfo"`
	ExpiredAt          string                              `json:"expiredAt"`
}

func (r binderPayGenerateQRISResponse) expiredAt() string {
	if r.ExpiredAt != "" {
		return r.ExpiredAt
	}
	return r.AdditionalInfo.ExpiredAt
}

type binderPayVACallback struct {
	PartnerServiceID   string                  `json:"partnerServiceId"`
	CustomerNo         string                  `json:"customerNo"`
	VirtualAccountNo   string                  `json:"virtualAccountNo"`
	VirtualAccountName string                  `json:"virtualAccountName"`
	TrxID              string                  `json:"trxId"`
	PaymentRequestID   string                  `json:"paymentRequestId"`
	PaidAmount         binderPayAmount         `json:"paidAmount"`
	FeeAmount          binderPayAmount         `json:"feeAmount"`
	TrxDateTime        string                  `json:"trxDateTime"`
	ReferenceNo        json.RawMessage         `json:"referenceNo"`
	AdditionalInfo     binderPayAdditionalInfo `json:"additionalInfo"`
}

type binderPayQRISCallbackAdditionalInfo struct {
	Channel    string `json:"channel"`
	ContractID string `json:"contractId"`
	BrandName  string `json:"brandName"`
	RRN        string `json:"rrn"`
	BuyerRef   string `json:"buyerRef"`
	TerminalID string `json:"terminalId"`
	NMID       string `json:"nmid"`
}

type binderPayQRISCallback struct {
	OriginalReferenceNo        string                              `json:"originalReferenceNo"`
	OriginalPartnerReferenceNo string                              `json:"originalPartnerReferenceNo"`
	LatestTransactionStatus    string                              `json:"latestTransactionStatus"`
	Amount                     binderPayAmount                     `json:"amount"`
	FeeAmount                  binderPayAmount                     `json:"feeAmount"`
	AdditionalInfo             binderPayQRISCallbackAdditionalInfo `json:"additionalInfo"`
}
