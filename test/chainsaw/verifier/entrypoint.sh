#!/bin/sh
# Run S3 operations using the flat COSI Secret mounted at /conf.
set -eu

OP="${1:-idle}"
case "$OP" in
  idle) exec sleep infinity ;;
esac
shift

expect_error() {
  CODE="$1"
  shift
  if ERR=$("$0" "$@" 2>&1); then
    echo "Expected $CODE from $1, but the operation succeeded." >&2
    exit 4
  fi
  if ! printf '%s\n' "$ERR" | grep -Fq "An error occurred ($CODE)"; then
    printf 'Expected %s from %s, got:\n%s\n' "$CODE" "$1" "$ERR" >&2
    exit 5
  fi
}

case "$OP" in
  expect-denied) expect_error AccessDenied "$@"; exit ;;
  expect-revoked) expect_error InvalidAccessKeyId "$@"; exit ;;
esac

# Read the mount on each invocation so a running Pod can be reused via exec.
CONF="${COSI_SECRET_DIR:-/conf}"
for KEY in BUCKET_NAME AWS_ENDPOINT_URL AWS_DEFAULT_REGION AWS_S3_ADDRESSING_STYLE AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY; do
  if [ ! -s "$CONF/$KEY" ]; then
    echo "Missing or empty COSI Secret key: $KEY" >&2
    exit 1
  fi
  export "$KEY=$(cat "$CONF/$KEY")"
done
if [ "$AWS_S3_ADDRESSING_STYLE" != path ]; then
  echo 'Expected AWS_S3_ADDRESSING_STYLE=path.' >&2
  exit 1
fi

s3() {
  aws s3api --endpoint-url "$AWS_ENDPOINT_URL" "$@" --bucket "$BUCKET_NAME"
}

case "$OP" in
  head-bucket)
    s3 head-bucket
    ;;
  put-object)
    BODY=$(mktemp)
    trap 'rm -f "$BODY"' EXIT
    printf '%s' "$2" > "$BODY"
    s3 put-object --key "$1" --body "$BODY"
    ;;
  get-object)
    BODY=$(mktemp)
    trap 'rm -f "$BODY"' EXIT
    s3 get-object --key "$1" "$BODY" >/dev/null
    jq -eRs --arg want "$2" '. == $want' "$BODY" >/dev/null || {
      echo "Unexpected content for object $1." >&2
      exit 2
    }
    ;;
  list-objects)
    KEYS=$(s3 list-objects-v2 --query 'Contents[].Key' --output text)
    for KEY in "$@"; do
      printf '%s\n' "$KEYS" | tr '\t' '\n' | grep -Fxq -- "$KEY" || {
        echo "ListObjectsV2 did not return $KEY." >&2
        exit 3
      }
    done
    ;;
  delete-object)
    s3 delete-object --key "$1"
    ;;
  *)
    echo "Unknown verifier operation: $OP" >&2
    exit 64
    ;;
esac
