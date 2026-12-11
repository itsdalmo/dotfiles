set +x
if [[ $# -eq 0 || $1 == -* ]]; then
  echo "Usage: awsv PROFILE [-- COMMAND [ARG ...]]" >&2
  exit 2
fi
profile=$1
shift
if [[ ${1:-} == -- ]]; then shift; fi
if [[ $# -eq 0 ]]; then set -- "${SHELL:-sh}"; fi

# Resolve the requested profile even when called inside another AWS session.
unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_SECURITY_TOKEN
unset AWS_ACCOUNT_ID AWS_CREDENTIAL_EXPIRATION AWS_PROFILE AWS_DEFAULT_PROFILE
region=$(aws configure get region --profile "$profile" 2>/dev/null || true)
if [[ -n $region ]]; then
  export AWS_REGION=$region AWS_DEFAULT_REGION=$region
fi
unset region
credentials=$(aws configure export-credentials --profile "$profile" --format env-no-export)
while IFS= read -r assignment; do
  case "$assignment" in
    AWS_ACCESS_KEY_ID=*|AWS_SECRET_ACCESS_KEY=*|AWS_SESSION_TOKEN=*|AWS_CREDENTIAL_EXPIRATION=*)
      # shellcheck disable=SC2163 # Export the matched NAME=value pair.
      export "$assignment" ;;
  esac
done <<< "$credentials"
unset credentials assignment

if [[ -z ${AWS_SESSION_TOKEN:-} || -z ${AWS_ACCESS_KEY_ID:-} || -z ${AWS_SECRET_ACCESS_KEY:-} ]]; then
  echo "awsv: '$profile' did not return temporary credentials. Select a role profile." >&2
  exit 1
fi
exec -- "$@"
