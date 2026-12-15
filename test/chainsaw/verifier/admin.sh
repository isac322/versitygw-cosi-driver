#!/bin/sh
# Run S3 and VersityGW admin operations using the test gateway's root account.
set -eu

: "${ROOT_ACCESS_KEY:?ROOT_ACCESS_KEY must be set}"
: "${ROOT_SECRET_KEY:?ROOT_SECRET_KEY must be set}"
export AWS_ACCESS_KEY_ID="$ROOT_ACCESS_KEY"
export AWS_SECRET_ACCESS_KEY="$ROOT_SECRET_KEY"
export AWS_DEFAULT_REGION="${AWS_DEFAULT_REGION:-us-east-1}"

S3="${S3_ENDPOINT:-http://versitygw.versitygw-system.svc.cluster.local:7070}"
ADMIN="${ADMIN_ENDPOINT:-http://versitygw.versitygw-system.svc.cluster.local:7071}"

OP="$1"
shift
s3() {
  aws s3api --endpoint-url "$S3" "$@"
}

case "$OP" in
  create-bucket)
    s3 create-bucket --bucket "$1"
    ;;
  head-bucket-by-name)
    s3 head-bucket --bucket "$1"
    ;;
  head-bucket-not-found)
    if ERR=$(s3 head-bucket --bucket "$1" 2>&1); then
      echo "Expected HeadBucket to return not found for $1." >&2
      exit 4
    fi
    if ! printf '%s\n' "$ERR" | grep -Eq 'An error occurred \((404|NoSuchBucket)\) when calling the HeadBucket operation'; then
      printf 'Expected HeadBucket to return not found for %s, got:\n%s\n' "$1" "$ERR" >&2
      exit 5
    fi
    ;;
  put-object)
    BODY=$(mktemp)
    trap 'rm -f "$BODY"' EXIT
    printf '%s' "$3" > "$BODY"
    s3 put-object --bucket "$1" --key "$2" --body "$BODY"
    ;;
  get-object)
    BODY=$(mktemp)
    trap 'rm -f "$BODY"' EXIT
    s3 get-object --bucket "$1" --key "$2" "$BODY" >/dev/null
    jq -eRs --arg want "$3" '. == $want' "$BODY" >/dev/null || {
      echo "Unexpected content for object $2." >&2
      exit 2
    }
    ;;
  delete-object)
    s3 delete-object --bucket "$1" --key "$2"
    ;;
  assert-user-present|assert-user-absent)
    # The v1.12.0 admin API returns XML and includes plaintext secrets.
    # Require a successful response and match the exact Access element.
    USERS=$(curl -fsS --max-time 15 -X PATCH "$ADMIN/list-users" \
      --aws-sigv4 "aws:amz:$AWS_DEFAULT_REGION:s3" \
      --user "$AWS_ACCESS_KEY_ID:$AWS_SECRET_ACCESS_KEY")
    case "$USERS" in
      *'<ListUserAccountsResult>'*'</ListUserAccountsResult>') ;;
      *) echo 'Unexpected list-users response format.' >&2; exit 6 ;;
    esac
    if printf '%s\n' "$USERS" | grep -Fq "<Access>$1</Access>"; then
      [ "$OP" = assert-user-present ] || { echo 'Revoked account is still present.' >&2; exit 6; }
    else
      [ "$OP" = assert-user-absent ] || { echo 'Granted account is missing.' >&2; exit 6; }
    fi
    ;;
  *)
    echo "Unknown admin verifier operation: $OP" >&2
    exit 64
    ;;
esac
