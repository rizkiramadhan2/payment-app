# Testing GPay QRIS

This guide exercises the **GPay sandbox API** without configuring RSA keys or Telegram. It assumes PostgreSQL, RabbitMQ, payment-service, and payment-integration-service are available. Use test data only: the callback simulates a successful payment; it does not verify a real QRIS transfer.

## 1. Prepare the services

Apply the payment-service migrations through `000006` before starting the services. In particular:

- `000004` adds `payments.method`.
- `000005` adds the generic one-time callback-action table.
- `000006` adds the GPay `requested_amount` column and pending-nominal uniqueness index.

If you use `golang-migrate` from the repository root and have a working PostgreSQL connection:

```sh
migrate -path payment-service/migrations -database "$DATABASE_URL" up
```

The existing `000004` migration was renamed from `.up.sql.sql` to `.up.sql` so the migration runner can recognize it. If your database was migrated previously, check its migration version before running `up` again.

Configure **payment-integration-service** (in its environment or `.env`):

```dotenv
PORT=8081
PAYMENT_SERVICE_URL=http://localhost:8080
INTERNAL_SERVICE_TOKEN=replace-with-the-same-long-random-secret-in-both-services
GPAY_SANDBOX=true
GPAY_PUBLIC_BASE_URL=http://localhost:8081
GPAY_STATIC_QRIS=REPLACE_WITH_YOUR_COMPLETE_STATIC_QRIS_PAYLOAD
```

`GPAY_STATIC_QRIS` must be an actual static QRIS payload with a valid CRC—not the shortened placeholder in `.env.example`. For local testing the public base URL can be `http://localhost:8081`; if calling from another machine, use a URL reachable from that machine. The URL returned to clients is based on this setting.

Configure **payment-service**:

```dotenv
PORT=8080
DATABASE_URL=postgres://YOUR_USER:YOUR_PASSWORD@localhost:5460/YOUR_DATABASE?sslmode=disable
RABBITMQ_URL=amqp://YOUR_USER:YOUR_PASSWORD@localhost:5672/
PAYMENT_INTEGRATION_URL=http://localhost:8081
PUBLIC_BASE_URL=http://localhost:8080
INTERNAL_SERVICE_TOKEN=replace-with-the-same-long-random-secret-in-both-services
```

Use the same `INTERNAL_SERVICE_TOKEN` in both services. Ensure PostgreSQL, RabbitMQ, and migrations are ready, then start payment-integration-service and payment-service using your normal development commands. For a local Go installation, from each service directory you can run `/usr/local/go/bin/go run .` in separate terminals. No `GPAY_PUBLIC_KEY`, `GPAY_PRIVATE_KEY`, or Telegram configuration is needed with `GPAY_SANDBOX=true`.

## 2. Create a GPay payment

Call **payment-service**, not payment-integration-service. It creates the local payment, allocates the nominal, and calls the integration service:

```sh
curl --request POST 'http://localhost:8080/v1/payments' \
  --header 'Content-Type: application/json' \
  --data '{
    "order_id": "GPAY-TEST-001",
    "user_id": "sandbox-user",
    "provider": "gpay",
    "amount": 10000,
    "currency": "IDR",
    "method": "qris",
    "description": "GPay sandbox QRIS"
  }'
```

The response includes:

```json
{
  "trx_id": "TRX-...",
  "provider": "gpay",
  "provider_reference_id": "10001",
  "amount": 10001,
  "status": "pending",
  "method": "qris",
  "payment_url": "<dynamic QRIS payload>",
  "callback_url": "http://localhost:8081/v1/gpay/sandbox/callbacks/<one-time-token>/10001"
}
```

The values above are **illustrative**. The system adds an available `001`–`400` amount to the requested Rp 10,000. `10001` is only the first possible value; use the actual `amount`, `trx_id`, and `callback_url` from your response. `payment_url` contains the dynamic QRIS string, **not** a hosted checkout page. The internal `trx_id` remains a UUID-style value; the payable nominal string is GPay's provider reference and callback identifier.

## 3. Simulate the callback

Send an empty **POST** to the exact `callback_url` returned by the create request:

```sh
curl --request POST \
  'http://localhost:8081/v1/gpay/sandbox/callbacks/<one-time-token>/<actual-nominal>'
```

Do not replace the callback URL with just the nominal. It contains a secret, one-time token; the service checks that the nominal matches the linked payment and claims the token before sending the callback. No request body or RSA headers are needed from you. Internally, the sandbox signs a payment callback with an ephemeral key and passes it through the normal payment-service → integration-service verification and status-update flow.

A successful request returns a message similar to:

```json
{"message":"sandbox callback sent","nominal":"10001"}
```

A second POST to the same URL returns `409` because the token is already consumed. A wrong nominal does **not** consume the token. A token is consumed on the first valid attempt even if downstream delivery fails; create a new test payment rather than retrying the same token. **Do not share or log the callback URL:** anyone with it can trigger this sandbox payment.

## 4. Check the payment status

Query payment-service using the **internal `trx_id`** returned in step 2, not the nominal:

```sh
curl 'http://localhost:8080/v1/payments/TRX-REPLACE_WITH_THE_CREATED_ID'
```

The expected `status` is `completed`, with `amount` equal to the payable nominal and `requested_amount` equal to the original requested amount. For example, the fields may be:

```json
{
  "provider": "gpay",
  "requested_amount": 10000,
  "amount": 10001,
  "provider_reference_id": {"String":"10001","Valid":true},
  "status": "completed"
}
```

`provider_reference_id` is a Go `sql.NullString` in the existing payment detail response, so it currently appears as an object there. Payment status comes directly from the payment-service database; the integration-service status endpoint is not used for GPay.

## Troubleshooting

- **Payment creation fails:** check `GPAY_STATIC_QRIS` (complete payload and correct CRC), database migrations, `PAYMENT_SERVICE_URL`, and the shared internal token. Payment-service requires RabbitMQ at startup.
- **No `callback_url`:** check that `GPAY_SANDBOX=true` on **payment-integration-service**, that `GPAY_PUBLIC_BASE_URL` is set, and that you called the payment-service create endpoint.
- **Callback request fails:** use `POST`, not `GET`; use the exact returned token and nominal; check that both services are reachable and the payment is still pending and unexpired (the default payment expiry is 30 minutes).
- **Production mode (`GPAY_SANDBOX=false`):** `callback_url` is omitted. Configure the RSA keys, Telegram bot/chat, and public integration URL instead. The production callback verifier still requires a valid signature and timestamp.

> **Limit of nominal-only identification:** after a nominal is reused, a late external transaction containing only that amount cannot be identified with certainty. The sandbox token protects the manual action but does not make real QRIS transfers identifiable beyond their nominal.
