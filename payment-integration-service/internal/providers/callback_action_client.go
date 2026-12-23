package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var ErrCallbackActionNotFound = errors.New("callback action not found")

type CallbackActionClient interface {
	Create(ctx context.Context, token, trxID string) (storedToken string, created bool, err error)
	Get(ctx context.Context, token string) (*CallbackAction, error)
	Claim(ctx context.Context, token string) (bool, error)
	CallbackURL(provider string) (string, error)
}

type CallbackAction struct {
	Token    string                `json:"token"`
	Consumed bool                  `json:"consumed"`
	Payment  CallbackActionPayment `json:"payment"`
}

type CallbackActionPayment struct {
	TrxID               string `json:"trx_id"`
	OrderID             string `json:"order_id"`
	Provider            string `json:"provider"`
	ProviderReferenceID string `json:"provider_reference_id"`
	Method              string `json:"method"`
	Status              string `json:"status"`
	Amount              int64  `json:"amount"`
	Currency            string `json:"currency"`
}

type PaymentServiceCallbackActionClient struct {
	BaseURL       string
	InternalToken string
	HTTPClient    *http.Client
}

func NewPaymentServiceCallbackActionClient(baseURL, internalToken string) *PaymentServiceCallbackActionClient {
	return &PaymentServiceCallbackActionClient{
		BaseURL:       strings.TrimRight(baseURL, "/"),
		InternalToken: internalToken,
		HTTPClient:    &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *PaymentServiceCallbackActionClient) Create(ctx context.Context, token, trxID string) (string, bool, error) {
	var response struct {
		Token   string `json:"token"`
		Created bool   `json:"created"`
	}
	path := "/v1/internal/callback-actions/" + url.PathEscape(token)
	if err := c.requestJSON(ctx, http.MethodPut, path, map[string]string{"trx_id": trxID}, &response); err != nil {
		return "", false, err
	}
	return response.Token, response.Created, nil
}

func (c *PaymentServiceCallbackActionClient) Get(ctx context.Context, token string) (*CallbackAction, error) {
	var response CallbackAction
	path := "/v1/internal/callback-actions/" + url.PathEscape(token)
	if err := c.requestJSON(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

func (c *PaymentServiceCallbackActionClient) Claim(ctx context.Context, token string) (bool, error) {
	var response struct {
		Claimed bool `json:"claimed"`
	}
	path := "/v1/internal/callback-actions/" + url.PathEscape(token)
	if err := c.requestJSON(ctx, http.MethodPost, path, map[string]any{}, &response); err != nil {
		return false, err
	}
	return response.Claimed, nil
}

func (c *PaymentServiceCallbackActionClient) CallbackURL(provider string) (string, error) {
	if c == nil || c.BaseURL == "" {
		return "", errors.New("PAYMENT_SERVICE_URL is required")
	}
	return c.BaseURL + "/v1/payments/callbacks/" + url.PathEscape(provider), nil
}

func (c *PaymentServiceCallbackActionClient) requestJSON(ctx context.Context, method, path string, payload any, result any) error {
	if c == nil || c.BaseURL == "" {
		return errors.New("PAYMENT_SERVICE_URL is required")
	}
	if c.InternalToken == "" {
		return errors.New("INTERNAL_SERVICE_TOKEN is required")
	}

	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("X-Internal-Token", c.InternalToken)
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := c.httpClient().Do(request)
	if err != nil {
		return fmt.Errorf("call payment service: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, gpayMaxResponseBody))
	if err != nil {
		return err
	}
	if response.StatusCode == http.StatusNotFound {
		return ErrCallbackActionNotFound
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("payment service returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(responseBody)))
	}
	if result != nil {
		if err := json.Unmarshal(responseBody, result); err != nil {
			return fmt.Errorf("decode payment service response: %w", err)
		}
	}
	return nil
}

func (c *PaymentServiceCallbackActionClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}
