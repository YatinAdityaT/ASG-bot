#!/data/data/com.termux/files/usr/bin/bash
set -Eeuo pipefail

mode="${1:---audit}"
state_root="${ASG_BOT_DEPLOY_STATE:-$HOME/.local/share/asg-bot-deploy}"
deploy_root="$HOME/ASG-bot"
report_path="/sdcard/Download/asg-phone-cleanup.status"

case "$mode" in
    --audit|--purge)
        ;;
    *)
        echo "Usage: $0 [--audit|--purge]" >&2
        exit 2
        ;;
esac

exec > >(tee "$report_path") 2>&1

echo "mode=${mode#--}"
echo "started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "state_root=$state_root"
echo "deploy_root=$deploy_root"

project_packages=(
    chromium
    cloudflared
    dbus
    llama-cpp
    termux-x11-nightly
    tur-repo
    x11-repo
    xorg-server-xvfb
)

echo "installed_project_packages:"
installed_packages=()
for package_name in "${project_packages[@]}"; do
    if dpkg-query -W -f='${db:Status-Abbrev}' "$package_name" 2>/dev/null |
        grep -q '^ii '; then
        installed_packages+=("$package_name")
        echo "  $package_name"
    fi
done

echo "project_paths:"
for project_path in \
    "$deploy_root" \
    "$state_root" \
    "$HOME/.termux/boot/asg-bot-auto-deploy"; do
    if [[ -e "$project_path" ]]; then
        du -sh "$project_path" 2>/dev/null || printf '  present %s\n' "$project_path"
    else
        echo "  absent $project_path"
    fi
done

echo "project_processes:"
pgrep -af 'asg-bot|supervise-(termux|headless|local-assistant)|headless-meet|chromium|Xvfb|cloudflared|llama-(server|cli)' ||
    echo "  none"

if [[ "$mode" == "--audit" ]]; then
    echo "result=audit-only"
    exit 0
fi

touch "$state_root/PAUSE" 2>/dev/null || true

for pid_path in \
    "$state_root/runtime/supervisor.pid" \
    "$state_root/runtime/bot.pid" \
    "$state_root/headless-meet/runtime/supervisor.pid" \
    "$state_root/headless-meet/runtime/browser.pid" \
    "$state_root/local-assistant/runtime/supervisor.pid" \
    "$state_root/local-assistant/runtime/server.pid"; do
    [[ -f "$pid_path" ]] || continue
    process_id="$(tr -cd '0-9' <"$pid_path")"
    if [[ -n "$process_id" ]]; then
        kill "$process_id" 2>/dev/null || true
    fi
done

pkill -TERM -f 'supervise-(termux|headless|local-assistant)' 2>/dev/null || true
pkill -TERM -f 'asg-bot|headless-meet-browser|chromium|Xvfb|cloudflared|llama-(server|cli)' 2>/dev/null || true
sleep 2
pkill -KILL -f 'asg-bot|supervise-(termux|headless|local-assistant)|headless-meet-browser|chromium|Xvfb|cloudflared|llama-(server|cli)' 2>/dev/null || true

if command -v termux-job-scheduler >/dev/null 2>&1; then
    termux-job-scheduler --cancel --job-id 27182 >/dev/null 2>&1 || true
fi
termux-wake-unlock >/dev/null 2>&1 || true

rm -f "$HOME/.termux/boot/asg-bot-auto-deploy"
rm -rf "$state_root" "$deploy_root"

if ((${#installed_packages[@]})); then
    apt-get purge -y "${installed_packages[@]}"
    apt-get autoremove -y
fi

echo "remaining_project_paths:"
for project_path in "$deploy_root" "$state_root" "$HOME/.termux/boot/asg-bot-auto-deploy"; do
    [[ -e "$project_path" ]] && echo "  present $project_path" || echo "  absent $project_path"
done

echo "remaining_project_processes:"
pgrep -af 'asg-bot|supervise-(termux|headless|local-assistant)|headless-meet|chromium|Xvfb|cloudflared|llama-(server|cli)' ||
    echo "  none"
echo "completed_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "result=purged"
touch /sdcard/Download/asg-phone-cleanup.done
