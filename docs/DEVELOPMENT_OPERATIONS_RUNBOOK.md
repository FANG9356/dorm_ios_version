# คู่มือเข้า Server, รัน Backend และ Build แอป DormiNetX

อัปเดตล่าสุด: 31 ธันวาคม 2569 (Asia/Bangkok)

เอกสารนี้เป็น runbook สำหรับ Terminal/Agent ตัวใหม่ให้ทำงานต่อได้โดยไม่ต้องเดาเส้นทาง ระบบนี้มี production data จริง ทุกขั้นที่เปลี่ยน server, database หรือแอปบนอุปกรณ์ต้องบันทึกใน `project-tracking/ACTIVITY_REPORT.md`

## 1. ค่าระบบที่ใช้งานอยู่

| รายการ | ค่า |
| --- | --- |
| Workspace บนเครื่องพัฒนา | `/Volumes/FangB/Main/dorm_project` (symlink ที่ `/Volumes/FangB/dorm_project`) |
| Git branch หลัก | `main` |
| Git remote | `git@github.com:FANG9356/dorm_ios_version.git` |
| Production API | `https://dorminet.studio` |
| Public ingress | Cloudflare Tunnel (`cloudflared.service`) -> `http://127.0.0.1:4283` (ไม่ได้ใช้ `nginx`) |
| Health endpoint | `https://dorminet.studio/api/system/ping` |
| Production SSH host/IP | `202.29.232.28` |
| SSH port | `22` |
| SSH user | `fang` |
| SSH/sudo credential | ใช้ SSH Key (`id_ed25519`) สำหรับ login แบบ passwordless; รหัสผ่าน `sudo` ให้ผู้ใช้พิมพ์โต้ตอบผ่าน `ssh -t` เท่านั้น (ห้ามฝังในสคริปต์หรือเอกสาร) |
| systemd service | `dormitory.service` (เป้าหมายหลัง hardening: `User=dorminet`, `Group=dorminet`, unit file `/etc/systemd/system/dormitory.service` `root:root` `0644`) |
| OCR service (`BE-CRIT-03`) | **ปลดระวางแล้ว (Decommissioned)** — ลบ `backend-dorm/ocr-bot/` และขั้นตอนติดตั้ง OCR ออกจากโค้ด/สคริปต์แล้ว; ใช้ SlipOK/EasySlip (`backend-dorm/utils/slip_verification.go`) เป็นตัวตรวจสลิปอัตโนมัติเพียงตัวเดียวแบบ fail-closed เมื่อยังไม่ได้ตั้งค่าบัญชีผู้รับ |
| Backend working directory | `/opt/dormitory` |
| Production binary | `/opt/dormitory/server_debian` |
| Environment file | `/opt/dormitory/.env` (`0600`, เป้าหมาย owner `dorminet:dorminet`) |
| Master database | `/opt/dormitory/dormitory.db` (WAL mode) |
| Tenant databases | `/opt/dormitory/dorm_data/tenant_*.db` (บังคับ `PRAGMA journal_mode=WAL;` เมื่อเปิดใช้งานและใน hardening script) |
| Local backend listen address | `LISTEN_HOST=127.0.0.1`, `PORT=4283` บน server (default ในโค้ด/สคริปต์คือ `4282` หากไม่กำหนด `PORT` ใน `.env`) |
| Required proxy/domain env flags | `TRUST_CLOUDFLARE_PROXY=true`, `PUBLIC_BASE_URL=https://dorminet.studio`, `CORS_ALLOWED_ORIGINS=https://dorminet.studio,https://liff.line.me` |
| iOS project | `DormAppSwift_Sources/DormiNetX/DormiNetX.xcodeproj` |
| Xcode scheme | `DormiNetX` |
| App bundle ID | `com.dorminet.DormiNetX` |

### คำเตือนเรื่องรหัสผ่านและความลับ

- ห้ามบันทึก, แสดงผล (`cat`/`grep` ค่า secret), หรือ commit รหัสผ่าน, JWT secret, API key, `.env` หรือข้อมูลลูกบ้าน (PII) ลงในเอกสาร, chat, log หรือ Git
- ห้ามเดา, ขอเก็บ, หรือฝังรหัสผ่าน `sudo` ในสคริปต์อัตโนมัติ; คำสั่งที่ต้องใช้ `sudo` บน production ให้รันแบบโต้ตอบผ่าน `ssh -t` โดยเจ้าของระบบเท่านั้น

## 2. เริ่มงานจาก Terminal ใหม่

```bash
cd /Volumes/FangB/Main/dorm_project
git branch --show-current
git status --short
curl --fail --silent --show-error https://dorminet.studio/api/system/ping
```

ผลที่คาดหวัง:

- branch ปกติคือ `main`
- `git status` อาจมีงานค้างของผู้อื่น ห้าม `git reset` / `git checkout --` / ลบโดยพลการ
- health endpoint ควรตอบ JSON ที่มีสถานะ `online`
- อย่าคัดลอก “SHA ล่าสุด” จากเอกสารเก่า เพราะ Terminal อื่นอาจ deploy ระหว่างทำงาน ให้ตรวจ `sha256sum /opt/dormitory/server_debian` และ backup directory สดทุกครั้ง

ก่อนแก้ให้อ่านตามลำดับ:

1. `AGENTS.md`
2. `project-tracking/README.md`
3. `project-tracking/WORK_STATUS.md`
4. `project-tracking/PENDING_WORK.md`
5. `project-tracking/HANDOFF.md`
6. runbook ฉบับนี้

## 3. เข้า Production Server แบบปลอดภัย

### ตรวจแบบ Read-Only โดยไม่เปิด shell ค้าง (Non-sudo `BatchMode=yes`)

```bash
ssh -o BatchMode=yes -o ConnectTimeout=10 fang@202.29.232.28 \
  'hostname && uptime && free -m && ss -tln && systemctl is-active dormitory.service cloudflared.service && curl --fail --silent --show-error http://127.0.0.1:4283/api/system/ping && sha256sum /opt/dormitory/server_debian'
```

### เข้าแบบ interactive หรือตรวจด้วย `sudo` (`ssh -t`)

```bash
ssh -t fang@202.29.232.28 'sudo systemctl status dormitory.service --no-pager'
ssh -t fang@202.29.232.28 'sudo systemctl status cloudflared.service --no-pager'
ssh -t fang@202.29.232.28 'sudo journalctl -u dormitory.service -n 100 --no-pager'
curl --fail --silent --show-error https://dorminet.studio/api/system/ping
```

ออกจาก server ด้วย `exit` เมื่อเสร็จ ห้ามเปิด process `./server_debian` เองขณะที่ `dormitory.service` ทำงานอยู่

หมายเหตุเรื่องสถานะบัญชีผู้เช่าและ media:

- ตรวจสอบไฟล์ใน `backend-dorm/backend.log`, `backend-dorm/profiles_temp/`, `backend-dorm/uploads/` ว่าถูก untrack ออกจาก Git (`BE-CRIT-04`) และอยู่ใน `.gitignore` แล้ว
- หากต้องการตรวจ outbox/workflow ให้ใช้ขั้นตอน read-only ที่ไม่เปิดเผย PII หรือ token

## 4. รันและทดสอบ Backend ในเครื่อง

```bash
cd /Volumes/FangB/Main/dorm_project/backend-dorm
go vet ./...
go test -count=1 ./...
go test -count=1 -race ./handlers
bash -n scripts/*.sh
```

การรัน backend local ให้คัดลอก `backend-dorm/.env.example` เป็น `backend-dorm/.env` บนเครื่องพัฒนาและห้าม commit ไฟล์ `.env`:

```bash
cd /Volumes/FangB/Main/dorm_project/backend-dorm
go run .
```

ข้อควรทราบด้านสถาปัตยกรรม Backend:

- **Slip verification (`BE-CRIT-02`, `BE-CRIT-03`):** `utils/slip_verification.go` (SlipOK/EasySlip) เป็นตัวตรวจสลิปอัตโนมัติเพียงตัวเดียว และจะ fail-closed เมื่อไม่ได้ตั้งค่าบัญชีรับโอนของหอพัก หรือเมื่อไม่มี `EASYSLIP_API_KEY`/`EASYSLIP_API`
- **Ingress & Proxy Trust (`BE-HIGH-01`):** `LISTEN_HOST` default เป็น `127.0.0.1` เพื่อรับทราฟฟิกผ่าน `cloudflared` เท่านั้น และ `requestClientIP` จะเชื่อ `CF-Connecting-IP` เฉพาะเมื่อตั้ง `TRUST_CLOUDFLARE_PROXY=true`
- **PromptPay QR (`BE-MED-06`):** สร้าง QR PNG ในเครื่องด้วย `gozxing` และเสิร์ฟผ่าน endpoint `/line-qr` ที่ลงนาม HMAC ด้วย `PUBLIC_BASE_URL` แทนการส่ง payload ไปยังบริการ QR ภายนอก
- **Multi-Tenant DB (`BE-CRIT-01`, `BE-HIGH-02`, `BE-MED-08`):** Signup สาธารณะเปิดให้เจ้าของหอพักสมัครได้พร้อม 2-step email OTP (`POST /api/auth/register/request-otp` -> `POST /api/auth/register`), DB-backed rate limit, `MAX_TENANTS` (default `1000`), และ `MAX_OPEN_TENANT_DBS` (evict เฉพาะ handle ที่ idle เกินกำหนด); Route ของ tenant ใช้ `RequestTenantDB` แบบ fail-closed แทนการ fallback กลับ `dormitory.db`

## 5. Operator Runbook: Server Hardening และ Safe Deploy (`ssh -t`)

เนื่องจาก production `sudo` ต้องพิมพ์รหัสผ่านแบบ interactive ให้เจ้าของระบบรันคำสั่ง `ssh -t` ต่อไปนี้ตามลำดับ

### 5.1 ส่งสคริปต์ Hardening และ Service Unit ไปยัง Workspace บน Server

```bash
cd /Volumes/FangB/Main/dorm_project
scp backend-dorm/scripts/harden_production_host.sh fang@202.29.232.28:/home/fang/dorminet_workspace/harden_production_host.sh
scp backend-dorm/dormitory.service fang@202.29.232.28:/home/fang/dorminet_workspace/dormitory.service
```

### 5.2 ตรวจสอบ/อัปเดตตัวแปร non-secret ใน `/opt/dormitory/.env` (ห้ามพิมพ์ค่า secret)

ตรวจสอบเฉพาะ key ที่ไม่เป็นความลับก่อนหรือหลังรัน hardening (ถ้าขาดให้แก้ไข `/opt/dormitory/.env` แบบ interactive บน server ด้วย `sudo nano /opt/dormitory/.env`):

```bash
ssh -t fang@202.29.232.28 \
  "sudo grep -E '^(PORT|LISTEN_HOST|TRUST_CLOUDFLARE_PROXY|PUBLIC_BASE_URL|CORS_ALLOWED_ORIGINS)=' /opt/dormitory/.env || true"
```

ค่าที่ต้องมีใน `/opt/dormitory/.env`:

- `PORT=4283` (ต้องตรงกับเป้าหมายของ `cloudflared` ใน `/etc/cloudflared/config.yml`)
- `LISTEN_HOST=127.0.0.1`
- `TRUST_CLOUDFLARE_PROXY=true`
- `PUBLIC_BASE_URL=https://dorminet.studio`
- `CORS_ALLOWED_ORIGINS=https://dorminet.studio,https://liff.line.me`

### 5.3 รัน `harden_production_host.sh` ผ่าน `ssh -t`

```bash
ssh -t fang@202.29.232.28 \
  'chmod +x /home/fang/dorminet_workspace/harden_production_host.sh && sudo bash /home/fang/dorminet_workspace/harden_production_host.sh'
```

สคริปต์ `harden_production_host.sh` ทำงานแบบ idempotent ดังนี้:

1. สร้าง system user `dorminet` (หากยังไม่มี)
2. ตรวจสอบคีย์ non-secret (`TRUST_CLOUDFLARE_PROXY=true`, `PUBLIC_BASE_URL=https://dorminet.studio`, `LISTEN_HOST=127.0.0.1`) โดยไม่พิมพ์ค่า secret
3. หยุด, disable และย้าย `/etc/systemd/system/dormitory-ocr.service` กับ `/opt/dormitory/ocr-bot` ไปเก็บใน `/home/fang/dorminet_workspace/backups/hardening-TIMESTAMP/`
4. ลบไฟล์ AppleDouble (`._*`) ใน `/opt/dormitory/public/` และย้ายไฟล์ขยะ/rollback เก่าใน `/opt/dormitory/`
5. ลบ `*-pre-flex-ui` backup เก่าให้เหลือล่าสุด 10 ชุด (เคารพ `.retain`)
6. หยุด `dormitory.service`, แปลง `tenant_*.db` เป็น `WAL` mode พร้อมตรวจ `PRAGMA integrity_check`, และกำหนดสิทธิ์ `dorminet:dorminet` บน `/opt/dormitory` กับ `0600` บน `/opt/dormitory/.env`
7. ติดตั้ง `dormitory.service` (`root:root` `0644`, `User=dorminet`, `Group=dorminet`, systemd sandboxing) และตรวจ health บน `127.0.0.1:${PORT}`
8. เปิด `ufw` (`allow 22/tcp`, `deny 4283/tcp`) เพื่อปิดการเข้าถึง port `4283` จากอินเทอร์เน็ตโดยตรงให้ผ่าน Cloudflare Tunnel เท่านั้น
9. แสดงจำนวน `media_objects` เทียบกับไฟล์ใน `uploads/` และรายงานหน่วยความจำ/swap (`free -m`) พร้อมคำแนะนำหาก Java/Minecraft (`-Xmx4G`) ยังกดดัน swap

### 5.4 Preflight และสร้าง Source Archive บนเครื่องพัฒนา

```bash
cd /Volumes/FangB/Main/dorm_project
git status --short
cd backend-dorm
go vet ./...
go test -count=1 ./...
go test -count=1 -race ./handlers
bash -n scripts/*.sh
cd ..
curl --fail --silent --show-error https://dorminet.studio/api/system/ping
```

สร้าง archive ที่ตัด runtime data, `.env`, `.exp`, และ `ocr-bot` ออกทั้งหมด:

```bash
cd /Volumes/FangB/Main/dorm_project
DORMINETX_DEPLOY_TMP="$(mktemp -d /tmp/dorminetx-deploy.XXXXXX)"
COPYFILE_DISABLE=1 tar -czf "$DORMINETX_DEPLOY_TMP/dorminet-backend.tar.gz" \
  --exclude='.git' \
  --exclude='._*' \
  --exclude='backend-dorm/.env' \
  --exclude='backend-dorm/.env.*' \
  --exclude='backend-dorm/*.exp' \
  --exclude='backend-dorm/scripts/*.exp' \
  --exclude='backend-dorm/*.db' \
  --exclude='backend-dorm/*.db-shm' \
  --exclude='backend-dorm/*.db-wal' \
  --exclude='backend-dorm/dorm_data' \
  --exclude='backend-dorm/uploads' \
  --exclude='backend-dorm/profiles_temp' \
  --exclude='backend-dorm/backups' \
  --exclude='backend-dorm/backups_zip' \
  --exclude='backend-dorm/*.log' \
  --exclude='backend-dorm/server' \
  --exclude='backend-dorm/server_debian' \
  --exclude='backend-dorm/ocr-bot' \
  backend-dorm
tar -tzf "$DORMINETX_DEPLOY_TMP/dorminet-backend.tar.gz" | sed -n '1,80p'
if tar -tzf "$DORMINETX_DEPLOY_TMP/dorminet-backend.tar.gz" | \
  grep -Eq '(^|/)(\.env($|\.)|.*\.exp$|.*\.db($|-|\.)|uploads/|profiles_temp/|dorm_data/|ocr-bot/)'; then
  printf '%s\n' 'พบ credential/runtime data ใน archive — ห้าม deploy' >&2
  exit 1
fi
```

### 5.5 Safe Deploy Backend (`deploy_flex_safe_remote.sh`)

```bash
cd /Volumes/FangB/Main/dorm_project
scp "$DORMINETX_DEPLOY_TMP/dorminet-backend.tar.gz" fang@202.29.232.28:/home/fang/dorminet_workspace/dorminet-flex-source.tar.gz
scp backend-dorm/scripts/deploy_flex_safe_remote.sh fang@202.29.232.28:/home/fang/dorminet_workspace/deploy_flex_safe_remote.sh
ssh -t fang@202.29.232.28 'chmod +x /home/fang/dorminet_workspace/deploy_flex_safe_remote.sh && /home/fang/dorminet_workspace/deploy_flex_safe_remote.sh'
rm -rf "$DORMINETX_DEPLOY_TMP"
```

การทำงานของ `deploy_flex_safe_remote.sh`:

1. ล็อก deployment ด้วย `flock` ไม่ให้รันซ้อนกัน
2. อ่าน `PORT` จาก `/opt/dormitory/.env` แบบปลอดภัย (ไม่ใช้ `source`, fallback เป็น `4282` หากไม่ได้ตั้งค่า) และตรวจคีย์ `TRUST_CLOUDFLARE_PROXY=true` กับ `PUBLIC_BASE_URL`
3. ตรวจว่ามี user `dorminet` และ build `server_debian` ด้วย Linux/CGO
4. สำรอง `server_debian`, `dormitory.db` (ด้วย `sqlite3 .backup`), `dorm_data/tenant_*.db`, `public/`, และ `/etc/systemd/system/dormitory.service` ลง `/home/fang/dorminet_workspace/backups/TIMESTAMP-pre-flex-ui`
5. ลบไฟล์ AppleDouble (`._*`) ใน `public/` ก่อนติดตั้ง, ติดตั้ง binary/unit ใหม่ (`root:root 0644`), กำหนดสิทธิ์ `dorminet:dorminet` ให้ `/opt/dormitory/{server_debian,.env,dormitory.db*,dorm_data,uploads,public,backups,backups_zip}`
6. สตาร์ท `dormitory.service` และตรวจ health ที่ `http://127.0.0.1:${PORT}/api/system/ping` (หากล้มเหลวจะ rollback binary, master DB, tenant DBs, `public/`, และ `dormitory.service` กลับอัตโนมัติ)
7. ตรวจ `PRAGMA integrity_check` และ `PRAGMA journal_mode` ของ `dormitory.db` และ **ทุกไฟล์** `tenant_*.db` (หาก tenant DB ใดไม่ผ่าน integrity check จะ rollback ทันที)
8. ลบ build เก่า (เก็บ 2 ชุดล่าสุด) และ `*-pre-flex-ui` backup เก่า (เก็บ 10 ชุดล่าสุด โดยไม่แตะ directory ที่มี `.retain`)

### 5.6 ตรวจหลัง Hardening และ Deploy

```bash
curl --fail --silent --show-error https://dorminet.studio/api/system/ping
curl --silent --max-time 5 http://202.29.232.28:4283/api/system/ping && echo "ERROR: port 4283 still exposed" || echo "OK: direct origin port 4283 blocked"
ssh -t fang@202.29.232.28 'sudo systemctl is-active dormitory.service && (systemctl is-active dormitory-ocr.service || true) && sudo ufw status && sudo journalctl -u dormitory.service -n 50 --no-pager'
```

บันทึกอย่างน้อย: เวลา, ขอบเขตการเปลี่ยน, test commands, `NEW_SHA`, `BACKUP_DIR`, service/UFW state, database integrity/WAL check, UAT ที่ทำจริง และสิ่งที่ยังไม่ได้ทดสอบ

ห้ามใช้ `backend-dorm/deploy.exp` หรือ `backend-dorm/build_deploy.exp` เก่า (ซึ่งถูกลบ/เลิกใช้แล้ว)

## 6. Rollback Backend

หาก `deploy_flex_safe_remote.sh` รายงาน health หรือ integrity failure สคริปต์จะ rollback `server_debian`, `dormitory.db`, `dorm_data/tenant_*.db`, `public/`, และ `dormitory.service` อัตโนมัติ หากปัญหาเกิดหลังจาก deploy เสร็จแล้ว:

1. หยุดการเปลี่ยนข้อมูล/UAT เพิ่ม
2. เก็บ health, `journalctl`, SHA ปัจจุบัน และ `BACKUP_DIR` จาก output ของ deploy รอบนั้น
3. หยุด `dormitory.service` ก่อนกู้คืน binary/DB จาก `BACKUP_DIR` แล้วคง ownership `dorminet:dorminet` เสมอ
4. หากต้อง restore ทั้งระบบ ให้อ่าน `docs/SERVER_RESTORE_RUNBOOK_2026-09-16.md` และทำใน maintenance window เท่านั้น

ห้าม copy SQLite ทับขณะ service ยัง active และห้ามใช้ online restore endpoint โดยไม่หยุดทราฟฟิก

## 7. เปิดและ Build แอป iOS

### เปิดใน Xcode

```bash
cd /Volumes/FangB/Main/dorm_project
open DormAppSwift_Sources/DormiNetX/DormiNetX.xcodeproj
```

### ค้น Simulator และอุปกรณ์จริงทุกครั้ง (ห้ามยึด ID เก่า)

```bash
xcodebuild \
  -project DormAppSwift_Sources/DormiNetX/DormiNetX.xcodeproj \
  -scheme DormiNetX \
  -showdestinations
xcrun simctl list devices available
xcrun devicectl list devices
```

ตัวอย่าง destination ที่พบจาก Xcode 27.3 / iOS 27.2 SDK (ตรวจซ้ำด้วย `-showdestinations` ทุกครั้งก่อนรัน):

| ปลายทาง | ตัวอย่างชื่อ / ID |
| --- | --- |
| Simulator | `platform=iOS Simulator,name=iPhone 17` (`OS:27.2`) |
| iPhone ชื่อ `F` สำหรับ `xcodebuild` | `platform=iOS,id=00008030-001C65A134C0A02E` |
| iPhone ชื่อ `F` สำหรับ `devicectl` | `8443F450-FF77-56AB-BE70-0CCCCFDE5C76` |

### Build และ Build-for-Testing สำหรับ Simulator

```bash
cd /Volumes/FangB/Main/dorm_project/DormAppSwift_Sources/DormiNetX
xcodebuild build \
  -project DormiNetX.xcodeproj \
  -scheme DormiNetX \
  -configuration Debug \
  -destination 'platform=iOS Simulator,name=iPhone 17' \
  CODE_SIGNING_ALLOWED=NO

xcodebuild build-for-testing \
  -project DormiNetX.xcodeproj \
  -scheme DormiNetX \
  -configuration Debug \
  -destination 'platform=iOS Simulator,name=iPhone 17' \
  CODE_SIGNING_ALLOWED=NO
```

### รัน Unit Tests (`DormiNetXTests`) และ Mocked UI Tests (`DormiNetXUITests`)

- **`DormiNetXTests`** (ใช้ default Simulator signing เพื่อให้ `CredentialStoreTests` เข้าถึง Keychain ได้ และครอบคลุม `CoreDataSafetyTests` กับ `RemediationTests`):

```bash
cd /Volumes/FangB/Main/dorm_project/DormAppSwift_Sources/DormiNetX
xcodebuild test \
  -project DormiNetX.xcodeproj \
  -scheme DormiNetX \
  -configuration Debug \
  -destination 'platform=iOS Simulator,name=iPhone 17' \
  -only-testing:DormiNetXTests
```

- **`DormiNetXUITests`** (ใช้ `-UITesting` และ `-UITestAuthenticated` ผ่าน `UITestHarness` + `UITestMockURLProtocol` + in-memory SwiftData/credentials โดยไม่ยิง production API):

```bash
cd /Volumes/FangB/Main/dorm_project/DormAppSwift_Sources/DormiNetX
xcodebuild test \
  -project DormiNetX.xcodeproj \
  -scheme DormiNetX \
  -configuration Debug \
  -destination 'platform=iOS Simulator,name=iPhone 17' \
  -only-testing:DormiNetXUITests
```

### Build, sign และติดตั้งบน iPhone `F`

ปลดล็อก iPhone, เชื่อมต่อ/จับคู่เครื่อง และยืนยันว่า `xcrun devicectl list devices` แสดง `available` ก่อน:

```bash
cd /Volumes/FangB/Main/dorm_project/DormAppSwift_Sources/DormiNetX
DORMINETX_DERIVED_DATA="$(mktemp -d /tmp/dorminetx-derived.XXXXXX)"
xcodebuild build \
  -project DormiNetX.xcodeproj \
  -scheme DormiNetX \
  -configuration Debug \
  -destination 'platform=iOS,id=00008030-001C65A134C0A02E' \
  -derivedDataPath "$DORMINETX_DERIVED_DATA" \
  -allowProvisioningUpdates
xcrun devicectl device install app \
  --device 8443F450-FF77-56AB-BE70-0CCCCFDE5C76 \
  "$DORMINETX_DERIVED_DATA/Build/Products/Debug-iphoneos/DormiNetX.app"
xcrun devicectl device process launch \
  --device 8443F450-FF77-56AB-BE70-0CCCCFDE5C76 \
  com.dorminet.DormiNetX
```

การติดตั้งคำสั่งนี้เป็นการติดตั้งทับเพื่อเก็บ app data เดิม ห้าม uninstall ก่อนเว้นแต่ testcase ต้องการ clean install และได้รับอนุญาต เพราะการ uninstall จะลบข้อมูล local ของแอป

## 8. Checklist ก่อนส่งต่องานให้ Terminal ถัดไป

- [ ] ตรวจ `git status --short` และแยกงานเดิม/งานใหม่ชัดเจน
- [ ] ระบุไฟล์ที่แก้และเหตุผล
- [ ] ระบุ test/build ที่รันจริงพร้อมจำนวนผ่าน/ล้มเหลว (แยก `build`, `DormiNetXTests`, `DormiNetXUITests`, `deploy`, และ `UAT`)
- [ ] ถ้า deploy: ระบุ `NEW_SHA`, `BACKUP_DIR`, service (`dormitory.service`), UFW status, internal/external health, และ DB integrity/WAL
- [ ] ถ้าแตะ slip verification: ยืนยัน `utils/slip_verification.go` fail-closed (ไม่พึ่ง `ocr-bot`) และระบุว่าได้ทำ controlled UAT ยืนยันยอด/ผู้รับเงิน/replay จริงแล้วหรือยัง
- [ ] ถ้าเปลี่ยนข้อมูล: ระบุ record scope, backup และวิธีย้อนกลับโดยไม่ใส่ PII
- [ ] ระบุสิ่งที่ยังไม่ได้ทดสอบ ห้ามเรียก deploy หรือ mocked UI tests ว่า UAT ผ่าน
- [ ] เพิ่มรายการใหม่ใน `project-tracking/ACTIVITY_REPORT.md`
- [ ] อัปเดต `WORK_STATUS.md`, `PENDING_WORK.md`, checklist หรือ assessment หากสถานะความเสี่ยงเปลี่ยนจริง

## 9. งาน Security และ Operational Hardening ที่ต้องติดตาม

- รัน `harden_production_host.sh` และ `deploy_flex_safe_remote.sh` ผ่าน `ssh -t` บน `202.29.232.28` เพื่อปิด port `4283` ภายนอก (`ufw`), ย้าย `dormitory.service` ออกจาก `root` ไปยัง `dorminet`, ปลด `dormitory-ocr.service` บนเครื่องจริง, และแปลง `tenant_*.db` เป็น WAL mode
- จัดการแรงกดดันหน่วยความจำ/swap (`97.8%` used) จาก Minecraft Java (`-Xmx4G`) บน host เดียวกัน โดยย้ายออก, ลด `-Xmx`, หรือเพิ่ม RAM/swap
- rotate/revoke SSH/sudo password และ provider secrets ที่เคยอยู่ใน Git history และล้าง Git history อย่างมีแผนหลัง rotate ครบ
- ทำ controlled UAT หลัง deploy สำหรับ public signup OTP, slip verification (amount/receiver/replay), staff `require_password_change`, financial ledger (`Void`/`Refund`/`Adjust`), และ two-device sync บน `v109+`
