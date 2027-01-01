#!/usr/bin/env bash
set -euo pipefail

# harden_production_host.sh - Idempotent production host hardening for DormiNetX (202.29.232.28)
# Run interactively as root via: sudo bash /home/fang/dorminet_workspace/harden_production_host.sh

if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  echo "ERROR: This script must be run as root (for example: sudo bash $0)." >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORKSPACE_DIR="/home/fang/dorminet_workspace"
BACKUP_ROOT="${WORKSPACE_DIR}/backups"
LIVE_DIR="/opt/dormitory"
ENV_FILE="${LIVE_DIR}/.env"
MASTER_DB="${LIVE_DIR}/dormitory.db"
TENANT_DIR="${LIVE_DIR}/dorm_data"
UPLOADS_DIR="${LIVE_DIR}/uploads"
PUBLIC_DIR="${LIVE_DIR}/public"
SERVICE_UNIT="/etc/systemd/system/dormitory.service"
OCR_UNIT="/etc/systemd/system/dormitory-ocr.service"
OCR_DIR="${LIVE_DIR}/ocr-bot"
TIMESTAMP="$(date +%Y%m%d-%H%M%S)"
ARCHIVE_DIR="${BACKUP_ROOT}/hardening-${TIMESTAMP}"

read_env_port() {
  local parsed_port=""
  if [[ -f "$ENV_FILE" ]]; then
    parsed_port="$(grep -E '^PORT=' "$ENV_FILE" 2>/dev/null | tail -n1 | cut -d= -f2- | tr -d '"\r ' || true)"
  fi
  if [[ "$parsed_port" =~ ^[0-9]+$ ]]; then
    echo "$parsed_port"
  else
    echo "4282"
  fi
}

PORT="$(read_env_port)"

echo "=== [1/9] Ensuring dedicated service user (dorminet) ==="
if ! id -u dorminet >/dev/null 2>&1; then
  useradd --system --home-dir "$LIVE_DIR" --shell /usr/sbin/nologin dorminet
  echo "[OK] Created system user 'dorminet'"
else
  echo "[OK] System user 'dorminet' already exists"
fi

echo "=== [2/9] Checking non-secret .env hardening flags ==="
if [[ -f "$ENV_FILE" ]]; then
  missing_flags=0
  if ! grep -qE '^[[:space:]]*TRUST_CLOUDFLARE_PROXY=["'\'']?true["'\'']?[[:space:]]*$' "$ENV_FILE" 2>/dev/null; then
    echo "[WARN] Missing or disabled in ${ENV_FILE}: TRUST_CLOUDFLARE_PROXY=true" >&2
    missing_flags=1
  else
    echo "[OK] TRUST_CLOUDFLARE_PROXY=true is configured"
  fi
  if ! grep -qE '^[[:space:]]*PUBLIC_BASE_URL=["'\'']?https://dorminet\.studio/?["'\'']?[[:space:]]*$' "$ENV_FILE" 2>/dev/null; then
    echo "[WARN] Missing or non-standard in ${ENV_FILE}: PUBLIC_BASE_URL=https://dorminet.studio" >&2
    missing_flags=1
  else
    echo "[OK] PUBLIC_BASE_URL=https://dorminet.studio is configured"
  fi
  if ! grep -qE '^[[:space:]]*LISTEN_HOST=["'\'']?127\.0\.0\.1["'\'']?[[:space:]]*$' "$ENV_FILE" 2>/dev/null; then
    echo "[WARN] Missing or non-loopback in ${ENV_FILE}: LISTEN_HOST=127.0.0.1" >&2
    missing_flags=1
  else
    echo "[OK] LISTEN_HOST=127.0.0.1 is configured"
  fi
  if [[ "$missing_flags" -ne 0 ]]; then
    echo "[ACTION] Update ${ENV_FILE} manually so the required keys are set (values were not printed for secret safety)." >&2
  fi
else
  echo "[WARN] ${ENV_FILE} not found" >&2
fi

echo "=== [3/9] Decommissioning dormitory-ocr.service and ocr-bot ==="
unit_files_output="$(systemctl list-unit-files --type=service 2>/dev/null || true)"
if grep -q '^dormitory-ocr\.service' <<<"$unit_files_output"; then
  systemctl stop dormitory-ocr.service || true
  systemctl disable dormitory-ocr.service || true
fi
if [[ -f "$OCR_UNIT" || -d "$OCR_DIR" ]]; then
  mkdir -p "${ARCHIVE_DIR}/ocr-decommission"
  if [[ -f "$OCR_UNIT" ]]; then
    mv -f "$OCR_UNIT" "${ARCHIVE_DIR}/ocr-decommission/dormitory-ocr.service"
    echo "[OK] Archived ${OCR_UNIT}"
  fi
  if [[ -d "$OCR_DIR" ]]; then
    mv -f "$OCR_DIR" "${ARCHIVE_DIR}/ocr-decommission/ocr-bot"
    echo "[OK] Archived ${OCR_DIR}"
  fi
  systemctl daemon-reload
  systemctl reset-failed dormitory-ocr.service 2>/dev/null || true
else
  echo "[OK] dormitory-ocr.service and ${OCR_DIR} already absent"
fi

echo "=== [4/9] Cleaning AppleDouble and stale artifacts ==="
if [[ -d "$PUBLIC_DIR" ]]; then
  appledouble_count="$(find "$PUBLIC_DIR" -maxdepth 2 -type f -name '._*' | wc -l | tr -d ' ')"
  if [[ "$appledouble_count" -gt 0 ]]; then
    find "$PUBLIC_DIR" -maxdepth 2 -type f -name '._*' -delete
    echo "[OK] Removed ${appledouble_count} AppleDouble file(s) from ${PUBLIC_DIR}"
  else
    echo "[OK] No AppleDouble files in ${PUBLIC_DIR}"
  fi
fi

shopt -s nullglob
stale_candidates=(
  "${LIVE_DIR}/db_error.txt"
  "${LIVE_DIR}/panic_log.txt"
  "${LIVE_DIR}/test_db"
  "${LIVE_DIR}"/*.backup_*
  "${LIVE_DIR}"/*.rollback-*
)
shopt -u nullglob
if [[ "${#stale_candidates[@]}" -gt 0 ]]; then
  mkdir -p "${ARCHIVE_DIR}/opt-stale"
  for stale_item in "${stale_candidates[@]}"; do
    if [[ -e "$stale_item" ]]; then
      mv -f "$stale_item" "${ARCHIVE_DIR}/opt-stale/"
    fi
  done
  echo "[OK] Archived ${#stale_candidates[@]} stale item(s) from ${LIVE_DIR} to ${ARCHIVE_DIR}/opt-stale"
else
  echo "[OK] No stale artifacts matched in ${LIVE_DIR}"
fi

echo "=== [5/9] Pruning excess *-pre-flex-ui backups (retaining newest 10) ==="
if [[ -d "$BACKUP_ROOT" ]]; then
  mapfile -d '' -t automated_backups < <(
    find "$BACKUP_ROOT" -mindepth 1 -maxdepth 1 -type d \
      -regextype posix-extended \
      -regex '.*/[0-9]{8}-[0-9]{6}-pre-flex-ui' \
      -printf '%p\0' | sort -z
  )
  backup_keep_count=10
  delete_count=$((${#automated_backups[@]} - backup_keep_count))
  removed_backups=0
  if (( delete_count > 0 )); then
    for ((index=0; index<delete_count; index++)); do
      candidate="${automated_backups[$index]}"
      [[ -e "$candidate/.retain" || -L "$candidate" ]] && continue
      [[ -f "$candidate/server_debian" && -f "$candidate/dormitory.db" ]] || continue
      resolved="$(realpath "$candidate")"
      [[ "$(dirname "$resolved")" == "$BACKUP_ROOT" ]] || continue
      rm -rf --one-file-system -- "$candidate"
      removed_backups=$((removed_backups + 1))
    done
  fi
  echo "[OK] Pruned ${removed_backups} old *-pre-flex-ui backup(s)"
fi

if [[ -d "$ARCHIVE_DIR" ]] && id -u fang >/dev/null 2>&1; then
  chown -R fang:fang "$ARCHIVE_DIR"
fi

echo "=== [6/9] Stopping dormitory.service for WAL migration, integrity check, and ownership hardening ==="
systemctl stop dormitory.service || true

if command -v sqlite3 >/dev/null 2>&1; then
  if [[ -f "$MASTER_DB" ]]; then
    master_integrity="$(sqlite3 "$MASTER_DB" ".timeout 10000" "PRAGMA integrity_check;")"
    master_journal="$(sqlite3 "$MASTER_DB" ".timeout 10000" "PRAGMA journal_mode;")"
    echo "[DB] dormitory.db integrity=${master_integrity} journal_mode=${master_journal}"
  fi
  if [[ -d "$TENANT_DIR" ]]; then
    while IFS= read -r tenant_db; do
      tenant_name="$(basename "$tenant_db")"
      tenant_journal="$(sqlite3 "$tenant_db" ".timeout 10000" "PRAGMA journal_mode=WAL;")"
      tenant_integrity="$(sqlite3 "$tenant_db" ".timeout 10000" "PRAGMA integrity_check;")"
      echo "[DB] ${tenant_name} integrity=${tenant_integrity} journal_mode=${tenant_journal}"
    done < <(find "$TENANT_DIR" -maxdepth 1 -type f -name 'tenant_*.db' -print | sort)
  fi
else
  echo "[WARN] sqlite3 not installed; skipped WAL migration and integrity checks" >&2
fi

chown -R dorminet:dorminet "$LIVE_DIR"
if [[ -f "$ENV_FILE" ]]; then
  chown dorminet:dorminet "$ENV_FILE"
  chmod 0600 "$ENV_FILE"
fi
echo "[OK] Applied dorminet:dorminet ownership across ${LIVE_DIR} (and 0600 on .env)"

echo "=== [7/9] Installing hardened dormitory.service unit ==="
UNIT_SOURCE=""
for candidate_unit in \
  "${SCRIPT_DIR}/../dormitory.service" \
  "${WORKSPACE_DIR}/backend-dorm/dormitory.service"; do
  if [[ -f "$candidate_unit" ]]; then
    UNIT_SOURCE="$candidate_unit"
    break
  fi
done

if [[ -n "$UNIT_SOURCE" ]]; then
  install -o root -g root -m 0644 "$UNIT_SOURCE" "$SERVICE_UNIT"
else
  cat <<'EOF' > "$SERVICE_UNIT"
[Unit]
Description=Dormitory Go Backend
After=network.target

[Service]
Type=simple
User=dorminet
Group=dorminet
EnvironmentFile=-/opt/dormitory/.env
WorkingDirectory=/opt/dormitory
ExecStart=/opt/dormitory/server_debian
Restart=always
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/opt/dormitory

[Install]
WantedBy=multi-user.target
EOF
  chown root:root "$SERVICE_UNIT"
  chmod 0644 "$SERVICE_UNIT"
fi

systemctl daemon-reload
systemctl enable dormitory.service
systemctl start dormitory.service

healthy="false"
for _ in $(seq 1 15); do
  if systemctl is-active --quiet dormitory.service && \
     curl --fail --silent --show-error --connect-timeout 3 --max-time 5 "http://127.0.0.1:${PORT}/api/system/ping" >/dev/null 2>&1; then
    healthy="true"
    break
  fi
  sleep 1
done

if [[ "$healthy" != "true" ]]; then
  echo "[ERROR] dormitory.service failed health check on 127.0.0.1:${PORT}" >&2
  systemctl status dormitory.service --no-pager || true
  exit 1
fi
echo "[OK] dormitory.service active and healthy on 127.0.0.1:${PORT}"

echo "=== [8/9] Enforcing UFW firewall (lock external port 4283) ==="
if ! command -v ufw >/dev/null 2>&1; then
  DEBIAN_FRONTEND=noninteractive apt-get update >/dev/null
  DEBIAN_FRONTEND=noninteractive apt-get install -y ufw >/dev/null
fi

remove_ufw_allow_rules_for_port() {
  local target_port="$1"
  local numbered_rules rule_num
  local iterations=0
  ufw --force delete allow "${target_port}/tcp" >/dev/null 2>&1 || true
  ufw --force delete allow "${target_port}" >/dev/null 2>&1 || true
  while (( iterations < 50 )); do
    iterations=$((iterations + 1))
    numbered_rules="$(ufw status numbered 2>/dev/null || true)"
    rule_num="$(awk -v p="${target_port}" '
      /^\[[[:space:]]*[0-9]+\]/ && ($0 ~ ("(]|[[:space:]])" p "(/tcp)?([[:space:]]|$)")) && ($0 ~ /ALLOW/) {
        line = $0
        sub(/^\[[[:space:]]*/, "", line)
        sub(/\].*$/, "", line)
        print line
        exit
      }' <<<"$numbered_rules" || true)"
    if [[ -z "$rule_num" ]]; then
      break
    fi
    ufw --force delete "$rule_num" >/dev/null 2>&1 || break
  done
}

ufw allow 22/tcp
remove_ufw_allow_rules_for_port "4283"
ufw prepend deny 4283/tcp 2>/dev/null || ufw insert 1 deny 4283/tcp 2>/dev/null || ufw deny 4283/tcp
if [[ "$PORT" != "4283" ]]; then
  remove_ufw_allow_rules_for_port "$PORT"
  ufw prepend deny "${PORT}/tcp" 2>/dev/null || ufw insert 1 deny "${PORT}/tcp" 2>/dev/null || ufw deny "${PORT}/tcp"
fi
ufw_status_output="$(ufw status 2>/dev/null || true)"
if ! grep -q '^Status: active' <<<"$ufw_status_output"; then
  ufw --force enable
fi
ufw status verbose

echo "=== [9/9] Media reconciliation and host memory/swap guidance ==="
if command -v sqlite3 >/dev/null 2>&1 && [[ -f "$MASTER_DB" ]]; then
  media_rows="$(sqlite3 "$MASTER_DB" ".timeout 5000" "SELECT count(*) FROM media_objects;" 2>/dev/null || echo "unknown")"
else
  media_rows="unknown"
fi
if [[ -d "$UPLOADS_DIR" ]]; then
  upload_files="$(find "$UPLOADS_DIR" -type f | wc -l | tr -d ' ')"
else
  upload_files="0"
fi
echo "[MEDIA] media_objects rows=${media_rows}, files in uploads/=${upload_files}"

echo "[MEMORY] Current memory and swap usage (free -m):"
free -m
echo "[GUIDANCE] If swap usage remains near 100% due to co-hosted Java/Minecraft (-Xmx4G), migrate Minecraft off-host, reduce -Xmx, or provision additional RAM/swap to prevent OOM kills."
echo "HARDENING_COMPLETE"
