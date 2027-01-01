# รายการงานรอแก้ไข DormiNetX

อัปเดตล่าสุด: 1 มกราคม 2570 (Asia/Bangkok)

สถานะอ้างอิงปัจจุบัน: **ปิดงานแก้ไขบั๊ก Backend/iOS (`F-01`–`F-11`, SwiftData `ZSLIPPATHARRAY`, Auto-billing, Glassmorphic UI, Maintenance save race, LINE delete notify, Branded QR), ผ่าน Quality Gates 100% (`124/124` Go tests, `69/69` iOS Unit tests, `6/6` UI tests), Deploy Production รุ่น `cafbeda` (`User=dorminet`) และติดตั้งบน iPhone `F` เรียบร้อยแล้ว — เหลือเพียง Controlled Field UAT และงานดูแล Server ระยะถัดไป**

## P0 — Controlled Field UAT & Server Operations

| ลำดับ | งาน | สถานะ | เงื่อนไข / รายละเอียด | เกณฑ์ปิดงาน |
| ---: | --- | --- | --- | --- |
| 1 | Controlled Field UAT บน iPhone `F` (`00008030-001C65A134C0A02E`) และ LINE OA จริง | **พร้อมทดสอบบนเครื่องจริง** | แอปติดตั้งทับบน iPhone `F` แล้ว และ server รันรุ่น `cafbeda` (`7be862ff...`) | ทดสอบผ่านครบ: Quick Login, แก้ไขบิล/Refund, บิลอัตโนมัติรวมค่าน้ำ/ไฟ/ส่วนกลาง, แจ้งซ่อมบันทึกครั้งแรก + ลบแจ้ง LINE, Branded PromptPay QR สแกนจ่ายได้จริง, และ Signup OTP |
| 2 | แก้ปัญหา Swap/RAM จาก Minecraft Java (`-Xmx4G`) บน Production Server | **รอผู้ดูแลดำเนินการบน Server** | Java Minecraft กิน RAM ร่วมกับ production host เสี่ยง OOM-kill `server_debian` / `cloudflared` | ย้าย Minecraft ออกนอก host, ลด `-Xmx`, หรือเพิ่ม RAM/swap จนอยู่ในเกณฑ์ปลอดภัย |
| 3 | Rotate และล้างประวัติ Git สำหรับ Secret เดิมที่เคยหลุดใน History | **ค้างติดตามต่อเนื่อง** | `BE-CRIT-04` ได้ untrack runtime logs/media ออกจาก HEAD แล้ว โดยยังไม่ได้ rewrite Git history | ยืนยันการ rotate secret ทุกรายการ (JWT Secret, LINE Token, Resend API Key) และวางแผนล้าง Git history ในช่วง maintenance |
| 4 | Production atomic restore/rollback drill จริง | **ผ่าน `--verify-only`; รอ Drill จริง** | เคยรัน `--verify-only` บน archive ผ่านแล้ว (`verified: true`) | ทำ restore -> health check -> rollback ใน maintenance window เพื่อยืนยันใช้งานได้จริง |

## P1 — งานปรับปรุงเพิ่มเติม (ไม่บล็อกการใช้งาน)

| งาน | สถานะ | เกณฑ์ปิดงาน |
| --- | --- | --- |
| เติม `.env` flags (`TRUST_CLOUDFLARE_PROXY=true`, `PUBLIC_BASE_URL=https://dorminet.studio`) ใน `/opt/dormitory/.env` | **ทางเลือก (Optional)** | เพิ่ม 2 ค่าใน `/opt/dormitory/.env` เพื่อปิดคำเตือนตอน deploy และให้ rate limit แยก IP จริงผ่าน Cloudflare |
| แยกโฟลเดอร์ `PaymentSlips/` และ `CustomBackgrounds/` ตาม `accountID` (`F-07` ส่วนย่อย) | **รอดำเนินการรอบถัดไป** | ป้องกันการชนกันของชื่อไฟล์รูปภาพระหว่างบัญชีบนเครื่องเดียวกัน |
| บังคับ `VerifySlip`/replay check บน legacy REST `POST`/`PUT /api/payments` (`F-11` ส่วนย่อย) | **รอดำเนินการรอบถัดไป** | ป้องกันการส่งสลิปซ้ำผ่าน legacy REST endpoint |

## P2 — หลัง Controlled Pilot

- [x] เพิ่ม `DormiNetX.entitlements` (ปรับเป็น `<dict/>` เพื่อรองรับ Personal Team signing)
- [x] เติมคำแปล `en`/`th` ใน `Localizable.xcstrings`
- [x] VoiceOver, Dynamic Type, contrast, touch target, iPad และ landscape audit
- [x] Performance/memory/thermal soak test plan
- [ ] TestFlight pilot อย่างน้อยหนึ่งรอบบิลเต็มหลังผ่าน Controlled Field UAT (และเปิด `aps-environment` กลับเมื่อใช้ Paid Developer Team)

## ปิดแล้วในรอบนี้ (1 มกราคม 2570)

- [x] **Production Deploy & Host Hardening (`cafbeda`):** Live binary SHA-256 `7be862ffb17c67df1b9fdd28fd8a38f0e9679e746aeece5d33cb34e94ce71e5a`, `dormitory.service` รันเป็น `User=dorminet`, UFW ปิดพอร์ต `4283` ภายนอก, ปลดระวาง `dormitory-ocr.service`
- [x] **Branded PromptPay QR & LINE Maintenance Cancellation:** ฝังโลโก้ DormiNetX ตรงกลาง `/line-qr` (`ErrorCorrectionLevel_H` + `TestBrandedLineQRRemainsScannable`) และแจ้งเตือน LINE `"ยกเลิกรายการ"` โทน Monochrome เมื่อลบงานซ่อม
- [x] **iOS Crash & Bug Fixes:** ซ่อม `ZSLIPPATHARRAY` ใน `AccountScopedStore.sanitizeLegacyPaymentSlipArrays`, แก้ `RoomType.isDeletedLocally` Optional, แก้ `LoginView` 401 failsafe + ล้าง `SavedAccount.token`, รวมค่าน้ำ/ไฟ/ส่วนกลางใน `InvoiceGenerator`, แก้ `MaintenanceTabView` first-save sync race, และปรับ UI `TransfersTabView`/`PricingTabView`/`RoomsTabView`/`RoomListView` ให้เข้าธีม Glassmorphic
- [x] **QA Findings (`F-01`–`F-11`) Core Fixes:** ซิงก์ `amount` หลัง `adjust`, prune งานซ่อมที่ถูกลบออกจาก snapshot, ป้องกันลบ/void บิล `partial` ที่รับเงินแล้ว, สร้าง `external_id` บน `POST /api/users`, อัปเดต `line_links` ตอนย้ายออก, cascade เลขห้อง, และอัปโหลดรูปโปรไฟล์แอดมินขึ้น server
- [x] **Local Workspace & Xcode Relocation:** คัดลอกโปรเจกต์มา `/Users/fang/dorm_project` และย้าย `DerivedData`, `iOS DeviceSupport`, `CoreSimulator/Devices` กลับมาใช้ดิสก์หลักของเครื่อง Mac
