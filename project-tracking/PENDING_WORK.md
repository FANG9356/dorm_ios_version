# รายการงานรอแก้ไข DormiNetX

อัปเดตล่าสุด: 31 ธันวาคม 2569 (Asia/Bangkok)

สถานะอ้างอิงปัจจุบัน: **แก้ไขประเด็นระดับ Audit Remediation (`backend_audit.md`, `ios_audit.md`) ในโค้ดและสคริปต์ฝั่ง Local แล้ว — รอผล Automated Verification Gates (Gate 1 & Gate 2), การรัน `sudo` Host Hardening & Backend Deploy ผ่าน `ssh -t`, การแก้ปัญหา Swap/Minecraft, และการทำ Controlled Field UAT**

## สรุประดับสถานะ (แยก Local Code vs Production)

- **ฝั่ง Local Code & Scripts (31 ธ.ค. 2569):** ปิดงานแก้โค้ด, สคริปต์ deploy/hardening, service unit, Git tracking hygiene, และชุดทดสอบแล้ว (รอ Gate 1 & Gate 2 ยืนยันผลรวมครั้งสุดท้ายก่อนบันทึก `ACTIVITY_REPORT.md`)
- **ฝั่ง Production Host (`202.29.232.28`, ข้อมูลจากการตรวจ Read-Only `2026-12-31T05:55:05Z`):** ยังรัน binary รุ่น `2026-11-24` (`fd963afeb973d597b43696c4666e8638771b254ff33f116e1d594c377c54a39a`) ที่ snapshot baseline `v109` (`2026-12-08T14:00:00Z`) ผ่าน `cloudflared` -> `127.0.0.1:4283` และยังรอผู้ดูแลระบบรันคำสั่ง `ssh -t` เพื่อทำ hardening และ deploy รุ่นใหม่

## P0 — รอ Gate Verification, `ssh -t` Host Hardening / Deploy, และ Controlled Field UAT

| ลำดับ | งาน | สถานะ | เงื่อนไข / รายละเอียด | เกณฑ์ปิดงาน |
| ---: | --- | --- | --- | --- |
| 1 | ปิดช่องโหว่ Origin Port `4283` (`202.29.232.28:4283`) และบังคับ Proxy Trust (`BE-HIGH-01`, `prod_audit`) | **แก้โค้ด/สคริปต์แล้ว; รอ `ssh -t` + Deploy** | โค้ดตั้ง `LISTEN_HOST=127.0.0.1` และบังคับ `TRUST_CLOUDFLARE_PROXY=true`; `harden_production_host.sh` เปิด `ufw` (`deny 4283/tcp`) | รัน `harden_production_host.sh` + ตรวจ `.env` + deploy แล้ว `http://202.29.232.28:4283/api/system/ping` ถูกบล็อกจากภายนอก ขณะที่ `https://dorminet.studio/api/system/ping` ตอบ `200` |
| 2 | ย้าย `dormitory.service` ออกจาก `User=root` และตั้งสิทธิ์ unit/`.env` (`BE-HIGH-09`) | **แก้ unit/สคริปต์แล้ว; รอ `ssh -t`** | `backend-dorm/dormitory.service` ใช้ `User=dorminet`, `Group=dorminet`, systemd sandboxing; unit ต้องเป็น `root:root 0644` และ `.env` `0600 dorminet:dorminet` | `harden_production_host.sh` สำเร็จบน host และ `systemctl show dormitory.service -p User` เป็น `dorminet` |
| 3 | ปลดระวาง `dormitory-ocr.service` และ `/opt/dormitory/ocr-bot` (`BE-CRIT-03`, `BE-CRIT-02`) | **ลบจากโค้ด/สคริปต์แล้ว; รอ `ssh -t` บน Host + UAT SlipOK** | ลบ `backend-dorm/ocr-bot/` และขั้นตอนติดตั้ง OCR แล้ว; `utils/slip_verification.go` (SlipOK/EasySlip) เป็นตัวตรวจอัตโนมัติเดียวและ fail-closed เมื่อไม่ตั้งค่าผู้รับ | `harden_production_host.sh` หยุด/ถอด `dormitory-ocr.service` บน server และผ่าน controlled UAT ตรวจสลิป (amount/receiver/replay/missing-receiver) |
| 4 | แก้ปัญหา Swap `97.8%` (`21 MiB` free) และแรงกดดัน RAM จาก Minecraft Java (`-Xmx4G`) | **รอผู้ดูแลดำเนินการบน Server** | `prod_audit.md` พบ Java Minecraft กิน `52.2%` RAM (`4.08 GiB` RSS) เสี่ยง OOM-kill `server_debian` / `cloudflared` | ย้าย Minecraft ออกนอก host, ลด `-Xmx`, หรือเพิ่ม RAM/swap จน swap/available RAM อยู่ในเกณฑ์ปลอดภัย |
| 5 | Safe Deploy โค้ด Backend ฉบับ Audit Remediation (31 ธ.ค. 2569) ขึ้น Production | **รอ Gate 1 + `ssh -t` Deploy** | รวม `BE-CRIT-01..04`, `BE-HIGH-01..10`, `BE-MED-01..10`, `BE-LOW-01..05` และ `deploy_flex_safe_remote.sh` | Gate 1 ผ่าน 100%, รัน `deploy_flex_safe_remote.sh` สำเร็จ, บันทึก `NEW_SHA`/`BACKUP_DIR`, และ `dormitory.db` + `tenant_*.db` ผ่าน `integrity_check` + WAL mode |
| 6 | เก็บกวาด AppleDouble `._*`, Backup เกินโควตา (`25` -> `10`), `tenant_*.db` WAL, และ `media_objects` | **ใส่ในสคริปต์แล้ว; รอ `ssh -t`** | `harden_production_host.sh` และ `deploy_flex_safe_remote.sh` ลบ `._*` ใน `public/`, prune `*-pre-flex-ui` เกิน 10 ชุด, แปลง `tenant_*.db` เป็น `WAL`, และนับเทียบ `media_objects` กับ `uploads/` | หลังรัน `harden_production_host.sh` ไม่มี `._*` ใน `public/`, `tenant_*.db` เป็น `wal`, และ `backups/` ไม่เกิน retention |
| 7 | Controlled Field UAT หลัง Deploy (Multi-Tenant Signup OTP, Ledger `external_id`, Sync v109+, LINE 6-Step) | **รอหลัง Deploy + Device Install** | โค้ดฝั่ง backend/iOS แก้แล้ว; แต่ยังไม่มีหลักฐาน UAT หลังแพตช์วันที่ 31 ธ.ค. 2569 บนเครื่องจริง | ทดสอบบน production/device จริงผ่านครบ: Public Signup OTP, `require_password_change`, `Void`/`Refund`/`Adjust`, LINE maintenance, และ two-device sync บนฐาน `v109+` |
| 8 | Rotate และล้างประวัติ Git สำหรับ Secret เดิมที่เคยหลุดใน History | **ค้างติดตามต่อเนื่อง** | `BE-CRIT-04` ได้ untrack runtime logs/media (`backend.log`, `profiles_temp/`, `uploads/`) และ `.exp` ออกจาก HEAD แล้ว โดยยังไม่ได้ rewrite Git history | ยืนยันการ rotate secret ทุกรายการและวางแผนล้าง Git history ในช่วง maintenance ที่เจ้าของระบบอนุมัติ |
| 9 | Production atomic restore/rollback drill จริง | **ผ่าน `--verify-only`; รอ Drill จริง** | เคยรัน `--verify-only` บน archive ผ่านแล้ว (`verified: true`) | ทำ restore -> health check -> rollback ใน maintenance window เพื่อยืนยันใช้งานได้จริง |

## P1 — งานคุณภาพและการทดสอบก่อน Rollout กว้าง

| งาน | สถานะ | เกณฑ์ปิดงาน |
| --- | --- | --- |
| Quality Gate 1: Backend Static Vet, Unit/Integration, Race, Shell Check, Git Hygiene | **รอรันยืนยันขั้นสุดท้าย** | `go vet ./...`, `go test -count=1 ./...`, `go test -count=1 -race ./handlers`, `bash -n backend-dorm/scripts/*.sh`, และ `git ls-files` ออกผล exit `0` / empty |
| Quality Gate 2: iOS Build, `DormiNetXTests`, และ Mocked `DormiNetXUITests` (`iPhone 17` / `iOS 27.2`) | **รอรันยืนยันขั้นสุดท้าย** | `xcodebuild build` (0 warnings), `build-for-testing` (0 warnings), `DormiNetXTests` (รวม `CoreDataSafetyTests` 20/20, `CredentialStoreTests`, `RemediationTests`), และ mocked `DormiNetXUITests` ผ่าน 100% |
| ทดสอบ Real-Device Build/Install และ UI/Sync Field Check | **รอหลัง Gate 2 & Deploy** | Build/sign/install ทับบน iPhone `F` โดยไม่ล้างข้อมูล และตรวจ smoke test flow หลักเทียบกับ server หลัง deploy |
| ตรวจซ้ำ `media_objects` vs `/opt/dormitory/uploads` (`2` ไฟล์ค้างจาก `prod_audit.md`) | **รอหลัง `harden_production_host.sh`** | ตรวจสอบและ reconcile รายการไฟล์ที่ตกค้างใน `uploads/` หลังเปิดใช้งานโค้ด `RecordMediaOwner` ชุดใหม่ |

## P2 — หลัง Controlled Pilot

- [x] เพิ่ม `DormiNetX.entitlements` (`aps-environment`) และเชื่อมใน `project.pbxproj` (`IOS-MED-02`)
- [x] เติมคำแปล `en`/`th` ใน `Localizable.xcstrings` ครบ 29+ คีย์ที่ตกหล่น รวมถึงคีย์หน้า Signup OTP (`IOS-HIGH-05`)
- [x] VoiceOver, Dynamic Type, contrast, touch target, iPad และ landscape audit (จัดทำเอกสาร audit แล้ว)
- [x] Performance/memory/thermal soak test plan สำหรับรูปใหญ่ วิดีโอ ใบเสร็จ และ snapshot ขนาดใหญ่
- [ ] TestFlight pilot อย่างน้อยหนึ่งรอบบิลเต็มหลังปิด P0/P1 และ Host Hardening

## ปิดแล้วระดับโค้ดและสคริปต์ฝั่ง Local (รอบ 31 ธันวาคม 2569)

- [x] `BE-CRIT-01`: Multi-tenant public signup 2-step email OTP (`signup_verifications`), DB-backed `auth_rate_limits`, `SIGNUP_INVITE_CODE`, `MAX_TENANTS`, และ idle-grace eviction ใน `tenant_db.go`
- [x] `BE-CRIT-02`: Fail-closed receiver verification ใน `utils/slip_verification.go` เมื่อยังไม่ได้ตั้งค่าบัญชีรับโอนของหอพัก
- [x] `BE-CRIT-03`: ถอด `backend-dorm/ocr-bot/` และขั้นตอนติดตั้ง/ตรวจ `dormitory-ocr.service` ออกจากโค้ด, `deploy_flex_safe_remote.sh`, diagram generator, และ runbook
- [x] `BE-CRIT-04`: `git rm --cached` บน `backend-dorm/backend.log`, `backend-dorm/profiles_temp/`, `backend-dorm/uploads/` พร้อมเพิ่ม ignore rules ใน `.gitignore` โดยไม่ rewrite Git history
- [x] `BE-HIGH-01`..`BE-HIGH-10`: แก้ `requestClientIP` ให้ต้องมี `TRUST_CLOUDFLARE_PROXY=true`, `RequestTenantDB` fail-closed, แยก RBAC `IsServicesRole` vs `IsOperationalRole`, เติม UTC `last_updated` + `publishLineChanges` + `EnqueueMaintenanceStatusNotification`, ย้าย profile media ไป `/uploads/` + `media_objects`, แปลง timestamp comparison ใน `line_snapshot.go`, ปรับ `deploy_flex_safe_remote.sh` + `dormitory.service` (`dorminet`), และบังคับ `financial_audits` / `/void` `/refund` `/adjust`
- [x] `BE-MED-01`..`BE-MED-10` & `BE-LOW-01`..`BE-LOW-05`: แก้ลำดับ step งานซ่อม (`5/6`), แก้ Flex สลิปไม่ผ่านให้เป็น pending verification (ไม่ใช่ RECEIPT), กรอง active resident ตอนออกใบเสร็จ, ห้าม empty `external_id` ใน snapshot push, ล้าง tenant state ใน `/api/system/reset` + 405 method check, สร้าง PromptPay QR PNG ภายในเครื่องเสิร์ฟผ่าน `/line-qr` ที่ลงนาม HMAC, externalize LIFF/Wi-Fi/contact config, เพิ่ม graceful shutdown + `ParseMultipartForm` + `RecordMediaOwner` ทุก upload path, ปรับ `reset_test_env.sh` + `monitor_health.sh` (ไร้ emoji), และเพิ่ม Go regression tests
- [x] `IOS-CRIT-01`..`IOS-CRIT-04`, `IOS-HIGH-01`..`IOS-HIGH-06`, `IOS-MED-01`..`IOS-MED-07`, `IOS-LOW-01`..`IOS-LOW-02`: แก้ guest container isolation, รักษา `checkpoint.pending` หลัง legacy migration, เพิ่ม `InvoiceGenerator` + เลื่อนการออกบิลหลัง sync, เพิ่ม `ForcePasswordChangeSheet` + `SignupOTPVerificationSheet`, เพิ่ม `RoomType.isDeletedLocally`, ย้าย `RoomMediaPipeline` ออกจาก `@MainActor` + ใช้ `fetchTenantMedia`, แก้ `MaintenanceWorkflow.canTransition`, รองรับ `external_id` ใน ledger actions, เพิ่ม `UITestHarness` (`-UITesting`/`-UITestAuthenticated`), `RemediationTests`, และปรับปรุง `DormiNetXUITests`
- [x] เพิ่มสคริปต์ `backend-dorm/scripts/harden_production_host.sh` และอัปเดตเอกสาร `docs/DEVELOPMENT_OPERATIONS_RUNBOOK.md`, `project-tracking/WORK_STATUS.md`, `project-tracking/PENDING_WORK.md`
