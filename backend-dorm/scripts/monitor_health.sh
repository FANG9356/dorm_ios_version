#!/usr/bin/env bash
set -euo pipefail

# DormiNetX - Health Monitoring Script
# Example cronjob: * * * * * /opt/dormitory/scripts/monitor_health.sh

ENV_FILE="/opt/dormitory/.env"
LOG_FILE="/var/log/dorminet_monitor.log"
MAX_LOG_LINES=5000
PUBLIC_URL="${HEALTH_URL:-https://dorminet.studio/api/system/ping}"

read_env_port() {
    local parsed_port=""
    if [[ -r "$ENV_FILE" ]]; then
        parsed_port="$(grep -E '^PORT=' "$ENV_FILE" 2>/dev/null | tail -n1 | cut -d= -f2- | tr -d '"\r ' || true)"
    fi
    if [[ "$parsed_port" =~ ^[0-9]+$ ]]; then
        echo "$parsed_port"
        return 0
    fi
    return 1
}

rotate_log_if_needed() {
    local line_count tail_content
    if [[ -f "$LOG_FILE" && -w "$LOG_FILE" ]]; then
        line_count="$(wc -l < "$LOG_FILE" | tr -d ' ')"
        if [[ "$line_count" -gt "$MAX_LOG_LINES" ]]; then
            if ! mv -f "$LOG_FILE" "${LOG_FILE}.1" 2>/dev/null; then
                tail_content="$(tail -n 1000 "$LOG_FILE" 2>/dev/null || true)"
                if ! printf '%s\n' "$tail_content" > "$LOG_FILE" 2>/dev/null; then
                    : > "$LOG_FILE" 2>/dev/null || true
                fi
            fi
        fi
    fi
}

write_log() {
    local level="$1"
    local message="$2"
    local line
    line="$(date '+%Y-%m-%d %H:%M:%S') - ${level} - ${message}"
    if [[ -w "$LOG_FILE" ]] || { [[ ! -e "$LOG_FILE" ]] && [[ -w "$(dirname "$LOG_FILE")" ]]; }; then
        rotate_log_if_needed
        if printf '%s\n' "$line" >> "$LOG_FILE" 2>/dev/null; then
            return 0
        fi
    fi
    if command -v logger >/dev/null 2>&1; then
        logger -t dorminet-monitor "${level} - ${message}"
    else
        printf '%s\n' "$line" >&2
    fi
}

probe_url() {
    local url="$1"
    local code
    code="$(curl --connect-timeout 5 --max-time 10 --write-out "%{http_code}" --silent --output /dev/null "$url" || true)"
    if [[ -z "$code" ]]; then
        code="000"
    fi
    echo "$code"
}

check_health() {
    local port="4282"
    local env_port_found="false"
    if port_from_env="$(read_env_port)"; then
        port="$port_from_env"
        env_port_found="true"
    fi

    local local_url="http://127.0.0.1:${port}/api/system/ping"
    local local_code
    local_code="$(probe_url "$local_url")"

    if [[ "$env_port_found" == "false" && "$local_code" == "000" ]]; then
        local fallback_code
        fallback_code="$(probe_url "http://127.0.0.1:4283/api/system/ping")"
        if [[ "$fallback_code" != "000" ]]; then
            port="4283"
            local_url="http://127.0.0.1:4283/api/system/ping"
            local_code="$fallback_code"
        fi
    fi

    local public_code
    public_code="$(probe_url "$PUBLIC_URL")"

    if [[ "$local_code" == "200" && "$public_code" == "200" ]]; then
        write_log "HEALTHY" "local(${port}) HTTP ${local_code}, public HTTP ${public_code}"
    else
        write_log "UNHEALTHY" "local(${port}) HTTP ${local_code}, public HTTP ${public_code}"
        return 1
    fi
}

check_health
