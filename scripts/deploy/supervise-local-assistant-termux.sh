#!/data/data/com.termux/files/usr/bin/bash
set -u

state_root="${ASG_BOT_DEPLOY_STATE:-$HOME/.local/share/asg-bot-deploy}"
interval=15

while (($#)); do
    case "$1" in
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

mkdir -p "$state_root"
state_root="$(cd "$state_root" && pwd -P)"
assistant_root="$state_root/local-assistant"
runtime_root="$assistant_root/runtime"
log_root="$assistant_root/logs"
pid_path="$runtime_root/supervisor.pid"
server_pid_path="$runtime_root/server.pid"
mkdir -p "$runtime_root" "$log_root"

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

server_pid=""
stop_server() {
    [[ -n "$server_pid" ]] ||
        server_pid="$(read_pid "$server_pid_path" 2>/dev/null || true)"
    if [[ "$server_pid" =~ ^[0-9]+$ ]]; then
        kill -TERM -- "-$server_pid" 2>/dev/null ||
            kill -TERM "$server_pid" 2>/dev/null || true
        for _ in {1..30}; do
            kill -0 -- "-$server_pid" 2>/dev/null || break
            sleep 0.2
        done
        kill -KILL -- "-$server_pid" 2>/dev/null ||
            kill -KILL "$server_pid" 2>/dev/null || true
        wait "$server_pid" 2>/dev/null || true
    fi
    server_pid=""
    rm -f "$server_pid_path"
}

cleanup_orphans() {
    local process_path pid command_line
    for process_path in /proc/[0-9]*; do
        pid="${process_path##*/}"
        [[ "$pid" != "$$" && -r "$process_path/cmdline" ]] || continue
        command_line="$(tr '\0' ' ' <"$process_path/cmdline" 2>/dev/null || true)"
        if [[ "$command_line" == *"llama-server"* &&
              "$command_line" == *"--port 18081"* ]]; then
            log "Stopping orphaned local assistant server PID $pid."
            kill -TERM -- "-$pid" 2>/dev/null ||
                kill -TERM "$pid" 2>/dev/null || true
        fi
    done
    sleep 1
}

cleanup() {
    stop_server
    rm -f "$pid_path"
}
shutdown() {
    exit 0
}
trap cleanup EXIT
trap shutdown INT TERM

cleanup_orphans

for required in \
    "$assistant_root/enabled" \
    "$assistant_root/selected-model.txt" \
    "$assistant_root/selected-model-name.txt"; do
    if [[ ! -f "$required" ]]; then
        log "Local assistant is not enabled; missing $required"
        exit 0
    fi
done
command -v llama-server >/dev/null 2>&1 || {
    log "llama-server is unavailable."
    exit 1
}

model_path="$(tr -d '\r\n' <"$assistant_root/selected-model.txt")"
model_name="$(tr -d '\r\n' <"$assistant_root/selected-model-name.txt")"
if [[ ! -f "$model_path" ]]; then
    log "Selected local assistant model is missing: $model_path"
    exit 1
fi

backoff=5
while [[ -f "$assistant_root/enabled" ]]; do
    setsid llama-server \
        -m "$model_path" \
        -c 2048 \
        -t 2 \
        -np 1 \
        -n 128 \
        --host 127.0.0.1 \
        --port 18081 \
        >>"$log_root/server.log" 2>&1 </dev/null &
    server_pid=$!
    printf '%s' "$server_pid" >"$server_pid_path"
    log "Started local assistant $model_name as PID $server_pid."

    started_at="$(date +%s)"
    failures=0
    while kill -0 "$server_pid" 2>/dev/null &&
        [[ -f "$assistant_root/enabled" ]]; do
        sleep "$interval"
        now="$(date +%s)"
        if ((now - started_at < 120)); then
            continue
        fi
        if curl --silent --fail --max-time 5 \
            "http://127.0.0.1:18081/health" >/dev/null 2>&1; then
            failures=0
            backoff=5
        else
            failures=$((failures + 1))
            log "Local assistant health check failed ($failures/3)."
        fi
        if ((failures >= 3)); then
            break
        fi
    done

    log "Restarting local assistant after ${backoff}s."
    stop_server
    sleep "$backoff"
    ((backoff < 300)) && backoff=$((backoff * 2))
    ((backoff > 300)) && backoff=300
done
