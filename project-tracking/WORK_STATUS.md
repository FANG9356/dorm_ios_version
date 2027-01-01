# สถานะการทำงานปัจจุบัน

> สถานะระบบล่าสุด ณ 31 ธันวาคม 2569: แก้ไขประเด็นจากการตรวจประเมิน (Audit Remediation) ในโค้ดและสคริปต์ฝั่ง Local ครบแล้ว — **รอการตรวจ Quality Gate ขั้นสุดท้าย, การทำ Host Hardening / Safe Deploy บน Production ผ่าน `ssh -t`, และการทำ Controlled Field UAT**

อัปเดตล่าสุด: 31 ธันวาคม 2569 (Asia/Bangkok)

## กติกาการตีความสถานะ (ตาม `AGENTS.md`)

- แยก **แก้ไขโค้ดฝั่ง local แล้ว**, **ผ่าน automated tests/build**, **deploy ขึ้น production แล้ว**, และ **ผ่าน Field UAT บนเครื่องจริงแล้ว** ออกจากกันเสมอ
- รายงานสถานะในเอกสารนี้สะท้อนการแก้ไข Audit Remediation วันที่ 31 ธันวาคม 2569 เทียบกับสภาพ Production จริงจากการตรวจแบบ Read-Only (`prod_audit.md` เวลา `2026-12-31T05:55:05Z`)

## สถานะรวมตามโมดูล (ณ 31 ธันวาคม 2569)

| งาน / โมดูล | สถานะ | สิ่งที่แก้ไขในโค้ด/สคริปต์ฝั่ง Local แล้ว | สิ่งที่ยังรอเพื่อปิดบน Production |
| --- | --- | --- | --- |
| Multi-Tenant Public Signup & Rate Limits (`BE-CRIT-01`) | **แก้โค้ดแล้ว (รอ Gate + Deploy)** | เปิด SaaS signup แบบ 2-step email OTP (`POST /api/auth/register/request-otp` -> `POST /api/auth/register`) ผ่านตาราง `signup_verifications`, persistent `auth_rate_limits`, optional `SIGNUP_INVITE_CODE`, `MAX_TENANTS` (default `1000`), และ idle-grace eviction สำหรับ `MAX_OPEN_TENANT_DBS` (default `64`) | รอผล Quality Gate (`go vet`/`go test`/`-race`), deploy ขึ้น production, และ UAT การสมัครหอใหม่พร้อม email OTP |
| Slip Verification & OCR Decommission (`BE-CRIT-02`, `BE-CRIT-03`) | **แก้โค้ดแล้ว (รอ Gate + `ssh -t` Host Cleanup)** | ลบ `backend-dorm/ocr-bot/` และขั้นตอนติดตั้ง OCR ออกจาก `deploy_flex_safe_remote.sh` และสถาปัตยกรรม; ใช้ SlipOK/EasySlip (`utils/slip_verification.go`) เพียงตัวเดียว และบังคับ fail-closed เมื่อยังไม่ได้ตั้งค่าบัญชีรับโอนของหอพัก | บน server จริง `dormitory-ocr.service` (`127.0.0.1:5001`) ยังทำงานอยู่จนกว่าจะรัน `harden_production_host.sh` ผ่าน `ssh -t` เพื่อปิด/ถอดออก และยังรอ controlled UAT ตรวจสลิปจริง |
| Git Tracking & Runtime Media Hygiene (`BE-CRIT-04`) | **แก้ฝั่ง Local แล้ว (รอ Gate)** | ยกเลิกการ track `backend-dorm/backend.log`, `backend-dorm/profiles_temp/`, `backend-dorm/uploads/` ด้วย `git rm --cached` (คง Git history เดิม) และอัปเดต `.gitignore` ครอบคลุม `__pycache__`/`*.pyc` | ตรวจ `git ls-files` ใน Gate 1 และคงวินัยไม่ commit runtime artifacts |
| Cloudflare Ingress, Proxy Trust & Security Headers (`BE-HIGH-01`, `BE-LOW-04`) | **แก้โค้ดแล้ว (รอ `ssh -t` + Deploy)** | บังคับ `LISTEN_HOST=127.0.0.1` default, ตรวจ `TRUST_CLOUDFLARE_PROXY=true` ก่อนเชื่อ `CF-Connecting-IP` ทั้ง loopback และ private IP, เพิ่ม security headers (`nosniff`, `DENY`, `HSTS`, `Referrer-Policy`) และ `CORS_ALLOWED_ORIGINS` allowlist | ปัจจุบัน `202.29.232.28:4283` ยังเปิดรับ HTTP ตรงบนอินเทอร์เน็ต; ต้องรัน `harden_production_host.sh` (`ufw`) + ตรวจ `.env` + deploy ผ่าน `ssh -t` |
| Tenant DB Fail-Closed, RBAC, Sync & Audit Ledger (`BE-HIGH-02`..`10`, `BE-MED-01`..`10`, `BE-LOW-01`..`05`) | **แก้โค้ดแล้ว (รอ Gate + Deploy)** | เปลี่ยนทุก route เป็น `RequestTenantDB` (403 fail-closed), แยก `IsServicesRole` vs `IsOperationalRole`, เติม UTC `last_updated` + `publishLineChanges` + `EnqueueMaintenanceStatusNotification`, ย้าย profile media ไป `/uploads/` + `media_objects`, แปลง QR PromptPay เป็น `/line-qr` ภายในเครื่อง (เลิกใช้ `api.qrserver.com`), รองรับ `external_id` บน `/api/payments/{void,refund,adjust}`, และเพิ่ม regression tests (`remediation_m2_test.go`, `remediation_m3_test.go`, `slip_and_promptpay_test.go`) | รอ Gate 1 (`go vet`, `go test -count=1 ./...`, `go test -count=1 -race ./handlers`), safe deploy, และ controlled UAT หลัง deploy |
| Deployment, Hardening & Ops Scripts (`BE-HIGH-08`, `BE-HIGH-09`, `prod_audit.md`) | **แก้สคริปต์แล้ว (รอ `ssh -t` Execution)** | ปรับ `dormitory.service` เป็น `User=dorminet`, `Group=dorminet` พร้อม systemd sandboxing; ปรับ `deploy_flex_safe_remote.sh` ให้อ่าน `PORT` จาก `.env` (default `4282`), ลบ `._*`, rollback ครบ binary + `dormitory.db` + `tenant_*.db` + `public/` + `dormitory.service`, ตรวจ integrity/WAL ทุก `tenant_*.db`; เพิ่ม `harden_production_host.sh`; ปรับ `reset_test_env.sh` และ `monitor_health.sh` | รอเจ้าของระบบรัน `harden_production_host.sh` และ `deploy_flex_safe_remote.sh` แบบโต้ตอบผ่าน `ssh -t fang@202.29.232.28` |
| iOS App (`DormiNetX`), `DormiNetXTests` & Mocked `DormiNetXUITests` (`IOS-CRIT-01`..`IOS-LOW-02`) | **แก้โค้ดแล้ว (รอ Gate 2 + Device Build/UAT)** | แก้ `AccountScopedStore.makeGuestContainer()`, เอา `checkpoint.pending = false` ที่ทับ legacy migration ออก, แยก `InvoiceGenerator` + เลื่อน auto-billing หลัง initial sync, เพิ่ม `ForcePasswordChangeSheet` (`require_password_change`) + `SignupOTPVerificationSheet`, เพิ่ม `RoomType.isDeletedLocally`, ย้าย `RoomMediaPipeline` ออกจาก `@MainActor` + ใช้ `fetchTenantMedia`, แก้ `MaintenanceWorkflow` ห้ามข้ามขั้น, แปล `Localizable.xcstrings` ครบ, เพิ่ม `DormiNetX.entitlements`, สร้าง `UITestHarness` (`-UITesting` / `-UITestAuthenticated`) และปรับปรุง `DormiNetXTests` + `DormiNetXUITests` | รอ Gate 2 บน Simulator (`iPhone 17` / `iOS 27.2`: `build`, `build-for-testing`, `DormiNetXTests`, mocked `DormiNetXUITests`), จากนั้นจึง build/install บน iPhone จริงและทำ Field UAT |

## สถานะ Production Server ปัจจุบัน (Read-Only Audit `2026-12-31T05:55:05Z`)

ข้อมูลจาก `prod_audit.md` (ตรวจแบบ read-only ก่อนนำแพตช์วันที่ 31 ธันวาคม 2569 ขึ้นเครื่อง):

- **Public Endpoint & Ingress:** `https://dorminet.studio/api/system/ping` ตอบ `HTTP/2 200` (`{"status":"online"}`) ผ่าน Cloudflare Tunnel (`cloudflared.service` -> `http://127.0.0.1:4283`, TLS 1.3; `nginx` ไม่ได้ติดตั้ง); เส้นทาง Auth (`/api/admins/ping`, `/api/sync/meta`, `/api/media/1`) ตอบ `401`; `/uploads/` ตอบ `404`
- **Live Binary:** `/opt/dormitory/server_debian` SHA-256 `fd963afeb973d597b43696c4666e8638771b254ff33f116e1d594c377c54a39a` (build วันที่ 24 พ.ย. 2569 — **ยังเป็นรุ่นก่อนแพตช์ 31 ธ.ค. 2569**)
- **Live Database Baseline:**
  - `dormitory.db`: `PRAGMA integrity_check` = `ok`, `journal_mode` = `wal`, `admins` = `4`, `line_links` = `2`, `line_notification_outbox` `sent` = `32` (`0` pending/failed), `media_objects` = `0`, `sync_snapshots` = `109` แถว (**snapshot baseline ล่าสุด `v109` ณ `2026-12-08T14:00:00Z`**; หมายเหตุ: เลข `v161` ในเอกสารเดิมเป็นประวัติรอบทดสอบก่อนหน้า)
  - `tenant_1.db`, `tenant_3.db`, `tenant_4.db`: `PRAGMA integrity_check` = `ok` แต่ยังอยู่ใน `delete` journal mode จนกว่าจะรัน hardening/deploy รอบใหม่
- **ประเด็นบน Host ที่ยังไม่ปิดจนกว่ารัน `ssh -t` Hardening & Deploy:**
  1. `http://202.29.232.28:4283/api/system/ping` ยังเข้าถึงตรงจากภายนอกแบบ cleartext HTTP (`*:4283`, ไม่มี `ufw`)
  2. `dormitory.service` ยังรันเป็น `User=root` และ unit file เป็นของ `fang:fang`
  3. `dormitory-ocr.service` (`127.0.0.1:5001`) ยังทำงานอยู่บนเครื่องจนกว่า `harden_production_host.sh` จะหยุด/ถอดออก
  4. Swap ถูกใช้ไป `97.8%` (`954 / 975 MiB`, เหลือ `21 MiB`) จากโปรเซส Minecraft Java (`-Xmx4G -Xms4G`, `52.2%` RAM) ที่อยู่ร่วม host
  5. `/opt/dormitory/public/` มีไฟล์ AppleDouble `._*.html` 4 ไฟล์ และ `/home/fang/dorminet_workspace/backups/` มี `*-pre-flex-ui` 25 ชุด (`4.1 GiB`)

## งานที่ดำเนินการในรอบ Audit Remediation (31 ธันวาคม 2569)

- **Backend, Scripts & Repo Hygiene:**
  - แก้ `BE-CRIT-01` ถึง `BE-LOW-05` ครอบคลุม SaaS signup OTP, proxy trust, fail-closed SlipOK (`BE-CRIT-02`), ลบ `ocr-bot` (`BE-CRIT-03`), untrack runtime logs/media (`BE-CRIT-04`), fail-closed `RequestTenantDB`, RBAC (`IsServicesRole` / `IsOperationalRole`), sync timestamp ordering & `publishLineChanges`, local `/line-qr` PNG endpoint, `external_id` ledger actions, non-root `dormitory.service`, และ safe deploy/hardening/monitoring scripts
  - เพิ่ม Go regression tests (`backend-dorm/handlers/remediation_m2_test.go`, `backend-dorm/handlers/remediation_m3_test.go`, `backend-dorm/utils/slip_and_promptpay_test.go`)
- **iOS Application & Test Suites:**
  - แก้ `IOS-CRIT-01` ถึง `IOS-LOW-02` ครอบคลุม isolated guest container, sync checkpoint preservation, shared `InvoiceGenerator`, `ForcePasswordChangeSheet`, `SignupOTPVerificationSheet`, `RoomType.isDeletedLocally`, off-MainActor `RoomMediaPipeline`, strict `MaintenanceWorkflow`, `Localizable.xcstrings`, `DormiNetX.entitlements`, และ deterministic `UITestHarness` (`-UITesting`)
  - ปรับปรุงและเพิ่ม `DormiNetXTests/RemediationTests.swift`, `CoreDataSafetyTests.swift`, และ mocked `DormiNetXUITests` (`LoginUITests`, `BillingUITests`, `MaintenanceUITests`, `TenantLifecycleUITests`)
- **Documentation & Runbook:**
  - อัปเดต `docs/DEVELOPMENT_OPERATIONS_RUNBOOK.md`, `project-tracking/WORK_STATUS.md`, และ `project-tracking/PENDING_WORK.md` ให้ตรงกับสถาปัตยกรรม `cloudflared`, การปลดระวาง OCR, ขั้นตอน `ssh -t` hardening/deploy, dynamic Simulator discovery (`iPhone 17` / `iOS 27.2`), และ baseline `v109`

## หลักฐานและรายการรอตรวจขั้นถัดไป

| ขั้นตอน | สถานะ | รายละเอียด |
| --- | --- | --- |
| Quality Gate 1 (Backend, Scripts, Git Hygiene) | **รอรันยืนยันขั้นสุดท้าย** | `go vet ./...`, `go test -count=1 ./...`, `go test -count=1 -race ./handlers`, `bash -n backend-dorm/scripts/*.sh`, `py_compile`, `git ls-files` |
| Quality Gate 2 (iOS Simulator Build & Tests) | **รอรันยืนยันขั้นสุดท้าย** | `xcodebuild build`, `xcodebuild build-for-testing`, `DormiNetXTests`, และ mocked `DormiNetXUITests` บน `iPhone 17` (`iOS 27.2`) |
| Production Host Hardening & Backend Deploy | **รอผู้ใช้รัน `ssh -t`** | ส่งและรัน `harden_production_host.sh` + ตรวจ `.env` + รัน `deploy_flex_safe_remote.sh` ตาม `docs/DEVELOPMENT_OPERATIONS_RUNBOOK.md` ส่วนที่ 5 |
| Swap / Minecraft Remediation | **รอผู้ใช้ดำเนินการบน Server** | ย้าย Minecraft ออกจาก host, ลด `-Xmx`, หรือเพิ่ม RAM/swap เพื่อลดความเสี่ยง OOM |
| Real-Device Install & Controlled Field UAT | **รอหลัง Deploy** | ติดตั้งลงอุปกรณ์จริงและทดสอบ E2E: Signup OTP, SlipOK fail-closed, `require_password_change`, Financial Ledger, LINE 6-step maintenance, และ two-device sync บนฐาน `v109+` |
