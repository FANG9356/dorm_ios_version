#!/usr/bin/env bash
set -euo pipefail

WORKSPACE_DIR="/home/fang/dorminet_workspace"
archive_path="${1:-${WORKSPACE_DIR}/dorminet-flex-source.tar.gz}"
timestamp="$(date +%Y%m%d-%H%M%S)"
build_dir="${WORKSPACE_DIR}/dorminet-flex-build-${timestamp}"
backup_dir="${WORKSPACE_DIR}/backups/${timestamp}-pre-flex-ui"
live_dir="/opt/dormitory"
live_binary="${live_dir}/server_debian"
env_file="${live_dir}/.env"
master_database="${live_dir}/dormitory.db"
tenant_database_dir="${live_dir}/dorm_data"
public_dir="${live_dir}/public"
service_unit="/etc/systemd/system/dormitory.service"
deploy_lock="${WORKSPACE_DIR}/.dorminet-flex-deploy.lock"

# Agents share this deployment path. Serialize deploys so a second agent
# cannot replace the source archive or service binary while one deploy is in
# progress.
exec 9>"$deploy_lock"
if ! flock -n 9; then
  echo "Another DormiNetX deploy is already running" >&2
  exit 1
fi

read_env_port() {
  local parsed_port=""
  if sudo test -f "$env_file"; then
    parsed_port="$(sudo grep -E '^PORT=' "$env_file" 2>/dev/null | tail -n1 | cut -d= -f2- | tr -d '"\r ' || true)"
  fi
  if [[ "$parsed_port" =~ ^[0-9]+$ ]]; then
    echo "$parsed_port"
  else
    echo "4282"
  fi
}

verify_env_nonsecret_flags() {
  if ! sudo test -f "$env_file"; then
    echo "WARNING: ${env_file} not found; cannot verify TRUST_CLOUDFLARE_PROXY or PUBLIC_BASE_URL" >&2
    return 0
  fi
  if ! sudo grep -qE '^[[:space:]]*TRUST_CLOUDFLARE_PROXY=["'\'']?true["'\'']?[[:space:]]*$' "$env_file" 2>/dev/null; then
    echo "WARNING: TRUST_CLOUDFLARE_PROXY=true is missing in ${env_file}; Cloudflare client IP rate-limiting may collapse to loopback" >&2
  fi
  if ! sudo grep -qE '^[[:space:]]*PUBLIC_BASE_URL=["'\'']?[^[:space:]"'\'']+["'\'']?[[:space:]]*$' "$env_file" 2>/dev/null; then
    echo "WARNING: PUBLIC_BASE_URL is missing in ${env_file}; signed QR and public links will rely on fallback defaults" >&2
  fi
}

ensure_dorminet_user() {
  if ! id -u dorminet >/dev/null 2>&1; then
    sudo useradd --system --home-dir "$live_dir" --shell /usr/sbin/nologin dorminet
  fi
}

apply_runtime_ownership() {
  local dir_path
  if sudo test -d "$live_dir"; then
    sudo chown dorminet:dorminet "$live_dir"
  fi
  if sudo test -e "$live_binary"; then
    sudo chown dorminet:dorminet "$live_binary"
  fi
  if sudo test -f "$env_file"; then
    sudo chown dorminet:dorminet "$env_file"
    sudo chmod 0600 "$env_file"
  fi
  sudo find "$live_dir" -maxdepth 1 -name 'dormitory.db*' -exec chown dorminet:dorminet {} + 2>/dev/null || true
  for dir_path in \
    "${live_dir}/dorm_data" \
    "${live_dir}/uploads" \
    "${live_dir}/public" \
    "${live_dir}/backups" \
    "${live_dir}/backups_zip"; do
    if sudo test -e "$dir_path"; then
      sudo chown -R dorminet:dorminet "$dir_path"
    fi
  done
}

port="$(read_env_port)"
verify_env_nonsecret_flags
ensure_dorminet_user

mkdir -p "$build_dir" "$backup_dir"
tar -xzf "$archive_path" -C "$build_dir"
cd "$build_dir/backend-dorm"
CGO_ENABLED=1 /usr/local/go/bin/go build -trimpath -o server_debian .
new_sha="$(sha256sum server_debian | awk '{print $1}')"

if sudo test -f "$live_binary"; then
  sudo cp -p "$live_binary" "$backup_dir/server_debian"
fi

if command -v sqlite3 >/dev/null 2>&1; then
  if sudo test -f "$master_database"; then
    sudo sqlite3 "$master_database" ".timeout 10000" ".backup '$backup_dir/dormitory.db'"
  fi
  if sudo test -d "$tenant_database_dir"; then
    sudo mkdir -p "$backup_dir/dorm_data"
    while IFS= read -r tenant_database; do
      tenant_name="$(basename "$tenant_database")"
      sudo sqlite3 "$tenant_database" ".timeout 10000" ".backup '$backup_dir/dorm_data/$tenant_name'"
    done < <(sudo find "$tenant_database_dir" -maxdepth 1 -type f -name 'tenant_*.db' -print)
  fi
else
  if sudo test -f "$master_database"; then
    sudo cp -p "$master_database" "$backup_dir/dormitory.db"
  fi
  if sudo test -d "$tenant_database_dir"; then
    sudo cp -a "$tenant_database_dir" "$backup_dir/dorm_data"
  fi
fi

if sudo test -d "$public_dir"; then
  sudo cp -a "$public_dir" "$backup_dir/public"
fi

if sudo test -f "$service_unit"; then
  sudo cp -p "$service_unit" "$backup_dir/dormitory.service"
fi

rollback() {
  echo "Deploy or health check failed; rolling back binary, databases, public assets, and service..." >&2
  sudo systemctl stop dormitory.service || true

  if sudo test -f "$backup_dir/server_debian"; then
    sudo install -m 0755 "$backup_dir/server_debian" "$live_binary"
  fi

  if sudo test -f "$backup_dir/dormitory.db"; then
    sudo rm -f "${master_database}-wal" "${master_database}-shm"
    sudo cp -p "$backup_dir/dormitory.db" "$master_database"
  fi

  if sudo test -d "$backup_dir/dorm_data"; then
    sudo mkdir -p "$tenant_database_dir"
    sudo rm -f "$tenant_database_dir"/tenant_*.db-wal "$tenant_database_dir"/tenant_*.db-shm
    while IFS= read -r backed_tenant; do
      sudo cp -p "$backed_tenant" "$tenant_database_dir/$(basename "$backed_tenant")"
    done < <(sudo find "$backup_dir/dorm_data" -maxdepth 1 -type f -name 'tenant_*.db' -print)
  fi

  if sudo test -d "$backup_dir/public"; then
    sudo rm -rf "$public_dir"
    sudo cp -a "$backup_dir/public" "$public_dir"
  fi

  if sudo test -f "$backup_dir/dormitory.service"; then
    sudo install -o root -g root -m 0644 "$backup_dir/dormitory.service" "$service_unit"
    sudo systemctl daemon-reload || true
  fi

  apply_runtime_ownership
  sudo systemctl restart dormitory.service || true
}

sudo systemctl stop dormitory.service || true

if ! sudo install -m 0755 server_debian "$live_binary"; then
  rollback
  exit 1
fi

if [[ -d "$build_dir/backend-dorm/public" ]]; then
  find "$build_dir/backend-dorm/public" -name '._*' -delete
  sudo mkdir -p "$public_dir"
  if ! sudo cp -a "$build_dir/backend-dorm/public/." "$public_dir/"; then
    rollback
    exit 1
  fi
  sudo find "$public_dir" -name '._*' -delete
fi

if [[ -f "$build_dir/backend-dorm/dormitory.service" ]]; then
  if ! sudo install -o root -g root -m 0644 "$build_dir/backend-dorm/dormitory.service" "$service_unit"; then
    rollback
    exit 1
  fi
  sudo systemctl daemon-reload
  sudo systemctl enable dormitory.service
fi

apply_runtime_ownership

if ! sudo systemctl start dormitory.service; then
  rollback
  exit 1
fi

healthy=false
for _ in $(seq 1 15); do
  if sudo systemctl is-active --quiet dormitory.service && \
    curl --fail --silent --show-error --connect-timeout 3 --max-time 5 "http://127.0.0.1:${port}/api/system/ping" >/dev/null; then
    healthy=true
    break
  fi
  sleep 1
done

if [[ "$healthy" != "true" ]]; then
  rollback
  exit 1
fi

if ! sudo systemctl is-active --quiet dormitory.service; then
  echo "ERROR: dormitory.service is not active after startup. Rolling back..." >&2
  rollback
  exit 1
fi

echo "DEPLOY_SUCCESS"
echo "NEW_SHA=${new_sha}"
echo "BACKUP_DIR=${backup_dir}"
echo "PORT=${port}"

sudo systemctl is-active dormitory.service
curl --fail --silent --show-error --connect-timeout 3 --max-time 5 "http://127.0.0.1:${port}/api/system/ping"
echo

if command -v sqlite3 >/dev/null 2>&1; then
  if sudo test -f "$master_database"; then
    if ! master_integrity="$(sudo sqlite3 "$master_database" ".timeout 10000" "PRAGMA integrity_check;")" || [[ "$master_integrity" != "ok" ]]; then
      echo "ERROR: Integrity check failed for master DB: ${master_integrity:-command_failed}" >&2
      rollback
      exit 1
    fi
    master_journal="$(sudo sqlite3 "$master_database" ".timeout 10000" "PRAGMA journal_mode;")"
    echo "MASTER_DB_INTEGRITY=${master_integrity}"
    echo "MASTER_DB_JOURNAL=${master_journal}"
    sudo sqlite3 "$master_database" ".timeout 10000" \
      "SELECT name FROM pragma_table_info('line_notification_outbox') WHERE name IN ('cost','reported_at','resolved_at','payment_method','maintenance_updated_at','maintenance_record_id') ORDER BY name;"
  fi
  if sudo test -d "$tenant_database_dir"; then
    while IFS= read -r tenant_database; do
      tenant_name="$(basename "$tenant_database")"
      if ! tenant_integrity="$(sudo sqlite3 "$tenant_database" ".timeout 10000" "PRAGMA integrity_check;")" || [[ "$tenant_integrity" != "ok" ]]; then
        echo "ERROR: Integrity check failed for ${tenant_name}: ${tenant_integrity:-command_failed}" >&2
        rollback
        exit 1
      fi
      tenant_journal="$(sudo sqlite3 "$tenant_database" ".timeout 10000" "PRAGMA journal_mode;")"
      echo "TENANT_DB=${tenant_name} INTEGRITY=${tenant_integrity} JOURNAL=${tenant_journal}"
    done < <(sudo find "$tenant_database_dir" -maxdepth 1 -type f -name 'tenant_*.db' -print | sort)
  fi
fi

# Keep storage bounded after a fully successful deploy. A `.retain` marker
# exempts milestone directories from rotation. Named/manual backups outside
# the timestamped pre-flex-ui pattern are never touched.
cleanup_deploy_artifacts() {
  local build_keep_count=2
  local backup_keep_count=10
  local delete_count index candidate resolved
  local removed_builds=0
  local removed_backups=0
  local -a builds automated_backups

  mapfile -d '' -t builds < <(
    find "${WORKSPACE_DIR}" -maxdepth 1 -type d -name 'dorminet-flex-build-*' \
      -printf '%p\0' | sort -z
  )
  delete_count=$((${#builds[@]} - build_keep_count))
  if (( delete_count < 0 )); then delete_count=0; fi
  for ((index=0; index<delete_count; index++)); do
    candidate="${builds[$index]}"
    [[ "$candidate" == "$build_dir" || -e "$candidate/.retain" ]] && continue
    [[ ! -L "$candidate" && -d "$candidate/backend-dorm" ]] || continue
    [[ "$(basename "$candidate")" =~ ^dorminet-flex-build-[0-9]{8}-[0-9]{6}$ ]] || continue
    resolved="$(realpath "$candidate")"
    [[ "$(dirname "$resolved")" == "${WORKSPACE_DIR}" ]] || continue
    sudo rm -rf --one-file-system -- "$candidate"
    removed_builds=$((removed_builds + 1))
  done

  mapfile -d '' -t automated_backups < <(
    find "${WORKSPACE_DIR}/backups" -mindepth 1 -maxdepth 1 -type d \
      -regextype posix-extended \
      -regex '.*/[0-9]{8}-[0-9]{6}-pre-flex-ui' \
      -printf '%p\0' | sort -z
  )
  delete_count=$((${#automated_backups[@]} - backup_keep_count))
  if (( delete_count < 0 )); then delete_count=0; fi
  for ((index=0; index<delete_count; index++)); do
    candidate="${automated_backups[$index]}"
    [[ "$candidate" == "$backup_dir" || -e "$candidate/.retain" ]] && continue
    [[ ! -L "$candidate" && -f "$candidate/server_debian" && -f "$candidate/dormitory.db" ]] || continue
    [[ "$(basename "$candidate")" =~ ^[0-9]{8}-[0-9]{6}-pre-flex-ui$ ]] || continue
    resolved="$(realpath "$candidate")"
    [[ "$(dirname "$resolved")" == "${WORKSPACE_DIR}/backups" ]] || continue
    sudo rm -rf --one-file-system -- "$candidate"
    removed_backups=$((removed_backups + 1))
  done

  echo "RETENTION_REMOVED_BUILDS=${removed_builds}"
  echo "RETENTION_REMOVED_BACKUPS=${removed_backups}"
}

if ! cleanup_deploy_artifacts; then
  echo "Warning: deploy succeeded but artifact retention cleanup failed" >&2
fi
