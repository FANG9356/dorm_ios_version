# สถานะการทำงานปัจจุบัน

> สถานะระบบล่าสุด ณ 1 มกราคม 2570: ผ่าน Automated Quality Gates (Gate 1 & Gate 2) 100%, Push ขึ้น `origin/main` ที่ Commit `48e1690`, ทำ Safe Deploy + Host Hardening บน Production (`202.29.232.28` / `https://dorminet.studio`) เรียบร้อยแล้ว และคัดลอก Workspace หลักมาไว้บนเครื่องหลักที่ `/Users/fang/dorm_project` — **เหลือเพียงขั้นตอน Follow-up ระดับปฏิบัติการ (สลับ `dormitory.service` เป็น `User=dorminet` + เติม `.env` flags, แก้ Xcode signing ลง iPhone `F`, Controlled Field UAT, และจัดการ Swap/Minecraft)**

อัปเดตล่าสุด: 1 มกราคม 2570 (Asia/Bangkok)

## กติกาการตีความสถานะ (ตาม `AGENTS.md`)

- แยก **แก้ไขโค้ดฝั่ง local แล้ว**, **ผ่าน automated tests/build**, **deploy ขึ้น production แล้ว**, และ **ผ่าน Field UAT บนเครื่องจริงแล้ว** ออกจากกันเสมอ
- Workspace หลักบนเครื่องพัฒนาปัจจุบันคือ `/Users/fang/dorm_project` (คงสำเนาเดิมไว้ที่ `/Volumes/FangB/Main/dorm_project`)

## สถานะรวมตามโมดูล (ณ 1 มกราคม 2570)

| งาน / โมดูล | สถานะ | สิ่งที่ทำเสร็จและยืนยันผลแล้ว | สิ่งที่ยังรอเพื่อปิดสมบูรณ์ |
| --- | --- | --- | --- |
| Multi-Tenant Public Signup & Rate Limits (`BE-CRIT-01`) | **ผ่าน Gate + Deploy แล้ว (รอ UAT)** | เปิด SaaS signup แบบ 2-step email OTP (`POST /api/auth/register/request-otp` -> `POST /api/auth/register`) ผ่านตาราง `signup_verifications`, persistent `auth_rate_limits`, optional `SIGNUP_INVITE_CODE`, `MAX_TENANTS` (default `1000`), idle-grace eviction (`MAX_OPEN_TENANT_DBS=64`); ผ่าน `go test`/`-race` และ deploy ขึ้น production แล้ว | Controlled Field UAT การสมัครหอใหม่พร้อม email OTP บน production |
| Slip Verification & OCR Decommission (`BE-CRIT-02`, `BE-CRIT-03`) | **Deploy + ปิด OCR บน Host แล้ว (รอ UAT)** | ลบ `backend-dorm/ocr-bot/` และขั้นตอน OCR ออกจากโค้ด/สคริปต์; ใช้ SlipOK/EasySlip (`utils/slip_verification.go`) ตัวเดียวแบบ fail-closed; รัน `harden_production_host.sh` หยุด/ถอด `dormitory-ocr.service` บน server แล้ว (`inactive`, ปิดพอร์ต `5001`) | Controlled Field UAT ตรวจสลิปจริง (amount/receiver/replay/missing-receiver) |
| Git Tracking & Runtime Media Hygiene (`BE-CRIT-04`) | **เสร็จแล้ว (`48e1690`)** | ยกเลิกการ track `backend-dorm/backend.log`, `backend-dorm/profiles_temp/`, `backend-dorm/uploads/` ด้วย `git rm --cached`, อัปเดต `.gitignore`, ยืนยัน `git ls-files` สะอาด และ push ขึ้น `origin/main` แล้ว | คงวินัยไม่ commit runtime artifacts และวางแผน rotate/ล้าง secret เก่าใน Git history |
| Cloudflare Ingress, Proxy Trust & Security Headers (`BE-HIGH-01`, `BE-LOW-04`) | **Deploy + UFW ปิดพอร์ต 4283 แล้ว** | บังคับ `LISTEN_HOST=127.0.0.1`, เพิ่ม security headers + `CORS_ALLOWED_ORIGINS`, รัน `harden_production_host.sh` เปิด UFW แล้ว — ตรวจยืนยัน `http://202.29.232.28:4283/api/system/ping` ถูกบล็อก/timeout (`rc 28`) ขณะที่ `https://dorminet.studio/api/system/ping` ตอบ `200` | เพิ่ม `TRUST_CLOUDFLARE_PROXY=true` และ `PUBLIC_BASE_URL=https://dorminet.studio` ใน `/opt/dormitory/.env` ตามคำเตือนจาก deploy script |
| Tenant DB Fail-Closed, RBAC, Sync & Audit Ledger (`BE-HIGH-02`..`10`, `BE-MED-01`..`10`, `BE-LOW-01`..`05`) | **ผ่าน Gate + Deploy แล้ว (รอ UAT)** | `RequestTenantDB` fail-closed (403), แยก `IsServicesRole` vs `IsOperationalRole`, UTC `last_updated` + `publishLineChanges` + `EnqueueMaintenanceStatusNotification`, profile media ใน `/uploads/` + `media_objects`, local `/line-qr` HMAC PNG, `external_id` บน `/api/payments/{void,refund,adjust}`, และ regression tests ผ่านทั้งหมด | Controlled Field UAT หลัง deploy |
| Deployment, Hardening & Ops Scripts (`BE-HIGH-08`, `BE-HIGH-09`) | **Deploy + Harden แล้ว (รอสลับ `User=dorminet`)** | รัน `deploy_flex_safe_remote.sh` และ `sudo bash harden_production_host.sh` บน `202.29.232.28` สำเร็จ; unit `/etc/systemd/system/dormitory.service` เป็น `root:root 644`; SQLite ทั้ง 4 ไฟล์เป็น `WAL` mode และ `integrity_check = ok` | รัน `deploy_flex_safe_remote.sh` ซ้ำอีกครั้งเพื่อให้ `dormitory.service` สลับจาก `User=root` เป็น `User=dorminet` (เนื่องจากรอบแรก deploy ก่อน harden สร้าง user `dorminet`) |
| iOS App (`DormiNetX`), `DormiNetXTests` & Mocked `DormiNetXUITests` (`IOS-CRIT-01`..`IOS-LOW-02`) | **ผ่าน Gate 2 บน Simulator 100% (รอ Device Signing + UAT)** | แก้ทุกประเด็น `IOS-CRIT-01`..`IOS-LOW-02`, เพิ่ม `ForcePasswordChangeSheet`, `SignupOTPVerificationSheet`, `DormiNetX.entitlements`, `UITestHarness` (`-UITesting`), แก้ keyboard dismissal ใน `LoginUITests.swift`; ผ่าน `xcodebuild build` (0 warnings), `DormiNetXTests` (**65/65 PASS**), และ `DormiNetXUITests` (**6/6 PASS**) | แก้สิทธิ์ Provisioning Profile (`com.dorminet.DormiNetX`) ใน Xcode Accounts บนเครื่อง Mac เพื่อ build/install ลง iPhone `F` และทำ Field UAT |

## สถานะ Production Server ล่าสุด (ยืนยันหลัง Deploy & Hardening วันที่ 1 มกราคม 2570)

- **Git Commit ที่ Deploy:** `48e1690` (`origin/main`)
- **Live Binary:** `/opt/dormitory/server_debian` SHA-256 `544e8122cd0bc1d7073d19941f74f10e038a20d54c9d7c1ebf28174ec6e81397`
- **Latest Backup:** `/home/fang/dorminet_workspace/backups/20261231-213801-pre-flex-ui`
- **Service & Network State:**
  - `dormitory.service`: `active (running)` (PID `112784`), listen เฉพาะ `127.0.0.1:4283`, unit file `root:root 644`
  - `dormitory-ocr.service`: `inactive` (ปลดระวางแล้ว, ปิดพอร์ต `5001`)
  - Firewall (`ufw`): เปิดใช้งานแล้ว; `http://202.29.232.28:4283/api/system/ping` ถูกบล็อก (`rc 28`)
  - Public HTTPS (`https://dorminet.studio`): `/api/system/ping` -> `200`, `/services` -> `200`, `/api/admins/ping` -> `401`
- **Database Integrity & Journal Mode:**
  - `dormitory.db`: `PRAGMA integrity_check = ok`, `journal_mode = wal`
  - `tenant_1.db`, `tenant_3.db`, `tenant_4.db`: `PRAGMA integrity_check = ok`, `journal_mode = wal`
- **ประเด็น Follow-up บน Host:**
  1. รัน `deploy_flex_safe_remote.sh` ซ้ำอีกครั้งเพื่อสลับ `dormitory.service` จาก `User=root` เป็น `User=dorminet` และเพิ่ม `TRUST_CLOUDFLARE_PROXY=true` + `PUBLIC_BASE_URL=https://dorminet.studio` ใน `/opt/dormitory/.env`
  2. จัดการแรงกดดัน RAM/Swap จากโปรเซส Minecraft Java (`-Xmx4G`) ที่รันร่วม host

## หลักฐาน Automated Quality Gates & สถานะขั้นถัดไป

| ขั้นตอน | สถานะ | หลักฐาน / รายละเอียด |
| --- | --- | --- |
| Quality Gate 1 (Backend, Scripts, Git Hygiene) | **ผ่าน 100%** | `go vet ./...`, `go test -count=1 ./...`, `go test -count=1 -race ./handlers ./core` (0 race), `bash -n backend-dorm/scripts/*.sh`, `git ls-files` clean -> Commit `48e1690` |
| Quality Gate 2 (iOS Simulator Build & Tests) | **ผ่าน 100%** | `xcodebuild build` (0 errors, 0 warnings), `build-for-testing` (0 errors, 0 warnings), `DormiNetXTests` (**65/65 PASS**), `DormiNetXUITests` (**6/6 PASS**) บน Simulator `iOS 27.2` |
| Production Host Hardening & Backend Deploy | **Deploy + Harden แล้ว** | SHA-256 `544e8122...`, UFW active, OCR decommissioned, 4 SQLite DBs `ok`/`wal`; เหลือ optional follow-up สลับ `User=dorminet` และเพิ่ม `.env` flags |
| Local Workspace Relocation | **เสร็จแล้ว** | คัดลอกจาก `/Volumes/FangB/Main/dorm_project` มาที่ `/Users/fang/dorm_project` (`473 MB`, Commit `48e1690`, พื้นที่ว่างดิสก์หลัก `59 GB`) |
| Real-Device Install & Controlled Field UAT | **รอดำเนินการ** | แก้ Xcode signing บน iPhone `F` (`com.dorminet.DormiNetX`), ติดตั้งทับโดยไม่ล้าง app data, และทำ Field UAT: Signup OTP, SlipOK fail-closed, `require_password_change`, Financial Ledger, LINE 6-step maintenance, และ two-device sync |
