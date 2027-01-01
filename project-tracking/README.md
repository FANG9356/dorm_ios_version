# Project Tracking — DormiNetX

อัปเดตล่าสุด: 1 มกราคม 2570 (Asia/Bangkok)

> **Workspace หลักบนเครื่องพัฒนา:** `/Users/fang/dorm_project` (คัดลอกมาจาก `/Volumes/FangB/Main/dorm_project` เมื่อ 1 มกราคม 2570)

โฟลเดอร์นี้คือจุดเริ่มต้นสำหรับผู้ที่จะรับช่วงพัฒนา ใช้ติดตามสถานะปัจจุบัน งานที่กำลังทำ งานถัดไป และหลักฐานที่ต้องมีก่อนเปลี่ยนสถานะ ห้ามถือว่า checkbox ที่ติ๊กแล้วเท่ากับผ่าน production หากยังไม่มีผลทดสอบหรือ UAT ตามเกณฑ์รับงาน

## เริ่มอ่านตามลำดับนี้

1. [ACTIVITY_REPORT.md](ACTIVITY_REPORT.md) — รายงานทุกการดำเนินงานแบบ append-only และกติกาการบันทึก
2. [PROJECT_VISION.md](PROJECT_VISION.md) — เป้าหมายของผู้สร้าง หลักคิดผลิตภัณฑ์ และสิ่งที่ไม่ควรเปลี่ยนโดยไม่คุยกันก่อน
3. [WORK_STATUS.md](WORK_STATUS.md) — ภาพรวมว่าทำอะไรแล้ว กำลังทำอะไร และหลักฐานล่าสุด
4. [PENDING_WORK.md](PENDING_WORK.md) — backlog ตาม P0/P1/P2 พร้อมเกณฑ์ปิดงาน
5. [HANDOFF.md](HANDOFF.md) — โครงสร้างระบบ ไฟล์สำคัญ คำสั่งทดสอบ/ดีพลอย และข้อควรระวัง
6. [DEVELOPMENT_OPERATIONS_RUNBOOK.md](../docs/DEVELOPMENT_OPERATIONS_RUNBOOK.md) — วิธีเข้า server, ตรวจระบบ, deploy backend และ build/install แอปสำหรับ Terminal ใหม่
7. [UI_LINE_AUDIT_CHECKLIST.md](UI_LINE_AUDIT_CHECKLIST.md) — checklist UAT สำหรับ iOS, LIFF และ LINE
8. [TECHNOLOGY_STACK_AND_DECISIONS.md](../docs/TECHNOLOGY_STACK_AND_DECISIONS.md) — รายละเอียดเทคโนโลยี เหตุผลที่เลือกใช้ ตัวอย่างโค้ด และผลลัพธ์หลังนำมาใช้งาน
9. [DormiNetX-Assessment-2026-10-05.md](../project-review/DormiNetX-Assessment-2026-10-05.md) — แบบประเมินความพร้อมล่าสุด

เอกสารสถานะฉบับยาวอยู่ที่ [CURRENT_STATUS_2026-09-16.md](../docs/CURRENT_STATUS_2026-09-16.md) และหลักฐาน hardening/deployment อยู่ที่ [PRODUCTION_HARDENING_2026-09-10.md](../docs/PRODUCTION_HARDENING_2026-09-10.md)

## สถานะย่อ (ณ 1 มกราคม 2570)

| มิติ | สถานะล่าสุด | ความหมาย |
| --- | ---: | --- |
| Code & Remediation | เสร็จแล้ว (`4ab0adf+`) | ปิดงานแก้ไข Phase 1–4, Audit Remediation (`F-01`–`F-11`), SwiftData `ZSLIPPATHARRAY`, Auto-billing, Glassmorphic UI, Maintenance sync race, LINE แจ้งลบงานซ่อม, Branded PromptPay QR, ระบบแชท 1-on-1 (`resident_messages` + `MessagesTabView.swift` + เคลียร์/ล้างอัตโนมัติเมื่อย้ายออก), ออกแบบ `/services` ใหม่ และสร้าง `DormiNetX.ipa` |
| Automated Quality Gates | ผ่าน 100% | `go vet ./...`, `go test -count=1 ./...`, `go test -race ./handlers ./core` (`0` race), `DormiNetXTests` (`69/69 PASS`), `DormiNetXUITests` (`6/6 PASS`) |
| Production Deploy & Hardening | Deploy + Harden แล้ว | `dormitory.service` รันด้วย `User=dorminet` (`active`, มี `/api/messages/clear` และ `resident_messages`), UFW ปิดพอร์ต `4283` ภายนอก, `dormitory-ocr.service` `inactive`, SQLite ทั้ง 4 ฐานข้อมูล `ok`/`WAL` |
| Controlled Field UAT & Follow-ups | พร้อมทดสอบจริง | ติดตั้งบน iPhone `F` (`00008030-001C65A134C0A02E`) เรียบร้อย; รอ Controlled Field UAT และจัดการ Swap/Minecraft บน server |

ระบบ DormiNetX ผ่านการปรับปรุงและตรวจสอบระดับวิศวกรรมครบทั้ง Backend (Go/SQLite), iOS (SwiftUI/SwiftData), และ Production Host Hardening แล้ว ดูรายละเอียดล่าสุดแบบครบถ้วนที่ [WORK_STATUS.md](WORK_STATUS.md) และรายการคงค้างที่ [PENDING_WORK.md](PENDING_WORK.md)

## กติกาการอัปเดต

- ทุกคำขอและทุกการดำเนินงานต้องเพิ่มรายการใหม่ใน `ACTIVITY_REPORT.md` ก่อนส่งมอบผล แม้ไม่มีไฟล์หรือข้อมูลเปลี่ยนแปลง
- Terminal/Agent ทุกตัวต้องอ่าน `AGENTS.md`; งานที่แตะ server/deploy/build/install ต้องอ่าน `docs/DEVELOPMENT_OPERATIONS_RUNBOOK.md` ก่อนลงมือ
- `ACTIVITY_REPORT.md` เป็น append-only ห้ามลบหรือเขียนทับประวัติเดิม
- ใช้สถานะ `รอดำเนินการ`, `กำลังทำ`, `รอตรวจ`, `ติดเงื่อนไข` หรือ `เสร็จแล้ว`
- ทุกงานที่เป็น `เสร็จแล้ว` ต้องระบุผลทดสอบ, รุ่นแอป/backend, commit หรือหลักฐาน UAT อย่างน้อยหนึ่งรายการ
- งาน production ต้องแยก “deploy แล้ว” ออกจาก “UAT จริงผ่านแล้ว” เสมอ
- อย่าลบประวัติงานที่ปิด ให้ย้ายไปหัวข้อ “ปิดแล้วในรอบนี้”
- ห้ามบันทึก token, password, API key หรือข้อมูลลูกบ้านจริงลงเอกสารและ Git
- เมื่อสถานะในหลายเอกสารไม่ตรงกัน ให้ยึด `WORK_STATUS.md` และแบบประเมินวันที่ล่าสุดก่อน แล้วแก้เอกสารเก่าให้ชี้มายังแหล่งล่าสุด
