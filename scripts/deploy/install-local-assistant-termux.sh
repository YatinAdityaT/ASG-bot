#!/data/data/com.termux/files/usr/bin/bash
set -Eeuo pipefail

state_root="${ASG_BOT_DEPLOY_STATE:-$HOME/.local/share/asg-bot-deploy}"

while (($#)); do
    case "$1" in
        --state-root)
            state_root="${2:?missing --state-root value}"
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
model_root="$assistant_root/models"
mkdir -p "$model_root" "$assistant_root/logs" "$assistant_root/runtime"

pkg install -y llama-cpp curl python

download_model() {
    local url="$1" destination="$2" expected_bytes="$3"
    if [[ -f "$destination" ]] &&
        [[ "$(wc -c <"$destination")" -eq "$expected_bytes" ]]; then
        return
    fi
    curl --fail --location --retry 5 --continue-at - \
        --output "$destination" "$url"
    if [[ "$(wc -c <"$destination")" -ne "$expected_bytes" ]]; then
        echo "Downloaded model has the wrong size: $destination" >&2
        return 1
    fi
}

download_model \
    "https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct-GGUF/resolve/main/qwen2.5-0.5b-instruct-q5_k_m.gguf" \
    "$model_root/qwen2.5-0.5b-instruct-q5_k_m.gguf" \
    522186592
download_model \
    "https://huggingface.co/Qwen/Qwen2.5-1.5B-Instruct-GGUF/resolve/main/qwen2.5-1.5b-instruct-q3_k_m.gguf" \
    "$model_root/qwen2.5-1.5b-instruct-q3_k_m.gguf" \
    924455968

touch "$assistant_root/installed"
echo "Local assistant runtime and benchmark models are installed."
