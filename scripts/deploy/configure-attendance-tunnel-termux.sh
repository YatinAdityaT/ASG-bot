#!/data/data/com.termux/files/usr/bin/bash
set -Eeuo pipefail

state_root="${ASG_BOT_DEPLOY_STATE:-$HOME/.local/share/asg-bot-deploy}"
token_file=""
remove=false

while (($#)); do
    case "$1" in
        --state-root)
            state_root="${2:?missing --state-root value}"
            shift 2
            ;;
        --token-file)
            token_file="${2:?missing --token-file value}"
            shift 2
            ;;
        --remove)
            remove=true
            shift
            ;;
        *)
            echo "Unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

mkdir -p "$state_root"
state_root="$(cd "$state_root" && pwd -P)"
destination="$state_root/attendance-tunnel.token"

if $remove; then
    rm -f "$destination"
    echo "Attendance tunnel disabled. The deploy supervisor will stop it within one minute."
    exit 0
fi

if [[ -n "$token_file" ]]; then
    if [[ ! -s "$token_file" ]]; then
        echo "Token file is missing or empty: $token_file" >&2
        exit 1
    fi
    token="$(tr -d '[:space:]' <"$token_file")"
else
    read -rsp "Cloudflare tunnel token: " token
    echo
fi

if [[ -z "$token" || "$token" == *[[:space:]]* ]]; then
    echo "Cloudflare tunnel token is empty or invalid." >&2
    exit 1
fi

umask 077
printf '%s' "$token" >"$destination"
chmod 600 "$destination"
unset token
echo "Attendance tunnel configured. The deploy supervisor will start it within one minute."
