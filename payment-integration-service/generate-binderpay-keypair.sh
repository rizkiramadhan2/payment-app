#!/bin/sh

set -eu

usage() {
    cat <<'EOF'
Usage: ./generate-binderpay-keypair.sh [--force]

Generates an RSA-2048 key pair for BinderPay:
  - Stores the private key in .env as BINDERPAY_PRIVATE_KEY.
  - Writes binderpay-partner-public.pem for upload to BinderPay.

Options:
  --force  Replace an existing BINDERPAY_PRIVATE_KEY and public key file.
  --help   Show this help.

Optional environment variables (primarily for automation/tests):
  BINDERPAY_ENV_FILE         Override the target .env path.
  BINDERPAY_PUBLIC_KEY_FILE  Override the public key output path.
EOF
}

force=false
case "${1:-}" in
    "") ;;
    --force) force=true ;;
    --help|-h)
        usage
        exit 0
        ;;
    *)
        usage >&2
        exit 2
        ;;
esac

if [ "$#" -gt 1 ]; then
    usage >&2
    exit 2
fi

if ! command -v openssl >/dev/null 2>&1; then
    printf 'Error: openssl is required but was not found.\n' >&2
    exit 1
fi

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
env_file=${BINDERPAY_ENV_FILE:-"$script_dir/.env"}
public_key_file=${BINDERPAY_PUBLIC_KEY_FILE:-"$script_dir/binderpay-partner-public.pem"}

if [ -f "$env_file" ] && grep -q '^BINDERPAY_PRIVATE_KEY=' "$env_file" && [ "$force" != true ]; then
    printf 'Error: BINDERPAY_PRIVATE_KEY already exists in %s. Use --force to rotate it.\n' "$env_file" >&2
    exit 1
fi

if [ -e "$public_key_file" ] && [ "$force" != true ]; then
    printf 'Error: %s already exists. Use --force to replace it.\n' "$public_key_file" >&2
    exit 1
fi

umask 077
temporary_dir=$(mktemp -d "${TMPDIR:-/tmp}/binderpay-keypair.XXXXXX")
trap 'rm -rf "$temporary_dir"' EXIT HUP INT TERM

private_key_file="$temporary_dir/private.pem"
generated_public_key_file="$temporary_dir/public.pem"
updated_env_file="$temporary_dir/env"

openssl genpkey \
    -algorithm RSA \
    -pkeyopt rsa_keygen_bits:2048 \
    -out "$private_key_file" \
    >/dev/null 2>&1
openssl pkey \
    -in "$private_key_file" \
    -pubout \
    -out "$generated_public_key_file" \
    >/dev/null 2>&1

# Keep the PEM in one dotenv-safe line. The provider expands literal \n values.
private_key_value=
while IFS= read -r line || [ -n "$line" ]; do
    if [ -z "$private_key_value" ]; then
        private_key_value=$line
    else
        private_key_value="${private_key_value}\\n${line}"
    fi
done < "$private_key_file"
private_key_entry="BINDERPAY_PRIVATE_KEY=\"${private_key_value}\""

found=false
if [ -f "$env_file" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
        case "$line" in
            BINDERPAY_PRIVATE_KEY=*)
                printf '%s\n' "$private_key_entry" >> "$updated_env_file"
                found=true
                ;;
            *)
                printf '%s\n' "$line" >> "$updated_env_file"
                ;;
        esac
    done < "$env_file"
fi

if [ "$found" != true ]; then
    printf '%s\n' "$private_key_entry" >> "$updated_env_file"
fi

mkdir -p "$(dirname -- "$env_file")" "$(dirname -- "$public_key_file")"
cp "$generated_public_key_file" "$public_key_file"
chmod 0644 "$public_key_file"
cp "$updated_env_file" "$env_file"
chmod 0600 "$env_file"

printf 'BinderPay partner key pair generated successfully.\n'
printf 'Private key: stored as BINDERPAY_PRIVATE_KEY in %s\n' "$env_file"
printf 'Public key: %s\n' "$public_key_file"
printf 'Upload the public key file to BinderPay; never upload or share the private key.\n'
