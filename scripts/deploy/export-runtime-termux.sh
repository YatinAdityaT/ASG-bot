#!/data/data/com.termux/files/usr/bin/bash
set -Eeuo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
deploy_root="$(git -C "$script_dir" rev-parse --show-toplevel)"
state_root="${ASG_BOT_DEPLOY_STATE:-$HOME/.local/share/asg-bot-deploy}"
output=""
passphrase_file=""
cutover=false
resume_only=false

usage() {
    cat <<'EOF'
Usage:
  export-runtime-termux.sh [--output FILE] [--passphrase-file FILE] [--cutover]
  export-runtime-termux.sh --resume-only

Creates an encrypted bundle containing the bot config, a consistent SQLite
backup, optional Calendar credentials, and the attendance tunnel token.
--cutover leaves phone services paused after export. Without it, services
resume after the snapshot.
EOF
}

while (($#)); do
    case "$1" in
        --deploy-root)
            deploy_root="${2:?missing --deploy-root value}"
            shift 2
            ;;
        --state-root)
            state_root="${2:?missing --state-root value}"
            shift 2
            ;;
        --output)
            output="${2:?missing --output value}"
            shift 2
            ;;
        --passphrase-file)
            passphrase_file="${2:?missing --passphrase-file value}"
            shift 2
            ;;
        --cutover)
            cutover=true
            shift
            ;;
        --resume-only)
            resume_only=true
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Unknown argument: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

deploy_root="$(cd "$deploy_root" && pwd -P)"
mkdir -p "$state_root/runtime" "$state_root/logs"
state_root="$(cd "$state_root" && pwd -P)"
pause_path="$state_root/runtime/port-paused"
auto_deploy="$deploy_root/scripts/deploy/auto-deploy-termux.sh"

if $resume_only; then
    rm -f "$pause_path"
    "$auto_deploy" --deploy-root "$deploy_root" --state-root "$state_root"
    echo "Phone services resumed."
    exit 0
fi

for command_name in openssl python tar sha256sum; do
    if ! command -v "$command_name" >/dev/null 2>&1; then
        echo "Missing command: $command_name" >&2
        exit 1
    fi
done
if [[ ! -x "$auto_deploy" ]]; then
    echo "Termux auto-deployer is unavailable: $auto_deploy" >&2
    exit 1
fi

config_path="$state_root/config.local.json"
if [[ ! -f "$config_path" ]]; then
    echo "Missing phone configuration: $config_path" >&2
    exit 1
fi

if [[ -z "$output" ]]; then
    output="$HOME/asg-bot-port-$(date -u +%Y%m%dT%H%M%SZ).tar.gz.enc"
elif [[ "$output" != /* ]]; then
    output="$PWD/$output"
fi
mkdir -p "$(dirname "$output")"
if [[ -e "$output" ]]; then
    echo "Output already exists: $output" >&2
    exit 1
fi

temporary_root="$(mktemp -d "${TMPDIR:-$PREFIX/tmp}/asg-bot-port.XXXXXX")"
chmod 700 "$temporary_root"
stage="$temporary_root/bundle"
archive="$temporary_root/asg-bot-port.tar.gz"
mkdir -p "$stage"
chmod 700 "$stage"

created_pause=false
if [[ ! -f "$pause_path" ]]; then
    created_pause=true
fi

resume_phone() {
    if $created_pause && ! $cutover; then
        rm -f "$pause_path"
        "$auto_deploy" \
            --deploy-root "$deploy_root" \
            --state-root "$state_root" >/dev/null 2>&1 || true
    fi
}
cleanup() {
    resume_phone
    rm -rf "$temporary_root"
}
trap cleanup EXIT

generated_passphrase_file=""
if [[ -z "$passphrase_file" ]]; then
    read -r -s -p "Bundle passphrase: " passphrase
    printf '\n'
    read -r -s -p "Confirm passphrase: " confirmation
    printf '\n'
    if [[ -z "$passphrase" || "$passphrase" != "$confirmation" ]]; then
        echo "Passphrases did not match or were empty." >&2
        exit 1
    fi
    generated_passphrase_file="$temporary_root/passphrase"
    printf '%s\n' "$passphrase" >"$generated_passphrase_file"
    chmod 600 "$generated_passphrase_file"
    passphrase_file="$generated_passphrase_file"
elif [[ ! -s "$passphrase_file" ]]; then
    echo "Passphrase file is missing or empty: $passphrase_file" >&2
    exit 1
fi

touch "$pause_path"
"$auto_deploy" --deploy-root "$deploy_root" --state-root "$state_root"

cp "$config_path" "$stage/config.local.json"
chmod 600 "$stage/config.local.json"

python - "$config_path" "$deploy_root" "$temporary_root" <<'PY'
import json
import os
import pathlib
import sys

config_path = pathlib.Path(sys.argv[1])
deploy_root = pathlib.Path(sys.argv[2])
temporary_root = pathlib.Path(sys.argv[3])
config = json.loads(config_path.read_text(encoding="utf-8-sig"))

def resolve(value):
    path = pathlib.Path(value)
    return path if path.is_absolute() else deploy_root / path

db_path = resolve(config.get("dbPath") or "whatsmeow.db")
(temporary_root / "db-path.txt").write_text(str(db_path), encoding="utf-8")

credentials = config.get("accountabilityCalendarCredentialsFile") or ""
if credentials:
    (temporary_root / "calendar-path.txt").write_text(
        str(resolve(credentials)),
        encoding="utf-8",
    )
PY

db_path="$(cat "$temporary_root/db-path.txt")"
if [[ ! -f "$db_path" ]]; then
    echo "Configured SQLite database does not exist: $db_path" >&2
    exit 1
fi
python - "$db_path" "$stage/whatsmeow.db" <<'PY'
import sqlite3
import sys

source = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
destination = sqlite3.connect(sys.argv[2])
try:
    source.backup(destination)
finally:
    destination.close()
    source.close()
PY
chmod 600 "$stage/whatsmeow.db"

calendar_included=false
if [[ -f "$temporary_root/calendar-path.txt" ]]; then
    calendar_path="$(cat "$temporary_root/calendar-path.txt")"
    if [[ ! -f "$calendar_path" ]]; then
        echo "Configured Calendar credentials do not exist: $calendar_path" >&2
        exit 1
    fi
    cp "$calendar_path" "$stage/calendar-credentials.json"
    chmod 600 "$stage/calendar-credentials.json"
    calendar_included=true
fi

tunnel_included=false
tunnel_token="$state_root/attendance-tunnel.token"
if [[ -s "$tunnel_token" ]]; then
    cp "$tunnel_token" "$stage/attendance-tunnel.token"
    chmod 600 "$stage/attendance-tunnel.token"
    tunnel_included=true
fi

commit="$(git -C "$deploy_root" rev-parse HEAD)"
python - "$stage/metadata.json" "$commit" "$calendar_included" "$tunnel_included" "$cutover" <<'PY'
import datetime
import json
import pathlib
import sys

payload = {
    "version": 1,
    "exportedAt": datetime.datetime.now(datetime.timezone.utc).isoformat(),
    "sourceCommit": sys.argv[2],
    "calendarCredentialsIncluded": sys.argv[3] == "true",
    "attendanceTunnelTokenIncluded": sys.argv[4] == "true",
    "sourcePausedForCutover": sys.argv[5] == "true",
}
pathlib.Path(sys.argv[1]).write_text(
    json.dumps(payload, indent=2) + "\n",
    encoding="utf-8",
)
PY
(
    cd "$stage"
    sha256sum ./* >SHA256SUMS
    tar -czf "$archive" ./*
)

openssl enc -aes-256-cbc -salt -pbkdf2 -iter 200000 \
    -in "$archive" \
    -out "$output" \
    -pass "file:$passphrase_file"
chmod 600 "$output"

echo "Encrypted runtime bundle created:"
echo "$output"
if $cutover; then
    echo "Phone bot, Meet monitor, tunnel, and assistant remain paused for cutover."
    echo "To cancel the cutover and resume them:"
    echo "$0 --deploy-root '$deploy_root' --state-root '$state_root' --resume-only"
else
    echo "Phone services are being resumed."
fi
