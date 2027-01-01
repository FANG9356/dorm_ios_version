# สถานะการทำงานปัจจุบัน

> สถานะระบบล่าสุด ณ 1 มกราคม 2570: เพิ่มระบบแชท 1-on-1 ระหว่างลูกบ้าน (LINE OA) กับแอดมิน (หน้า "ข้อความตอบกลับ" ใน iOS พร้อมเคลียร์แชทและล้างอัตโนมัติเมื่อย้ายออก), ออกแบบหน้าเว็บ `/services` ใหม่แบบ editorial directory, และสร้าง `DormiNetX.ipa` (Release) — Deploy ขึ้น Production Server (`202.29.232.28`, `/api/messages/clear` active) และติดตั้งบน iPhone `F` เรียบร้อยแล้ว

อัปเดตล่าสุด: 1 มกราคม 2570 (Asia/Bangkok)

## กติกาการตีความสถานะ (ตาม `AGENTS.md`)

- แยก **แก้ไขโค้ดฝั่ง local แล้ว**, **ผ่าน automated tests/build**, **deploy ขึ้น production แล้ว**, และ **ผ่าน Field UAT บนเครื่องจริงแล้ว** ออกจากกันเสมอ
- Workspace หลักบนเครื่องพัฒนาปัจจุบันคือ `/Users/fang/dorm_project` (คงสำเนาเดิมไว้ที่ `/Volumes/FangB/Main/dorm_project`)

## สถานะรวมตามโมดูล (ณ 1 มกราคม 2570)

| งาน / โมดูล | สถานะ | สิ่งที่ทำเสร็จและยืนยันผลแล้ว | สิ่งที่ยังรอเพื่อปิดสมบูรณ์ |
| --- | --- | --- | --- |
| Multi-Tenant Public Signup & Rate Limits (`BE-CRIT-01`) | **Deploy แล้ว (รอ Field UAT)** | เปิด SaaS signup แบบ 2-step email OTP (`POST /api/auth/register/request-otp` -> `POST /api/auth/register`), `auth_rate_limits`, `SIGNUP_INVITE_CODE`, `MAX_TENANTS`, idle-grace eviction; ผ่าน `go test`/`-race` และ deploy ขึ้น production แล้ว | Controlled Field UAT การสมัครหอใหม่พร้อม email OTP |
| Slip Verification & OCR Decommission (`BE-CRIT-02`, `BE-CRIT-03`) | **Deploy + ปิด OCR แล้ว (รอ Field UAT)** | ลบ `backend-dorm/ocr-bot/`, ใช้ SlipOK/EasySlip (`utils/slip_verification.go`) ตัวเดียวแบบ fail-closed; `dormitory-ocr.service` บน server `inactive` แล้ว | Controlled Field UAT ตรวจสลิปจริง |
| Cloudflare Ingress, Proxy Trust & Security Headers (`BE-HIGH-01`, `BE-LOW-04`) | **Deploy + UFW ปิดพอร์ต 4283 แล้ว** | `LISTEN_HOST=127.0.0.1`, security headers, UFW ปิด `202.29.232.28:4283` (`rc=28`), `https://dorminet.studio/api/system/ping` ตอบ `200`, `/api/admins/ping` ตอบ `401` | เพิ่ม `TRUST_CLOUDFLARE_PROXY=true` และ `PUBLIC_BASE_URL=https://dorminet.studio` ใน `/opt/dormitory/.env` (optional) |
| Sync, Financial Ledger & LINE Integration (`F-01`, `F-02`, `F-05`, `F-11`, Branded QR, Cancel Notify) | **ผ่าน Gate + Deploy แล้ว (`cafbeda`)** | ซิงก์ `amount` หลัง `adjust`, prune งานซ่อมที่ถูกลบออกจาก snapshot, ห้ามลบ/void บิล `partial` ที่รับชำระแล้ว, สร้าง `external_id` บน `POST /api/users`, อัปเดต `line_links` ตอนย้ายออก, แจ้งเตือน LINE `"ยกเลิกรายการ"` เมื่อลบงานซ่อม, และฝังโลโก้ DormiNetX ตรงกลาง `/line-qr` (`ErrorCorrectionLevel_H`) | Controlled Field UAT บน LINE OA จริง |
| Deployment & Host Hardening (`BE-HIGH-08`, `BE-HIGH-09`) | **Deploy + Harden เสร็จสมบูรณ์** | `dormitory.service` รันเป็น `User=dorminet`, `active`, live binary SHA-256 `7be862ffb17c67df1b9fdd28fd8a38f0e9679e746aeece5d33cb34e94ce71e5a` (`cafbeda`), SQLite ทั้ง 4 ฐานข้อมูล (`dormitory.db`, `tenant_1/3/4.db`) อยู่ใน `WAL` mode และ `integrity_check = ok` | จัดการแรงกดดัน RAM/Swap จาก Minecraft Java (`-Xmx4G`) บน host เดียวกัน |
| iOS App (`DormiNetX`), SwiftData Migration, UI & Auto-Billing | **ผ่าน Tests + ติดตั้งบน iPhone `F` แล้ว** | ถอด `aps-environment` (Personal Team signing), แก้ `RoomType.isDeletedLocally` Optional, แก้ `LoginView` 401 failsafe + ล้าง `SavedAccount.token`, ซ่อม `ZSLIPPATHARRAY` ใน `AccountScopedStore.sanitizeLegacyPaymentSlipArrays`, รวมค่าน้ำ/ไฟ/ส่วนกลางใน `InvoiceGenerator`, ปรับ UI `TransfersTabView`/`PricingTabView`/`RoomsTabView`/`RoomListView`, แก้ `MaintenanceTabView` first-save sync race, เพิ่มหน้า `MessagesTabView.swift` ("ข้อความตอบกลับ" + เคลียร์แชท), และสร้าง `DormiNetX.ipa` (`Release`, 13 MB); ผ่าน `DormiNetXTests` (`69/69`) | Controlled Field UAT บน iPhone `F` |
| 1-on-1 Resident-Admin Messaging (LINE OA <-> iOS) | **Deploy + ติดตั้งบน iPhone `F` แล้ว** | เพิ่มตาราง `resident_messages` ใน `tenant_db.go`, ปรับ `line_bot.go` (`bot_state = 'contact_admin'` ส่งเข้าแอพทันทีโดยไม่แทรกข้อความและออกจากโหมดเมื่อกดเมนูอื่น), เพิ่ม `/api/messages`, `/api/messages/reply`, `/api/messages/read`, `/api/messages/clear` ใน `api_messages.go`, ล้างแชทอัตโนมัติเมื่อย้ายออก (`api_users.go`, `line_snapshot.go`) และเพิ่มเทส `line_bot_messages_test.go` | Controlled Field UAT บน LINE OA และ iPhone `F` |
| Resident Services Web Directory (`/services`) | **ออกแบบใหม่ + อัปโหลดแล้ว (`4ab0adf`)** | ออกแบบ `backend-dorm/public/services.html` ใหม่แบบคลีน (ตัดการ์ดหนา ป้ายลอยทับรูป และแถบปุ่มซ้ำซ้อน, ใช้เส้นคั่น `1px`, ช่องค้นหา, แถบพื้นที่แบบขีดเส้นใต้, ตัวเลือกหมวดหมู่แบบ select, ลิงก์นำทาง/โทรแบบ inline และตารางเบอร์ฉุกเฉินท้ายหน้า) | Deploy `4ab0adf` ขึ้น Server แล้วตรวจสอบการแสดงผลบนมือถือ |

## สถานะ Production Server ล่าสุด (ยืนยัน 1 มกราคม 2570)

- **Git Commit ล่าสุดบน `origin/main`:** `4ab0adf+` (Production รันไบนารีที่มี `/api/messages/clear` และ `resident_messages` แล้ว)
- **Live Binary:** `/opt/dormitory/server_debian` (`dorminet:dorminet`, `active`)
- **Service & Network State:**
  - `dormitory.service`: `active` (`User=dorminet`), listen เฉพาะ `127.0.0.1:4283`
  - `dormitory-ocr.service`: `inactive` (ปลดระวางแล้ว)
  - Firewall (`ufw`): บล็อกพอร์ต `4283` ภายนอกแล้ว (`rc=28`)
  - Public HTTPS (`https://dorminet.studio`): `/api/system/ping` -> `200`, `/services` -> `200`, `/api/admins/ping` -> `401`

## หลักฐาน Automated Quality Gates ล่าสุด

| ขั้นตอน | สถานะ | หลักฐาน / รายละเอียด |
| --- | --- | --- |
| Backend Quality Gate | **ผ่าน 100%** | `go vet ./...`, `go test -count=1 ./...` (**124/124** across `core`, `handlers`, `utils`), `go test -count=1 -race ./handlers ./core` (**0** data races) |
| iOS Unit & Integration Tests | **ผ่าน 100%** | `DormiNetXTests` บน `iPhone 17` (`iOS 27.2`) — **69/69 PASS** (`0` failures) |
| iOS UI Automation Tests | **ผ่าน 100%** | `DormiNetXUITests` บน `iPhone 17` (`iOS 27.2`) — **6/6 PASS** (`LoginUITests` 3/3, `BillingUITests` 1/1, `MaintenanceUITests` 1/1, `TenantLifecycleUITests` 1/1) |
| Physical Device Install (`iPhone F`) | **ติดตั้งสำเร็จ** | Build, Sign, Install ทับ (ไม่ล้างข้อมูลเดิม) และ Launch บน `00008030-001C65A134C0A02E` สำเร็จ (`exit 0`); รอ Controlled Field UAT |
