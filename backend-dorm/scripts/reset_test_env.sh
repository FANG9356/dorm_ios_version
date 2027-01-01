#!/usr/bin/env bash
# reset_test_env.sh — สคริปต์จัดการรีเซ็ตระบบและเคลียร์การผูก LINE สำหรับการทดสอบ DormiNetX
# ตำแหน่งบนเซิร์ฟเวอร์: /home/fang/dorminet_workspace/reset_test_env.sh
set -euo pipefail

WORKSPACE_DIR="/home/fang/dorminet_workspace"
LIVE_DIR="/opt/dormitory"
ENV_FILE="${LIVE_DIR}/.env"
MASTER_DB="${LIVE_DIR}/dormitory.db"
TENANT_DIR="${LIVE_DIR}/dorm_data"
UPLOADS_DIR="${LIVE_DIR}/uploads"
TIMESTAMP="$(date +%Y%m%d-%H%M%S)"
BACKUP_DIR="${WORKSPACE_DIR}/backups/${TIMESTAMP}-reset-backup"

read_env_port() {
    local parsed_port=""
    if sudo test -f "${ENV_FILE}"; then
        parsed_port="$(sudo grep -E '^PORT=' "${ENV_FILE}" 2>/dev/null | tail -n1 | cut -d= -f2- | tr -d '"\r ' || true)"
    fi
    if [[ "$parsed_port" =~ ^[0-9]+$ ]]; then
        echo "$parsed_port"
    else
        echo "4282"
    fi
}

PORT="$(read_env_port)"

require_reset_guard() {
    local action_label="$1"
    if [[ "${ALLOW_DANGEROUS_RESET:-}" != "YES" ]]; then
        echo "[BLOCKED] Destructive action '${action_label}' requires ALLOW_DANGEROUS_RESET=YES in the environment." >&2
        exit 1
    fi
    read -rp "ยืนยันการดำเนินการ '${action_label}' หรือไม่? (พิมพ์ YES เพื่อยืนยัน): " confirm
    if [[ "$confirm" != "YES" ]]; then
        echo "[CANCELLED] ยกเลิกการดำเนินการ '${action_label}'"
        exit 1
    fi
}

apply_runtime_ownership() {
    sudo find "${LIVE_DIR}" -maxdepth 1 -name 'dormitory.db*' -exec chown dorminet:dorminet {} + 2>/dev/null || true
    if sudo test -d "${TENANT_DIR}"; then
        sudo chown -R dorminet:dorminet "${TENANT_DIR}"
    fi
    if sudo test -d "${UPLOADS_DIR}"; then
        sudo chown -R dorminet:dorminet "${UPLOADS_DIR}"
    fi
}

clear_tables_if_present() {
    local db_path="$1"
    shift
    local table_name exists
    for table_name in "$@"; do
        exists="$(sudo sqlite3 "$db_path" ".timeout 10000" "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='${table_name}';")"
        if [[ "$exists" == "1" ]]; then
            sudo sqlite3 "$db_path" ".timeout 10000" "DELETE FROM \"${table_name}\";"
        fi
    done
    sudo sqlite3 "$db_path" ".timeout 10000" "VACUUM;"
}

backup_now() {
    echo "[BACKUP] กำลังสำรองฐานข้อมูลก่อนดำเนินการที่: ${BACKUP_DIR} ..."
    mkdir -p "${BACKUP_DIR}"
    if sudo test -f "${MASTER_DB}"; then
        sudo sqlite3 "${MASTER_DB}" ".timeout 10000" ".backup '${BACKUP_DIR}/dormitory.db'"
    fi
    if sudo test -d "${TENANT_DIR}"; then
        sudo mkdir -p "${BACKUP_DIR}/dorm_data"
        while IFS= read -r tenant_db; do
            sudo sqlite3 "$tenant_db" ".timeout 10000" ".backup '${BACKUP_DIR}/dorm_data/$(basename "$tenant_db")'"
        done < <(sudo find "${TENANT_DIR}" -maxdepth 1 -type f -name "tenant_*.db" -print)
    fi
    echo "[OK] สำรองข้อมูลเรียบร้อยแล้ว"
}

wait_for_health() {
    local attempt
    for attempt in $(seq 1 15); do
        if sudo systemctl is-active --quiet dormitory.service && \
           curl --fail --silent --connect-timeout 3 --max-time 5 "http://127.0.0.1:${PORT}/api/system/ping" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
    done
    return 1
}

unlink_line() {
    require_reset_guard "unlink_line"
    echo "[LINE] กำลังเคลียร์การผูก LINE ของลูกบ้านทั้งหมด..."
    backup_now
    if sudo test -f "${MASTER_DB}"; then
        clear_tables_if_present "${MASTER_DB}" "line_links" "line_notification_outbox"
    fi
    if sudo test -d "${TENANT_DIR}"; then
        while IFS= read -r db; do
            echo "   - ปลด LINE ในฐานข้อมูล: $(basename "$db")"
            sudo sqlite3 "$db" ".timeout 10000" "UPDATE users SET line_user_id = '', bot_state = 'none';"
            clear_tables_if_present "$db" "line_notification_outbox"
        done < <(sudo find "${TENANT_DIR}" -maxdepth 1 -type f -name "tenant_*.db" -print | sort)
    fi
    apply_runtime_ownership
    echo ""
    echo "[OK] ปลดการผูก LINE ของลูกบ้านเรียบร้อยแล้ว"
    echo "ลูกบ้านสามารถเปิด LIFF เพื่อเชื่อมต่อห้องใหม่ หรือพิมพ์ข้อความหา LINE Official Account เพื่อเริ่มผูกบัญชีใหม่ได้ทันที"
}

clear_data_keep_admin() {
    require_reset_guard "clear_data_keep_admin"
    echo "[RESET] กำลังรีเซ็ตข้อมูลหอพักทั้งหมด (เก็บบัญชี Admin เดิมไว้)..."
    backup_now
    echo "[STOP] สั่งหยุด dormitory.service ชั่วคราว..."
    sudo systemctl stop dormitory.service

    echo "[CLEAN] ล้างประวัติ Sync, Auth tokens, Media metadata และ LINE Links ใน Master DB..."
    if sudo test -f "${MASTER_DB}"; then
        clear_tables_if_present "${MASTER_DB}" \
            "sync_snapshots" \
            "line_links" \
            "line_delivery_logs" \
            "line_notification_outbox" \
            "media_objects" \
            "sessions" \
            "one_time_tokens" \
            "auth_rate_limits" \
            "signup_verifications" \
            "password_resets"
    fi

    if sudo test -d "${TENANT_DIR}"; then
        while IFS= read -r db; do
            echo "[CLEAN] ล้างข้อมูลในฐานข้อมูล: $(basename "$db")"
            clear_tables_if_present "$db" \
                "users" \
                "rooms" \
                "room_types" \
                "payments" \
                "maintenances" \
                "financial_audits" \
                "deposit_refunds" \
                "room_conditions" \
                "system_logs" \
                "line_notification_outbox" \
                "sqlite_sequence"
        done < <(sudo find "${TENANT_DIR}" -maxdepth 1 -type f -name "tenant_*.db" -print | sort)
    fi

    echo "[CLEAN] ล้างไฟล์สลิปและรูปภาพที่อัปโหลด..."
    if sudo test -d "${UPLOADS_DIR}"; then
        sudo find "${UPLOADS_DIR}" -mindepth 1 -delete
    fi
    sudo mkdir -p "${UPLOADS_DIR}"
    sudo chmod 755 "${UPLOADS_DIR}"
    apply_runtime_ownership

    echo "[START] สั่งเริ่ม dormitory.service ใหม่..."
    sudo systemctl start dormitory.service

    if wait_for_health; then
        echo ""
        echo "[OK] ล้างข้อมูลระบบบนเซิร์ฟเวอร์เรียบร้อยแล้ว (บัญชี Admin เดิมยังคงอยู่ ล็อกอินได้ตามปกติ)"
        echo ""
        echo "[NOTE] สำหรับแอป iOS (Local-First): ต้องลบแอป DormiNetX ออกจาก iPhone แล้วติดตั้งใหม่"
        echo "       เพื่อล้าง SwiftData บนเครื่องให้สะอาด ไม่เช่นนั้นเครื่องจะส่งข้อมูลเดิมกลับขึ้นมาบนเซิร์ฟเวอร์"
    else
        echo "[ERROR] เซิร์ฟเวอร์ไม่ตอบสนอง กรุณาตรวจสอบ logs ด้วย: sudo journalctl -u dormitory.service -n 30" >&2
        exit 1
    fi
}

factory_reset() {
    require_reset_guard "factory_reset"
    echo "[FACTORY RESET] กำลังรีเซ็ตระบบทั้งหมดเป็นค่าเริ่มต้น (รวมบัญชี Admin และฐานข้อมูล Tenant)..."
    backup_now
    echo "[STOP] สั่งหยุด dormitory.service ชั่วคราว..."
    sudo systemctl stop dormitory.service

    if sudo test -f "${MASTER_DB}"; then
        echo "[CLEAN] ล้างข้อมูลทุกตารางใน Master DB..."
        clear_tables_if_present "${MASTER_DB}" \
            "admins" \
            "sync_snapshots" \
            "line_links" \
            "line_delivery_logs" \
            "line_notification_outbox" \
            "media_objects" \
            "sessions" \
            "one_time_tokens" \
            "auth_rate_limits" \
            "signup_verifications" \
            "password_resets" \
            "sqlite_sequence"
    fi

    if sudo test -d "${TENANT_DIR}"; then
        echo "[CLEAN] ลบฐานข้อมูล Tenant ทั้งหมดใน ${TENANT_DIR}..."
        sudo find "${TENANT_DIR}" -maxdepth 1 -type f \( -name "tenant_*.db" -o -name "tenant_*.db-wal" -o -name "tenant_*.db-shm" \) -delete
    else
        sudo mkdir -p "${TENANT_DIR}"
    fi

    echo "[CLEAN] ล้างไฟล์สลิปและรูปภาพที่อัปโหลด..."
    if sudo test -d "${UPLOADS_DIR}"; then
        sudo find "${UPLOADS_DIR}" -mindepth 1 -delete
    fi
    sudo mkdir -p "${UPLOADS_DIR}"
    sudo chmod 755 "${UPLOADS_DIR}"
    apply_runtime_ownership

    echo "[START] สั่งเริ่ม dormitory.service ใหม่..."
    sudo systemctl start dormitory.service

    if wait_for_health; then
        echo ""
        echo "[OK] ทำ Factory Reset เรียบร้อยแล้ว"
        echo "ให้ลบแอป DormiNetX บน iPhone แล้วติดตั้งใหม่ เพื่อลงทะเบียน Admin ใหม่ตั้งแต่หน้าแรก"
    else
        echo "[ERROR] เซิร์ฟเวอร์ไม่ตอบสนองหลัง Factory Reset กรุณาตรวจสอบ logs ด้วย: sudo journalctl -u dormitory.service -n 30" >&2
        exit 1
    fi
}

show_status() {
    echo "=== ตรวจสอบสถานะข้อมูลปัจจุบัน (PORT=${PORT}) ==="
    if sudo test -f "${MASTER_DB}"; then
        echo -n "จำนวน Admin: "
        sudo sqlite3 "${MASTER_DB}" ".timeout 5000" "SELECT count(*) FROM admins;" 2>/dev/null || echo "0"
        echo -n "จำนวน Sync Snapshots: "
        sudo sqlite3 "${MASTER_DB}" ".timeout 5000" "SELECT count(*) FROM sync_snapshots;" 2>/dev/null || echo "0"
        echo -n "จำนวน LINE ที่ผูกอยู่ (line_links): "
        sudo sqlite3 "${MASTER_DB}" ".timeout 5000" "SELECT count(*) FROM line_links WHERE status = 'linked';" 2>/dev/null || echo "0"
        echo -n "จำนวน Media Objects: "
        sudo sqlite3 "${MASTER_DB}" ".timeout 5000" "SELECT count(*) FROM media_objects;" 2>/dev/null || echo "0"
    else
        echo "ไม่พบ Master DB ที่ ${MASTER_DB}"
    fi
    if sudo test -d "${TENANT_DIR}"; then
        while IFS= read -r db; do
            echo "--- ฐานข้อมูล $(basename "$db") ---"
            echo -n "จำนวนห้องพัก: "
            sudo sqlite3 "$db" ".timeout 5000" "SELECT count(*) FROM rooms;" 2>/dev/null || echo "0"
            echo -n "จำนวนลูกบ้าน: "
            sudo sqlite3 "$db" ".timeout 5000" "SELECT count(*) FROM users;" 2>/dev/null || echo "0"
            echo -n "จำนวนบิล/การชำระเงิน: "
            sudo sqlite3 "$db" ".timeout 5000" "SELECT count(*) FROM payments;" 2>/dev/null || echo "0"
            echo -n "จำนวนงานแจ้งซ่อม: "
            sudo sqlite3 "$db" ".timeout 5000" "SELECT count(*) FROM maintenances;" 2>/dev/null || echo "0"
        done < <(sudo find "${TENANT_DIR}" -maxdepth 1 -type f -name "tenant_*.db" -print | sort)
    fi
}

action="${1:-menu}"
case "$action" in
    line|unlink|1)
        unlink_line
        ;;
    data|clear|2)
        clear_data_keep_admin
        ;;
    factory|full|3)
        factory_reset
        ;;
    status|stat|4)
        show_status
        ;;
    menu)
        echo "================================================="
        echo "      เครื่องมือรีเซ็ตระบบสำหรับทดสอบ DormiNetX      "
        echo "================================================="
        echo "1) ปลดการผูก LINE ลูกบ้านทั้งหมด (Unlink LINE Only)"
        echo "2) รีเซ็ตข้อมูลหอพักทั้งหมดจาก 0 (เก็บบัญชี Admin เดิมไว้)"
        echo "3) รีเซ็ตเกลี้ยง 100% แบบโรงงาน (Factory Reset รวม Admin)"
        echo "4) ดูสถานะและจำนวนข้อมูลปัจจุบัน (Status)"
        echo "5) ยกเลิก / ออก (Exit)"
        echo "-------------------------------------------------"
        read -rp "กรุณาเลือกตัวเลือก [1-5]: " choice
        case "$choice" in
            1) unlink_line ;;
            2) clear_data_keep_admin ;;
            3) factory_reset ;;
            4) show_status ;;
            *) echo "ยกเลิกการทำงาน" ;;
        esac
        ;;
    *)
        echo "การใช้งาน: $0 [line | data | factory | status]"
        exit 1
        ;;
esac
