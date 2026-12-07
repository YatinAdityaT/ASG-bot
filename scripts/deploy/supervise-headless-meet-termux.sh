#!/data/data/com.termux/files/usr/bin/bash
set -u

deploy_root=""
state_root="${ASG_BOT_DEPLOY_STATE:-$HOME/.local/share/asg-bot-deploy}"
interval=30
grace_seconds=120
failure_limit=3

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
        --interval)
            interval="${2:?missing --interval value}"
            shift 2
            ;;
        *)
            echo "Unknown argument: $1" >&2
            exit 2
            ;;
    esac
done

if [[ -z "$deploy_root" || ! "$interval" =~ ^[1-9][0-9]*$ ]]; then
    echo "Usage: $0 --deploy-root PATH [--state-root PATH] [--interval SECONDS]" >&2
    exit 2
fi

deploy_root="$(cd "$deploy_root" && pwd -P)"
state_root="$(cd "$state_root" && pwd -P)"
headless_root="$state_root/headless-meet"
runtime_dir="$headless_root/runtime"
config_path="$state_root/config.local.json"
pid_path="$runtime_dir/supervisor.pid"
runner_pid_path="$runtime_dir/runner.pid"
target_path="$deploy_root/scripts/deploy/active-meet-monitor-target.txt"
mkdir -p "$runtime_dir" "$headless_root/logs"

log() {
    printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"
}

read_pid() {
    local path="$1" value
    [[ -f "$path" ]] || return 1
    value="$(tr -d '[:space:]' <"$path")"
    [[ "$value" =~ ^[0-9]+$ ]] || return 1
    printf '%s\n' "$value"
}

if old_pid="$(read_pid "$pid_path" 2>/dev/null)" &&
    kill -0 "$old_pid" 2>/dev/null; then
    exit 0
fi
printf '%s' "$$" >"$pid_path"

runner_pid=""
browser_script="$deploy_root/scripts/deploy/headless-meet-browser.sh"
xvfb_pid_path="$runtime_dir/xvfb.pid"
chromium_pid_path="$runtime_dir/chromium.pid"

process_command() {
    local pid="$1"
    [[ -r "/proc/$pid/cmdline" ]] || return 1
    tr '\0' ' ' <"/proc/$pid/cmdline"
}

matching_processes() {
    local needle="$1" process_path pid command_line
    for process_path in /proc/[0-9]*; do
        pid="${process_path##*/}"
        [[ "$pid" != "$$" ]] || continue
        command_line="$(process_command "$pid" 2>/dev/null || true)"
        [[ "$command_line" == *"$needle"* ]] && printf '%s\n' "$pid"
    done
}

terminate_process() {
    local pid="$1" description="$2" use_group="${3:-false}"
    local stopped=false
    [[ "$pid" =~ ^[0-9]+$ ]] || return
    if [[ "$use_group" == "true" ]]; then
        kill -TERM -- "-$pid" 2>/dev/null ||
            kill -TERM "$pid" 2>/dev/null || return
    else
        kill -TERM "$pid" 2>/dev/null || return
    fi
    for _ in {1..30}; do
        if [[ "$use_group" == "true" ]]; then
            kill -0 -- "-$pid" 2>/dev/null || {
                stopped=true
                break
            }
        elif ! kill -0 "$pid" 2>/dev/null; then
            stopped=true
            break
        fi
        sleep 0.2
    done
    if [[ "$stopped" != "true" ]]; then
        if [[ "$use_group" == "true" ]]; then
            kill -KILL -- "-$pid" 2>/dev/null ||
                kill -KILL "$pid" 2>/dev/null || true
        else
            kill -KILL "$pid" 2>/dev/null || true
        fi
    fi
    log "Stopped orphaned headless Meet $description PID $pid."
}

cleanup_orphaned_monitor() {
    local pid command_line
    local -a runner_pids=() residual_pids=()

    while IFS= read -r pid; do
        [[ -n "$pid" ]] && runner_pids+=("$pid")
    done < <(matching_processes "$browser_script")
    for pid in "${runner_pids[@]}"; do
        log "Found orphaned headless Meet runner PID $pid."
        terminate_process "$pid" "process group" true
    done

    for pid_path in "$xvfb_pid_path" "$chromium_pid_path"; do
        pid="$(read_pid "$pid_path" 2>/dev/null || true)"
        [[ "$pid" =~ ^[0-9]+$ ]] || continue
        command_line="$(process_command "$pid" 2>/dev/null || true)"
        if [[ "$pid_path" == "$xvfb_pid_path" &&
              "$command_line" == *"Xvfb :99"* ]] ||
           [[ "$pid_path" == "$chromium_pid_path" &&
              "$command_line" == *"--user-data-dir=$headless_root/profile"* ]]; then
            residual_pids+=("$pid")
        fi
    done
    while IFS= read -r pid; do
        [[ -n "$pid" ]] && residual_pids+=("$pid")
    done < <(matching_processes "Xvfb :99")
    while IFS= read -r pid; do
        [[ -n "$pid" ]] && residual_pids+=("$pid")
    done < <(matching_processes "--user-data-dir=$headless_root/profile")
    for pid in "${residual_pids[@]}"; do
        kill -0 "$pid" 2>/dev/null || continue
        terminate_process "$pid" "residual process"
    done

    rm -f "$runner_pid_path" "$xvfb_pid_path" "$chromium_pid_path"
    if ! matching_processes "Xvfb :99" | grep -q .; then
        if [[ -e "${TMPDIR:-/tmp}/.X99-lock" ||
              -e "${TMPDIR:-/tmp}/.X11-unix/X99" ]]; then
            rm -f "${TMPDIR:-/tmp}/.X99-lock" \
                "${TMPDIR:-/tmp}/.X11-unix/X99"
            log "Removed stale Xvfb display lock for :99."
        fi
    fi
}

stop_runner() {
    [[ -n "$runner_pid" ]] || runner_pid="$(read_pid "$runner_pid_path" 2>/dev/null || true)"
    if [[ "$runner_pid" =~ ^[0-9]+$ ]]; then
        kill -TERM -- "-$runner_pid" 2>/dev/null ||
            kill -TERM "$runner_pid" 2>/dev/null || true
        for _ in {1..30}; do
            kill -0 -- "-$runner_pid" 2>/dev/null || break
            sleep 0.2
        done
        kill -KILL -- "-$runner_pid" 2>/dev/null ||
            kill -KILL "$runner_pid" 2>/dev/null || true
    fi
    [[ "$runner_pid" =~ ^[0-9]+$ ]] && wait "$runner_pid" 2>/dev/null || true
    runner_pid=""
    rm -f "$runner_pid_path"
}
cleanup() {
    stop_runner
    rm -f "$pid_path"
}
shutdown() {
    exit 0
}
trap cleanup EXIT
trap shutdown INT TERM

cleanup_orphaned_monitor
if [[ "${ASG_HEADLESS_CLEANUP_ONLY:-false}" == "true" ]]; then
    log "Headless Meet orphan cleanup completed."
    exit 0
fi

for required in \
    "$config_path" \
    "$headless_root/installed" \
    "$headless_root/profile-ready" \
    "$target_path"; do
    if [[ ! -f "$required" ]]; then
        log "Headless Meet supervisor cannot start; missing $required"
        exit 1
    fi
done

read_config() {
    python - "$config_path" "$1" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8-sig") as config_file:
    value = json.load(config_file).get(sys.argv[2], "")
print(str(value).strip())
PY
}

api_token="$(read_config apiToken)"
api_addr="$(read_config apiAddr)"
meeting_code="$(read_config meetCode)"
[[ "$api_addr" =~ ^https?:// ]] || api_addr="http://$api_addr"
status_url="${api_addr%/}/v1/meet-status"
cdp_url="http://127.0.0.1:9222/json/list"
companion_clicker="$deploy_root/scripts/deploy/click-headless-companion.py"

start_runner() {
    cleanup_orphaned_monitor
    setsid "$deploy_root/scripts/deploy/run-headless-meet-termux.sh" \
        --deploy-root "$deploy_root" \
        --state-root "$state_root" \
        >>"$headless_root/logs/browser-runtime.log" 2>&1 </dev/null &
    runner_pid=$!
    printf '%s' "$runner_pid" >"$runner_pid_path"
    log "Started headless Meet runner as PID $runner_pid."
}

browser_healthy() {
    local tabs target_id
    tabs="$(curl --silent --show-error --fail --max-time 10 "$cdp_url" 2>/dev/null)" ||
        return 1
    target_id="$(
        python - "$meeting_code" "$tabs" <<'PY'
import json
import sys

meeting_url = "https://meet.google.com/" + sys.argv[1]
for target in json.loads(sys.argv[2]):
    if target.get("type") == "page" and target.get("url", "").startswith(meeting_url):
        print(target.get("id", ""))
        break
PY
    )" || return 1
    [[ -n "$target_id" ]] || return 1
    curl --silent --show-error --fail --max-time 10 \
        -X PUT "http://127.0.0.1:9222/json/activate/$target_id" \
        >/dev/null 2>&1 || true
    return 0
}

prune_duplicate_meet_tabs() {
    local tabs duplicate_id
    tabs="$(curl --silent --show-error --fail --max-time 10 "$cdp_url" 2>/dev/null)" ||
        return
    while IFS= read -r duplicate_id; do
        [[ -n "$duplicate_id" ]] || continue
        curl --silent --show-error --fail --max-time 10 \
            "http://127.0.0.1:9222/json/close/$duplicate_id" \
            >/dev/null 2>&1 || true
        log "Closed duplicate Meet tab $duplicate_id."
    done < <(
        python - "$meeting_code" "$tabs" <<'PY'
import json
import sys

meeting_url = "https://meet.google.com/" + sys.argv[1]
pages = [
    target.get("id", "")
    for target in json.loads(sys.argv[2])
    if target.get("type") == "page"
    and target.get("url", "").startswith(meeting_url)
]
for target_id in pages[1:]:
    print(target_id)
PY
    )
}

nudge_companion_join() {
    python "$companion_clicker" \
        --cdp-url "http://127.0.0.1:9222" \
        --meeting "$meeting_code" \
        >/dev/null 2>&1 || true
}

monitor_healthy() {
    local status
    status="$(
        curl --silent --show-error --fail --max-time 10 \
            -H "Authorization: Bearer $api_token" \
            "$status_url" 2>/dev/null
    )" || return 1
    python - "$meeting_code" "$status" <<'PY'
import json
import sys

try:
    status = json.loads(sys.argv[2])
except Exception:
    raise SystemExit(1)
expected_meeting = sys.argv[1]
healthy = (
    status.get("monitorState") == "online"
    and status.get("meeting") == expected_meeting
    and status.get("forwardingEnabled") is True
)
raise SystemExit(0 if healthy else 1)
PY
}

backoff=15
while true; do
    target="$(tr -d '[:space:]' <"$target_path")"
    if [[ "$target" != "termux" ]]; then
        log "Headless Meet target is $target; supervisor is stopping."
        exit 0
    fi

    start_runner
    started_at="$(date +%s)"
    failures=0
    checks=0
    restart_reason="runner exited"
    while kill -0 "$runner_pid" 2>/dev/null; do
        sleep "$interval"
        target="$(tr -d '[:space:]' <"$target_path")"
        if [[ "$target" != "termux" ]]; then
            log "Headless Meet target changed to $target."
            exit 0
        fi
        now="$(date +%s)"
        prune_duplicate_meet_tabs
        nudge_companion_join
        if ((now - started_at < grace_seconds)); then
            continue
        fi

        if browser_healthy && monitor_healthy; then
            failures=0
            if ((now - started_at >= 600)); then
                backoff=15
            fi
        else
            failures=$((failures + 1))
            log "Headless Meet health check failed ($failures/$failure_limit)."
        fi
        checks=$((checks + 1))
        if ((checks % 10 == 0)); then
            chromium_rss="$(
                ps -A -o RSS,ARGS 2>/dev/null |
                    awk '/[c]hromium/ {sum += $1} END {print sum + 0}'
            )"
            log "Headless Meet Chromium RSS: ${chromium_rss} KiB."
        fi
        if ((failures >= failure_limit)); then
            restart_reason="sustained browser/API heartbeat failure"
            break
        fi
    done

    log "Restarting headless Meet: $restart_reason; backoff ${backoff}s."
    stop_runner
    sleep "$backoff"
    ((backoff < 300)) && backoff=$((backoff * 2))
    ((backoff > 300)) && backoff=300
done
