package services

import (
	"context"
	"database/sql"
	"errors"

	"github.com/jmoiron/sqlx"
)

var ErrCallbackActionNotFound = errors.New("callback action not found")

type CallbackActionService struct {
	DB *sqlx.DB
}

type CallbackAction struct {
	Token    string              `json:"token"`
	Consumed bool                `json:"consumed"`
	Payment  CallbackPaymentView `json:"payment"`
}

type CallbackPaymentView struct {
	TrxID               string `json:"trx_id"`
	OrderID             string `json:"order_id"`
	Provider            string `json:"provider"`
	ProviderReferenceID string `json:"provider_reference_id"`
	Method              string `json:"method"`
	Status              string `json:"status"`
	Amount              int64  `json:"amount"`
	Currency            string `json:"currency"`
}

func NewCallbackActionService(db *sqlx.DB) *CallbackActionService {
	return &CallbackActionService{DB: db}
}

func (s *CallbackActionService) Create(ctx context.Context, token, trxID string) (string, bool, error) {
	if token == "" || trxID == "" {
		return "", false, errors.New("token and trx_id are required")
	}

	result, err := s.DB.ExecContext(ctx, `
		INSERT INTO payment_callback_actions (token, trx_id)
		SELECT $1, trx_id
		FROM payments
		WHERE trx_id = $2
		ON CONFLICT (trx_id) DO NOTHING
	`, token, trxID)
	if err != nil {
		return "", false, err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return "", false, err
	}
	if rowsAffected == 1 {
		return token, true, nil
	}

	var existing struct {
		Token    string       `db:"token"`
		Consumed sql.NullTime `db:"consumed_at"`
	}
	if err := s.DB.GetContext(ctx, &existing, `
		SELECT token, consumed_at FROM payment_callback_actions WHERE trx_id = $1
	`, trxID); err != nil {
		return "", false, err
	}
	if existing.Consumed.Valid {
		return "", false, errors.New("callback action already used")
	}
	return existing.Token, false, nil
}

func (s *CallbackActionService) Get(ctx context.Context, token string) (*CallbackAction, error) {
	var row struct {
		Token               string         `db:"token"`
		ConsumedAt          sql.NullTime   `db:"consumed_at"`
		TrxID               string         `db:"trx_id"`
		OrderID             string         `db:"order_id"`
		Provider            string         `db:"provider"`
		ProviderReferenceID sql.NullString `db:"provider_reference_id"`
		Method              string         `db:"method"`
		Status              string         `db:"status"`
		Amount              int64          `db:"amount"`
		Currency            string         `db:"currency"`
	}
	if err := s.DB.GetContext(ctx, &row, `
		SELECT
			a.token,
			a.consumed_at,
			p.trx_id,
			p.order_id,
			p.provider,
			p.provider_reference_id,
			p.method,
			p.status,
			p.amount,
			p.currency
		FROM payment_callback_actions a
		JOIN payments p ON p.trx_id = a.trx_id
		WHERE a.token = $1
	`, token); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrCallbackActionNotFound
		}
		return nil, err
	}

	providerReferenceID := row.ProviderReferenceID.String
	if providerReferenceID == "" {
		providerReferenceID = row.TrxID
	}
	return &CallbackAction{
		Token:    row.Token,
		Consumed: row.ConsumedAt.Valid,
		Payment: CallbackPaymentView{
			TrxID:               row.TrxID,
			OrderID:             row.OrderID,
			Provider:            row.Provider,
			ProviderReferenceID: providerReferenceID,
			Method:              row.Method,
			Status:              row.Status,
			Amount:              row.Amount,
			Currency:            row.Currency,
		},
	}, nil
}

func (s *CallbackActionService) Claim(ctx context.Context, token string) (bool, error) {
	result, err := s.DB.ExecContext(ctx, `
		UPDATE payment_callback_actions AS action
		SET consumed_at = NOW(), updated_at = NOW()
		FROM payments AS payment
		WHERE action.token = $1
		  AND action.consumed_at IS NULL
		  AND payment.trx_id = action.trx_id
		  AND payment.status = 'pending'
		  AND payment.payment_url IS NOT NULL
		  AND payment.expires_at > NOW()
	`, token)
	if err != nil {
		return false, err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if rowsAffected == 1 {
		return true, nil
	}

	var exists bool
	if err := s.DB.GetContext(ctx, &exists, `
		SELECT EXISTS (
			SELECT 1 FROM payment_callback_actions WHERE token = $1
		)
	`, token); err != nil {
		return false, err
	}
	if !exists {
		return false, ErrCallbackActionNotFound
	}
	return false, nil
}
