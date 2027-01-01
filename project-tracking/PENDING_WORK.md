# รายการงานรอแก้ไข DormiNetX

อัปเดตล่าสุด: 1 มกราคม 2570 (Asia/Bangkok)

สถานะอ้างอิงปัจจุบัน: **ปิดงาน Audit Remediation ฝั่งโค้ด, ผ่าน Quality Gate 1 & Gate 2 100%, Push ขึ้น `origin/main` (`48e1690`), Deploy + Host Hardening บน Production (`544e8122...`) และคัดลอก Workspace มาที่ `/Users/fang/dorm_project` เรียบร้อยแล้ว — เหลืองาน Follow-up บน Production Host, การ Sign แอปลง iPhone จริง และ Controlled Field UAT**

## สรุประดับสถานะ (แยก Local Code vs Production)

- **ฝั่ง Local Code & Automated Tests (Commit `48e1690`):** ผ่านครบ 100% (`go vet`, `go test`, `-race` 0 race, `xcodebuild build` 0 warnings, `DormiNetXTests` 65/65 PASS, `DormiNetXUITests` 6/6 PASS)
- **ฝั่ง Production Host (`202.29.232.28` / `https://dorminet.studio`):** รัน binary รุ่น `48e1690` (SHA-256 `544e8122cd0bc1d7073d19941f74f10e038a20d54c9d7c1ebf28174ec6e81397`), UFW ปิดพอร์ต `4283` จากภายนอกแล้ว, `dormitory-ocr.service` ปลดระวางแล้ว, และ SQLite ทั้ง 4 ฐานข้อมูล (`dormitory.db`, `tenant_1/3/4.db`) ผ่าน `integrity_check = ok` + `WAL` mode

## P0 — งาน Follow-up บน Production & Controlled Field UAT

| ลำดับ | งาน | สถานะ | เงื่อนไข / รายละเอียด | เกณฑ์ปิดงาน |
| ---: | --- | --- | --- | --- |
| 1 | สลับ `dormitory.service` เป็น `User=dorminet` และเติม `.env` flags (`TRUST_CLOUDFLARE_PROXY=true`, `PUBLIC_BASE_URL=https://dorminet.studio`) | **รอรันซ้ำ `ssh -t`** | รอบ deploy แรกรันก่อน `harden_production_host.sh` สร้าง user `dorminet` ทำให้ service ยังรันด้วย `User=root` และ deploy script แจ้งเตือนว่ายังขาด 2 env vars ใน `/opt/dormitory/.env` | เพิ่ม 2 ค่าใน `/opt/dormitory/.env`, รัน `deploy_flex_safe_remote.sh` ซ้ำ, และยืนยัน `systemctl show dormitory.service -p User` เป็น `dorminet` |
| 2 | แก้ปัญหา Swap `97.8%` และแรงกดดัน RAM จาก Minecraft Java (`-Xmx4G`) บน Server | **รอผู้ดูแลดำเนินการบน Server** | Java Minecraft กิน RAM ร่วมกับ production host เสี่ยง OOM-kill `server_debian` / `cloudflared` | ย้าย Minecraft ออกนอก host, ลด `-Xmx`, หรือเพิ่ม RAM/swap จนอยู่ในเกณฑ์ปลอดภัย |
| 3 | Real-Device Signing/Install ลง iPhone `F` และ Controlled Field UAT | **รอหลังแก้ Xcode Signing** | Xcode แจ้งไม่สามารถสร้าง iOS App Development provisioning profile สำหรับ `com.dorminet.DormiNetX` บนเครื่อง `F` (`00008030-001C65A134C0A02E`) | Signing ผ่านใน Xcode Accounts, ติดตั้งทับโดยไม่ล้างข้อมูล, และผ่าน Field UAT: Public Signup OTP, SlipOK fail-closed, `require_password_change`, `Void`/`Refund`/`Adjust`, LINE 6-step maintenance, และ two-device sync |
| 4 | Rotate และล้างประวัติ Git สำหรับ Secret เดิมที่เคยหลุดใน History | **ค้างติดตามต่อเนื่อง** | `BE-CRIT-04` ได้ untrack runtime logs/media ออกจาก HEAD แล้ว โดยยังไม่ได้ rewrite Git history | ยืนยันการ rotate secret ทุกรายการ (JWT Secret, LINE Token, Resend API Key) และวางแผนล้าง Git history ในช่วง maintenance |
| 5 | Production atomic restore/rollback drill จริง | **ผ่าน `--verify-only`; รอ Drill จริง** | เคยรัน `--verify-only` บน archive ผ่านแล้ว (`verified: true`) | ทำ restore -> health check -> rollback ใน maintenance window เพื่อยืนยันใช้งานได้จริง |

## P1 — งานตรวจสอบเพิ่มเติมหลัง Rollout

| งาน | สถานะ | เกณฑ์ปิดงาน |
| --- | --- | --- |
| ตรวจซ้ำ `media_objects` vs `/opt/dormitory/uploads` บน server | **รอตรวจสอบ** | Reconcile ไฟล์ที่ตกค้างใน `uploads/` เทียบกับตาราง `media_objects` หลังใช้งานโค้ด `RecordMediaOwner` ชุดใหม่ |
| ล้าง Xcode DerivedData / local `backend-dorm/uploads/` เมื่อต้องการคืนพื้นที่เครื่อง Mac | **ทางเลือก (Optional)** | `DerivedData` (`182 MB`) และ untracked `backend-dorm/uploads/` (`27 MB`) ลบได้อย่างปลอดภัยหากต้องการประหยัดพื้นที่ |

## P2 — หลัง Controlled Pilot

- [x] เพิ่ม `DormiNetX.entitlements` (`aps-environment`) และเชื่อมใน `project.pbxproj` (`IOS-MED-02`)
- [x] เติมคำแปล `en`/`th` ใน `Localizable.xcstrings` ครบ 29+ คีย์ รวมถึงหน้า Signup OTP (`IOS-HIGH-05`)
- [x] VoiceOver, Dynamic Type, contrast, touch target, iPad และ landscape audit (จัดทำเอกสาร audit แล้ว)
- [x] Performance/memory/thermal soak test plan สำหรับรูปใหญ่ วิดีโอ ใบเสร็จ และ snapshot ขนาดใหญ่
- [ ] TestFlight pilot อย่างน้อยหนึ่งรอบบิลเต็มหลังปิด P0 และ Controlled Field UAT

## ปิดแล้วในรอบนี้ (31 ธันวาคม 2569 — 1 มกราคม 2570)

- [x] **Quality Gate 1 ผ่าน 100%:** `go vet ./...`, `go test -count=1 ./...`, `go test -count=1 -race ./handlers ./core` (0 race), `bash -n backend-dorm/scripts/*.sh`, และ `git ls-files` clean
- [x] **Quality Gate 2 ผ่าน 100%:** `xcodebuild build` (0 warnings), `build-for-testing` (0 warnings), `DormiNetXTests` (**65/65 PASS**), และ `DormiNetXUITests` (**6/6 PASS** หลังแก้ keyboard dismissal ใน `LoginUITests.swift`)
- [x] **Git Commit & Push:** Commit `48e1690` pushed ไปยัง `origin/main`
- [x] **Production Safe Deploy (`deploy_flex_safe_remote.sh`):** Live binary SHA-256 `544e8122cd0bc1d7073d19941f74f10e038a20d54c9d7c1ebf28174ec6e81397`, backup ที่ `/home/fang/dorminet_workspace/backups/20261231-213801-pre-flex-ui`, `dormitory.service` active บน `127.0.0.1:4283`, และ SQLite ทั้ง 4 ไฟล์ (`dormitory.db`, `tenant_1.db`, `tenant_3.db`, `tenant_4.db`) ผ่าน `integrity_check = ok` + `WAL` mode
- [x] **Production Host Hardening (`harden_production_host.sh`):** เปิด UFW ปิดพอร์ต `4283` จากภายนอก (`http://202.29.232.28:4283` timeout `rc 28`), หยุด/ปลดระวาง `dormitory-ocr.service` (ปิดพอร์ต `5001`), ตั้งสิทธิ์ unit file `root:root 644`, และเก็บกวาด AppleDouble/WAL/retention
- [x] **Local Workspace Relocation:** คัดลอกโปรเจกต์จาก `/Volumes/FangB/Main/dorm_project` มาไว้บนดิสก์หลักที่ `/Users/fang/dorm_project` และอัปเดต path ในเอกสารหลักทั้งหมด
- [x] **Code Remediation (`BE-CRIT-01..LOW-05`, `IOS-CRIT-01..LOW-02`):** Multi-tenant 2-step email OTP signup, fail-closed SlipOK, ลบ `ocr-bot`, untrack runtime logs/media, `RequestTenantDB` fail-closed, RBAC separation, sync timestamp & `publishLineChanges`, local HMAC `/line-qr`, `external_id` financial ledger, isolated guest container, `InvoiceGenerator`, `ForcePasswordChangeSheet`, `SignupOTPVerificationSheet`, off-MainActor `RoomMediaPipeline`, และ deterministic `UITestHarness`
