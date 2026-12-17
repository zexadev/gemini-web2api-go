#!/usr/bin/env bash
set -euo pipefail

NAME="gemini-web2api"
LABEL="com.gemini-web2api"
SCOPE="user"
ACTION="install"
DRY_RUN=0
PORT=""
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"

usage() {
  cat <<'USAGE'
Install gemini-web2api as a service (macOS launchd / Linux systemd).

Usage: scripts/install-service.sh [options]

Options:
  --binary PATH      Path to the gemini-web2api-go binary
  --config PATH      Path to config.json (copied from config.example.json if missing)
  --data-dir PATH    Data/working directory (SQLite DB, logs)
  --port PORT        Override the config port
  --name NAME        systemd unit name (default: gemini-web2api)
  --label LABEL      launchd label (default: com.gemini-web2api)
  --user             Install for the current user (default)
  --system           Install system-wide (requires sudo)
  --dry-run          Print the generated unit/plist without installing
  --status           Show service status
  --uninstall        Stop and remove the service
  -h, --help         Show this help
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --binary) BINARY="${2:?}"; shift 2 ;;
    --config) CONFIG="${2:?}"; shift 2 ;;
    --data-dir) DATA_DIR="${2:?}"; shift 2 ;;
    --port) PORT="${2:?}"; shift 2 ;;
    --name) NAME="${2:?}"; shift 2 ;;
    --label) LABEL="${2:?}"; shift 2 ;;
    --user) SCOPE="user"; shift ;;
    --system) SCOPE="system"; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --status) ACTION="status"; shift ;;
    --uninstall) ACTION="uninstall"; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [ "$SCOPE" = "system" ]; then
  BINARY="${BINARY:-/usr/local/bin/gemini-web2api-go}"
  DATA_DIR="${DATA_DIR:-/var/lib/gemini-web2api}"
  if [ "$(uname -s)" = "Darwin" ]; then
    CONFIG="${CONFIG:-/usr/local/etc/gemini-web2api/config.json}"
  else
    CONFIG="${CONFIG:-/etc/gemini-web2api/config.json}"
  fi
else
  BINARY="${BINARY:-$HOME/.local/bin/gemini-web2api-go}"
  DATA_DIR="${DATA_DIR:-$HOME/.local/share/gemini-web2api}"
  CONFIG="${CONFIG:-$HOME/.config/gemini-web2api/config.json}"
fi
LOG="$DATA_DIR/gemini-web2api.log"

ensure_config() {
  if [ -f "$CONFIG" ]; then return; fi
  if [ "$DRY_RUN" -eq 1 ]; then return; fi
  mkdir -p "$(dirname "$CONFIG")" "$DATA_DIR"
  chmod 700 "$DATA_DIR" 2>/dev/null || true
  if [ -f "$REPO_DIR/config.example.json" ]; then
    cp "$REPO_DIR/config.example.json" "$CONFIG"
  else
    cat > "$CONFIG" <<JSON
{
  "port": 8083,
  "host": "127.0.0.1",
  "db_path": "$DATA_DIR/gemini.db",
  "admin_enabled": true,
  "admin_token": ""
}
JSON
  fi
  chmod 600 "$CONFIG"
  echo "created $CONFIG (set db_path and admin_token before exposing the panel)"
}

unit_args() {
  printf '%s\n' "$BINARY" "--config" "$CONFIG"
  [ -n "$PORT" ] && printf '%s\n' "--port" "$PORT"
}

OS="$(uname -s)"
if [ "$OS" = "Darwin" ]; then
  if [ "$SCOPE" = "system" ]; then
    PLIST_PATH="/Library/LaunchDaemons/$LABEL.plist"
    DOMAIN="system"
  else
    PLIST_PATH="$HOME/Library/LaunchAgents/$LABEL.plist"
    DOMAIN="gui/$(id -u)"
  fi
  case "$ACTION" in
    status)
      if [ "$DOMAIN" = "system" ]; then launchctl print "system/$LABEL" 2>/dev/null || true
      else launchctl print "gui/$(id -u)/$LABEL" 2>/dev/null || true; fi
      exit 0 ;;
    uninstall)
      if [ "$DOMAIN" = "system" ]; then launchctl bootout "system/$LABEL" 2>/dev/null || true
      else launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true; fi
      rm -f "$PLIST_PATH"
      echo "removed $PLIST_PATH"
      exit 0 ;;
  esac
  ensure_config
  plist=""
  while IFS= read -r arg; do
    esc="${arg//&/&amp;}"; esc="${esc//</&lt;}"; esc="${esc//>/&gt;}"
    plist="$plist    <string>$esc</string>
"
  done < <(unit_args)
  plist_content="<?xml version=\"1.0\" encoding=\"UTF-8\"?>
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">
<plist version=\"1.0\">
<dict>
  <key>Label</key>
  <string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
$plist  </array>
  <key>WorkingDirectory</key>
  <string>$DATA_DIR</string>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>$LOG</string>
  <key>StandardErrorPath</key>
  <string>$LOG</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>$([ "$SCOPE" = "system" ] && printf '%s' "$DATA_DIR" || printf '%s' "$HOME")</string>
  </dict>
</dict>
</plist>
"
  if [ "$DRY_RUN" -eq 1 ]; then printf '%s' "$plist_content"; exit 0; fi
  [ -x "$BINARY" ] || { echo "binary not found or not executable: $BINARY" >&2; exit 1; }
  mkdir -p "$(dirname "$PLIST_PATH")" "$DATA_DIR"
  printf '%s' "$plist_content" > "$PLIST_PATH"
  chmod 644 "$PLIST_PATH"
  launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
  if [ "$DOMAIN" = "system" ]; then launchctl bootstrap system "$PLIST_PATH"
  else launchctl bootstrap "gui/$(id -u)" "$PLIST_PATH"; fi
  if [ "$DOMAIN" != "system" ]; then launchctl enable "gui/$(id -u)/$LABEL" 2>/dev/null || true; fi
  echo "installed launchd $DOMAIN/$LABEL"
  exit 0
fi

if [ "$OS" = "Linux" ]; then
  if [ "$SCOPE" = "system" ]; then
    UNIT_PATH="/etc/systemd/system/$NAME.service"
    WANTED_BY="multi-user.target"
    SYSTEMCTL=(systemctl)
    RELOAD=(systemctl daemon-reload)
  else
    UNIT_PATH="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$NAME.service"
    WANTED_BY="default.target"
    SYSTEMCTL=(systemctl --user)
    RELOAD=(systemctl --user daemon-reload)
  fi
  case "$ACTION" in
    status) "${SYSTEMCTL[@]}" status "$NAME" --no-pager || true; exit 0 ;;
    uninstall) "${SYSTEMCTL[@]}" disable --now "$NAME" 2>/dev/null || true; rm -f "$UNIT_PATH"; "${RELOAD[@]}" 2>/dev/null || true; echo "removed $UNIT_PATH"; exit 0 ;;
  esac
  ensure_config
  args=""
  while IFS= read -r arg; do
    esc="${arg//\\/\\\\}"; esc="${esc//\"/\\\"}"
    args="$args \"$esc\""
  done < <(unit_args)
  args="${args# }"
  unit="[Unit]
Description=gemini-web2api-go (Gemini web to OpenAI-compatible API)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=$DATA_DIR
ExecStart=$args
Restart=always
RestartSec=3

[Install]
WantedBy=$WANTED_BY
"
  if [ "$DRY_RUN" -eq 1 ]; then printf '%s' "$unit"; exit 0; fi
  [ -x "$BINARY" ] || { echo "binary not found or not executable: $BINARY" >&2; exit 1; }
  mkdir -p "$(dirname "$UNIT_PATH")" "$DATA_DIR"
  printf '%s' "$unit" > "$UNIT_PATH"
  chmod 644 "$UNIT_PATH"
  "${RELOAD[@]}"
  "${SYSTEMCTL[@]}" enable --now "$NAME"
  echo "installed systemd unit $UNIT_PATH"
  exit 0
fi

echo "unsupported OS: $OS (use scripts/install-service.ps1 on Windows)" >&2
exit 1
