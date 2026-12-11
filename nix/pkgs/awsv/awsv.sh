set +x
if [[ $# -eq 0 || $1 == -* ]]; then
  echo "Usage: awsv PROFILE [-- COMMAND [ARG ...]]" >&2
  exit 2
fi
profile=$1
shift
if [[ ${1:-} == -- ]]; then shift; fi
if [[ $# -eq 0 ]]; then set -- "${SHELL:-sh}"; fi

validate_name() {
  local name=$1 label=$2
  if [[ -z $name || $name == */* || $name == . || $name == .. ]]; then
    echo "awsv: invalid $label name: '$name'" >&2
    exit 1
  fi
}

config_get() {
  aws configure get "$1" --profile "$profile" 2>/dev/null || true
}

validate_name "$profile" profile

# Resolve the requested profile even when called inside another AWS session.
unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_SECURITY_TOKEN
unset AWS_ACCOUNT_ID AWS_CREDENTIAL_EXPIRATION AWS_PROFILE AWS_DEFAULT_PROFILE

role_arn=$(config_get role_arn)
if [[ -z $role_arn ]]; then
  echo "awsv: '$profile' has no role_arn configured. Select a role profile." >&2
  exit 1
fi
source_profile=$(config_get source_profile)
if [[ -z $source_profile ]]; then
  echo "awsv: '$profile' has no source_profile configured." >&2
  exit 1
fi
validate_name "$source_profile" source_profile

mfa_serial=$(config_get mfa_serial)
duration_seconds=$(config_get duration_seconds)
external_id=$(config_get external_id)
role_session_name=$(config_get role_session_name)
region=$(config_get region)
if [[ -n $region ]]; then
  export AWS_REGION=$region AWS_DEFAULT_REGION=$region
fi
unset region

config_dir=${XDG_CONFIG_HOME:-$HOME/.config}/awsv
cache_dir=${XDG_CACHE_HOME:-$HOME/.cache}/awsv
identity_file=$config_dir/identity.age
recipient_file=$config_dir/recipient.txt
source_file=$config_dir/$source_profile.json.age
cache_file=$cache_dir/$profile.json.age
meta_file=$cache_dir/$profile.meta

if [[ ! -f $identity_file ]]; then
  echo "awsv: missing identity file: $identity_file" >&2
  exit 1
fi

config_hash=$(
  printf '%s\0%s\0%s\0%s\0%s\0%s\n' \
    "$source_profile" "$role_arn" "$mfa_serial" "$external_id" "$role_session_name" "$duration_seconds" \
    | sha256sum | cut -d ' ' -f 1
)

now=$(date +%s)
min_remaining=300
session_json=""

if [[ -f $cache_file && -f $meta_file ]]; then
  cached_exp=""
  cached_hash=""
  read -r cached_exp cached_hash < "$meta_file" || true
  if [[ $cached_hash == "$config_hash" && $cached_exp =~ ^[0-9]+$ && $((cached_exp - now)) -gt $min_remaining ]]; then
    candidate=$(age --decrypt -i "$identity_file" "$cache_file")
    cand_exp=$(jq -r '.Expiration // ""' <<< "$candidate" 2>/dev/null || true)
    cand_epoch=$(date -d "$cand_exp" +%s 2>/dev/null || true)
    if [[ $cand_epoch =~ ^[0-9]+$ && $((cand_epoch - now)) -gt $min_remaining ]]; then
      session_json=$candidate
    fi
    unset candidate cand_exp cand_epoch
  fi
  unset cached_exp cached_hash
fi

if [[ -z $session_json ]]; then
  if [[ ! -f $source_file ]]; then
    echo "awsv: missing credentials file: $source_file" >&2
    exit 1
  fi
  if [[ ! -f $recipient_file ]]; then
    echo "awsv: missing recipient file: $recipient_file" >&2
    exit 1
  fi

  source_json=$(age --decrypt -i "$identity_file" "$source_file")
  mapfile -t src_fields < <(jq -r '.AccessKeyId // "", .SecretAccessKey // ""' <<< "$source_json")
  unset source_json
  src_access_key=${src_fields[0]:-}
  src_secret_key=${src_fields[1]:-}
  unset src_fields
  if [[ -z $src_access_key || -z $src_secret_key ]]; then
    echo "awsv: '$source_file' is missing AccessKeyId or SecretAccessKey." >&2
    exit 1
  fi

  assume_args=(
    sts assume-role
    --role-arn "$role_arn"
    --role-session-name "${role_session_name:-awsv-$now}"
    --output json
  )
  if [[ -n $duration_seconds ]]; then
    assume_args+=(--duration-seconds "$duration_seconds")
  fi
  if [[ -n $external_id ]]; then
    assume_args+=(--external-id "$external_id")
  fi
  if [[ -n $mfa_serial ]]; then
    if [[ ! -r /dev/tty || ! -w /dev/tty ]]; then
      echo "awsv: MFA required for '$profile' ($mfa_serial), but no terminal is available." >&2
      exit 1
    fi
    printf 'Enter MFA code for %s: ' "$mfa_serial" >/dev/tty
    IFS= read -r -s mfa_code </dev/tty
    printf '\n' >/dev/tty
    if [[ -z $mfa_code ]]; then
      echo "awsv: MFA code is required." >&2
      exit 1
    fi
    assume_args+=(--serial-number "$mfa_serial" --token-code "$mfa_code")
  fi

  sts_json=$(
    AWS_ACCESS_KEY_ID=$src_access_key \
    AWS_SECRET_ACCESS_KEY=$src_secret_key \
    aws "${assume_args[@]}"
  )
  unset src_access_key src_secret_key mfa_code assume_args

  session_json=$(jq -c '.Credentials | {AccessKeyId, SecretAccessKey, SessionToken, Expiration}' <<< "$sts_json")
  unset sts_json

  exp_iso=$(jq -r '.Expiration // ""' <<< "$session_json")
  exp_epoch=$(date -d "$exp_iso" +%s)
  unset exp_iso

  (
    umask 077
    mkdir -p "$cache_dir"
    tmp_cache=$(mktemp "$cache_dir/.${profile}.json.age.XXXXXX")
    tmp_meta=$(mktemp "$cache_dir/.${profile}.meta.XXXXXX")
    trap 'rm -f "$tmp_cache" "$tmp_meta"' EXIT
    printf '%s\n' "$session_json" | age --encrypt -R "$recipient_file" -o "$tmp_cache"
    printf '%s %s\n' "$exp_epoch" "$config_hash" > "$tmp_meta"
    mv -f "$tmp_cache" "$cache_file"
    mv -f "$tmp_meta" "$meta_file"
    trap - EXIT
  )
  unset exp_epoch
fi

mapfile -t fields < <(
  jq -r '.AccessKeyId // "", .SecretAccessKey // "", .SessionToken // "", .Expiration // ""' <<< "$session_json"
)
unset session_json

export AWS_ACCESS_KEY_ID=${fields[0]:-}
export AWS_SECRET_ACCESS_KEY=${fields[1]:-}
export AWS_SESSION_TOKEN=${fields[2]:-}
if [[ -n ${fields[3]:-} ]]; then
  export AWS_CREDENTIAL_EXPIRATION=${fields[3]}
fi
unset fields

if [[ -z $AWS_SESSION_TOKEN || -z $AWS_ACCESS_KEY_ID || -z $AWS_SECRET_ACCESS_KEY ]]; then
  echo "awsv: '$profile' did not return temporary credentials." >&2
  exit 1
fi
exec -- "$@"
