package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
)

func setupRemediationEnv(t *testing.T) (*sql.DB, string) {
	t.Helper()

	prevSecret := jwtSecretKey
	jwtSecretKey = []byte("remediation-test-secret-0123456789ab")
	t.Setenv("JWT_SECRET", "remediation-test-secret-0123456789ab")
	t.Cleanup(func() { jwtSecretKey = prevSecret })

	requestRateMu.Lock()
	prevRates := requestRateWindows
	requestRateWindows = make(map[string]requestRateWindow)
	requestRateMu.Unlock()
	t.Cleanup(func() {
		requestRateMu.Lock()
		requestRateWindows = prevRates
		requestRateMu.Unlock()
	})

	tempDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tempDir); err != nil {
		t.Fatal(err)
	}
	CloseAllTenantDBs()
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	t.Cleanup(CloseAllTenantDBs)

	master, err := sql.Open("sqlite3", filepath.Join(tempDir, "master.db")+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close() })

	for _, stmt := range []string{
		`CREATE TABLE admins (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE,
			password TEXT,
			role TEXT DEFAULT 'services',
			email TEXT DEFAULT '',
			backup_email TEXT DEFAULT '',
			profile_image TEXT DEFAULT '',
			must_change_password INTEGER DEFAULT 0,
			last_active TEXT DEFAULT '',
			dorm_code TEXT DEFAULT '',
			promptpay_id TEXT DEFAULT '',
			payment_type TEXT DEFAULT 'promptpay',
			bank_account TEXT DEFAULT '',
			account_name TEXT DEFAULT '',
			line_user_id TEXT DEFAULT '',
			apns_token TEXT DEFAULT ''
		)`,
		`CREATE TABLE sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			admin_id INTEGER,
			token TEXT UNIQUE,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE password_resets (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			email TEXT UNIQUE,
			token TEXT,
			expires_at TEXT
		)`,
		`CREATE TABLE signup_verifications (
			email TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			password_hash TEXT NOT NULL,
			otp_hash TEXT NOT NULL,
			ref_code TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			expires_at TEXT NOT NULL
		)`,
		`CREATE TABLE auth_rate_limits (
			scope TEXT NOT NULL,
			identifier TEXT NOT NULL,
			attempts INTEGER NOT NULL,
			expires_at TEXT NOT NULL,
			PRIMARY KEY (scope, identifier)
		)`,
		`CREATE TABLE sync_snapshots (
			snapshot_id TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL,
			version INTEGER NOT NULL,
			payload TEXT NOT NULL,
			checksum TEXT NOT NULL,
			size INTEGER NOT NULL,
			device_id TEXT DEFAULT '',
			created_at DATETIME NOT NULL,
			created_by_admin_id INTEGER NOT NULL,
			UNIQUE(account_id, version)
		)`,
		`CREATE TABLE one_time_tokens (
			jti TEXT PRIMARY KEY,
			purpose TEXT NOT NULL,
			admin_id INTEGER NOT NULL,
			expires_at TEXT NOT NULL,
			consumed_at TEXT
		)`,
		`CREATE TABLE media_objects (
			filename TEXT PRIMARY KEY,
			account_id INTEGER NOT NULL,
			created_at TEXT NOT NULL
		)`,
	} {
		if _, err := master.Exec(stmt); err != nil {
			t.Fatalf("schema stmt failed: %v", err)
		}
	}
	InitializeLineIntegration(master)
	return master, tempDir
}

func newIsolatedDormRouter(t *testing.T, master *sql.DB) http.Handler {
	t.Helper()
	prevMux := http.DefaultServeMux
	mux := http.NewServeMux()
	http.DefaultServeMux = mux
	SetupDormRoutes(master, master)
	mux.HandleFunc("/api/login", LoginHandler(master))
	mux.HandleFunc("/api/login/qr", LoginWithQRHandler(master))
	mux.HandleFunc("/api/register/request-otp", RequestSignupOTPHandler(master))
	mux.HandleFunc("/api/register", RegisterHandler(master))
	mux.HandleFunc("/api/admins/profile-image", UpdateProfileImageHandler(master))
	mux.HandleFunc("/api/media/", HandleTenantMedia(master))
	http.DefaultServeMux = prevMux
	return AuthMiddleware(master, mux)
}

func makeMinimalPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, color.RGBA{R: 12, G: 34, B: 56, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPublicTwoStepSignupAndControls(t *testing.T) {
	master, tempDir := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	// 1. Disabled public signup blocks both OTP request and registration.
	t.Setenv("PUBLIC_SIGNUP_ENABLED", "false")
	reqOTPBody := `{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/register/request-otp", strings.NewReader(reqOTPBody))
	req.RemoteAddr = "198.51.100.10:1234"
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disabled signup request-otp status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	regReq := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123","otp":"123456"}`))
	regReq.RemoteAddr = "198.51.100.10:1234"
	regRec := httptest.NewRecorder()
	router.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusForbidden {
		t.Fatalf("disabled signup register status = %d, want 403 (body=%s)", regRec.Code, regRec.Body.String())
	}

	// 2. Invite code enforcement when SIGNUP_INVITE_CODE is set.
	t.Setenv("PUBLIC_SIGNUP_ENABLED", "true")
	t.Setenv("SIGNUP_INVITE_CODE", "INVITE-2026")
	badInviteReq := httptest.NewRequest(http.MethodPost, "/api/auth/register/request-otp", strings.NewReader(`{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123","invite_code":"WRONG"}`))
	badInviteReq.RemoteAddr = "198.51.100.11:1234"
	badInviteRec := httptest.NewRecorder()
	router.ServeHTTP(badInviteRec, badInviteReq)
	if badInviteRec.Code != http.StatusForbidden {
		t.Fatalf("wrong invite code status = %d, want 403 (body=%s)", badInviteRec.Code, badInviteRec.Body.String())
	}

	// 3. Valid Step 1 request-otp creates verification row only (no admins row, no tenant_*.db).
	goodOTPReq := httptest.NewRequest(http.MethodPost, "/api/auth/register/request-otp", strings.NewReader(`{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123","invite_code":"INVITE-2026"}`))
	goodOTPReq.RemoteAddr = "198.51.100.12:1234"
	goodOTPRec := httptest.NewRecorder()
	router.ServeHTTP(goodOTPRec, goodOTPReq)
	if goodOTPRec.Code != http.StatusOK {
		t.Fatalf("request-otp status = %d, want 200 (body=%s)", goodOTPRec.Code, goodOTPRec.Body.String())
	}
	var otpResp struct {
		Status  string `json:"status"`
		RefCode string `json:"ref_code"`
		Email   string `json:"email"`
	}
	if err := json.Unmarshal(goodOTPRec.Body.Bytes(), &otpResp); err != nil {
		t.Fatal(err)
	}
	if otpResp.Status != "verification_required" || otpResp.RefCode == "" || otpResp.Email != "ownerone@dorm.test" {
		t.Fatalf("unexpected request-otp response: %+v", otpResp)
	}

	var adminCount int
	if err := master.QueryRow("SELECT COUNT(*) FROM admins").Scan(&adminCount); err != nil || adminCount != 0 {
		t.Fatalf("request-otp created admins row prematurely: count=%d err=%v", adminCount, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(tempDir, "dorm_data", "tenant_*.db")); len(matches) != 0 {
		t.Fatalf("request-otp created tenant DB prematurely: %v", matches)
	}

	// 4. Step 2 rejects missing OTP (400) and wrong OTP (401) without creating tenant.
	missingOTPReq := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123","invite_code":"INVITE-2026"}`))
	missingOTPReq.RemoteAddr = "198.51.100.12:1234"
	missingOTPRec := httptest.NewRecorder()
	router.ServeHTTP(missingOTPRec, missingOTPReq)
	if missingOTPRec.Code != http.StatusBadRequest {
		t.Fatalf("missing OTP status = %d, want 400 (body=%s)", missingOTPRec.Code, missingOTPRec.Body.String())
	}

	// Set a known OTP hash in signup_verifications to simulate email delivery.
	if _, err := master.Exec("UPDATE signup_verifications SET otp_hash = ? WHERE email = ?", hashSignupOTP("ownerone@dorm.test", "654321"), "ownerone@dorm.test"); err != nil {
		t.Fatal(err)
	}

	wrongOTPReq := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123","otp":"000000","invite_code":"INVITE-2026"}`))
	wrongOTPReq.RemoteAddr = "198.51.100.12:1234"
	wrongOTPRec := httptest.NewRecorder()
	router.ServeHTTP(wrongOTPRec, wrongOTPReq)
	if wrongOTPRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong OTP status = %d, want 401 (body=%s)", wrongOTPRec.Code, wrongOTPRec.Body.String())
	}

	// 5. Valid OTP completes signup, creates superadmin + tenant_<id>.db, and returns account_id.
	validRegReq := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{"name":"ownerone","email":"ownerone@dorm.test","password":"Password123","otp":"654321","invite_code":"INVITE-2026"}`))
	validRegReq.RemoteAddr = "198.51.100.12:1234"
	validRegRec := httptest.NewRecorder()
	router.ServeHTTP(validRegRec, validRegReq)
	if validRegRec.Code != http.StatusOK {
		t.Fatalf("valid register status = %d, want 200 (body=%s)", validRegRec.Code, validRegRec.Body.String())
	}
	var regResp struct {
		Status    string `json:"status"`
		Token     string `json:"token"`
		AdminID   int    `json:"admin_id"`
		AccountID int    `json:"account_id"`
		Role      string `json:"role"`
	}
	if err := json.Unmarshal(validRegRec.Body.Bytes(), &regResp); err != nil {
		t.Fatal(err)
	}
	if regResp.Status != "success" || regResp.Token == "" || regResp.AdminID <= 0 || regResp.AccountID != regResp.AdminID || regResp.Role != "superadmin" {
		t.Fatalf("unexpected register response: %+v", regResp)
	}
	tenantDBPath := filepath.Join(tempDir, "dorm_data", fmt.Sprintf("tenant_%d.db", regResp.AccountID))
	if _, err := os.Stat(tenantDBPath); err != nil {
		t.Fatalf("expected tenant DB at %s: %v", tenantDBPath, err)
	}

	// 6. MAX_TENANTS cap enforcement.
	t.Setenv("SIGNUP_INVITE_CODE", "")
	t.Setenv("MAX_TENANTS", "1")
	otp2Req := httptest.NewRequest(http.MethodPost, "/api/auth/register/request-otp", strings.NewReader(`{"name":"ownertwo","email":"ownertwo@dorm.test","password":"Password123"}`))
	otp2Req.RemoteAddr = "198.51.100.13:1234"
	otp2Rec := httptest.NewRecorder()
	router.ServeHTTP(otp2Rec, otp2Req)
	if otp2Rec.Code != http.StatusOK {
		t.Fatalf("second tenant request-otp status = %d, want 200 (body=%s)", otp2Rec.Code, otp2Rec.Body.String())
	}
	if _, err := master.Exec("UPDATE signup_verifications SET otp_hash = ? WHERE email = ?", hashSignupOTP("ownertwo@dorm.test", "112233"), "ownertwo@dorm.test"); err != nil {
		t.Fatal(err)
	}
	capReq := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{"name":"ownertwo","email":"ownertwo@dorm.test","password":"Password123","otp":"112233"}`))
	capReq.RemoteAddr = "198.51.100.13:1234"
	capRec := httptest.NewRecorder()
	router.ServeHTTP(capRec, capReq)
	if capRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("MAX_TENANTS exceeded status = %d, want 503 (body=%s)", capRec.Code, capRec.Body.String())
	}
}

func TestProxyTrustRequiresTrustCloudflareProxy(t *testing.T) {
	t.Setenv("TRUST_CLOUDFLARE_PROXY", "")
	req := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("CF-Connecting-IP", "203.0.113.50")
	if got := requestClientIP(req); got != "127.0.0.1" {
		t.Fatalf("loopback trusted CF-Connecting-IP without TRUST_CLOUDFLARE_PROXY=true: got %q", got)
	}

	t.Setenv("TRUST_CLOUDFLARE_PROXY", "false")
	if got := requestClientIP(req); got != "127.0.0.1" {
		t.Fatalf("loopback trusted CF-Connecting-IP with TRUST_CLOUDFLARE_PROXY=false: got %q", got)
	}

	t.Setenv("TRUST_CLOUDFLARE_PROXY", "true")
	if got := requestClientIP(req); got != "203.0.113.50" {
		t.Fatalf("loopback with TRUST_CLOUDFLARE_PROXY=true: got %q, want 203.0.113.50", got)
	}
}

func TestDashboardFailsClosedWhenTenantUnavailable(t *testing.T) {
	master, _ := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	hash, _ := bcrypt.GenerateFromPassword([]byte("Password123"), bcrypt.MinCost)
	// Orphan staff with empty email cannot resolve a tenant owner.
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES (1, 'owner', ?, 'superadmin', 'owner@dorm.test'), (2, 'orphan', ?, 'dorm', '')`, string(hash), string(hash)); err != nil {
		t.Fatal(err)
	}
	token, err := issueSessionToken(master, 2, "orphan", "dorm", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/dashboard-stats", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("orphan dashboard-stats status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestDormRoleDashboardAllowedAndLogsBlocked(t *testing.T) {
	master, _ := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	hash, _ := bcrypt.GenerateFromPassword([]byte("Password123"), bcrypt.MinCost)
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES
		(1, 'owner', ?, 'superadmin', 'owner@dorm.test'),
		(2, 'dormstaff', ?, 'dorm', 'owner@dorm.test')`, string(hash), string(hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := GetTenantDB(1); err != nil {
		t.Fatal(err)
	}
	dormToken, err := issueSessionToken(master, 2, "dormstaff", "dorm", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	dashReq := httptest.NewRequest(http.MethodGet, "/api/dashboard-stats", nil)
	dashReq.Header.Set("Authorization", "Bearer "+dormToken)
	dashRec := httptest.NewRecorder()
	router.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("dorm GET /api/dashboard-stats status = %d, want 200 (body=%s)", dashRec.Code, dashRec.Body.String())
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		logReq := httptest.NewRequest(method, "/api/logs", strings.NewReader(`{"action_type":"test","details":"blocked"}`))
		logReq.Header.Set("Authorization", "Bearer "+dormToken)
		logRec := httptest.NewRecorder()
		router.ServeHTTP(logRec, logReq)
		if logRec.Code != http.StatusForbidden {
			t.Fatalf("dorm %s /api/logs status = %d, want 403 (body=%s)", method, logRec.Code, logRec.Body.String())
		}
	}
}

func TestProfileImageUploadTenantMediaAndCleanup(t *testing.T) {
	master, tempDir := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	hash, _ := bcrypt.GenerateFromPassword([]byte("Password123"), bcrypt.MinCost)
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES
		(1, 'owner1', ?, 'superadmin', 'one@dorm.test'),
		(2, 'staff1', ?, 'dorm', 'one@dorm.test'),
		(3, 'owner2', ?, 'superadmin', 'two@dorm.test')`, string(hash), string(hash), string(hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := GetTenantDB(1); err != nil {
		t.Fatal(err)
	}
	if _, err := GetTenantDB(3); err != nil {
		t.Fatal(err)
	}
	owner1Token, err := issueSessionToken(master, 1, "owner1", "superadmin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	staff1Token, err := issueSessionToken(master, 2, "staff1", "dorm", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	owner2Token, err := issueSessionToken(master, 3, "owner2", "superadmin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("profile_image", "avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	pngBytes := makeMinimalPNGBytes(t)
	if _, err := part.Write(pngBytes); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	uploadReq := httptest.NewRequest(http.MethodPost, "/api/admins/profile-image?id=1", &body)
	uploadReq.Header.Set("Authorization", "Bearer "+owner1Token)
	uploadReq.Header.Set("Content-Type", mw.FormDataContentType())
	uploadRec := httptest.NewRecorder()
	router.ServeHTTP(uploadRec, uploadReq)
	if uploadRec.Code != http.StatusOK {
		t.Fatalf("profile upload status = %d, want 200 (body=%s)", uploadRec.Code, uploadRec.Body.String())
	}
	var uploadResp struct {
		ProfileImage string `json:"profile_image"`
	}
	if err := json.Unmarshal(uploadRec.Body.Bytes(), &uploadResp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(uploadResp.ProfileImage, "/uploads/") || strings.HasPrefix(uploadResp.ProfileImage, "/uploads/profiles/") {
		t.Fatalf("unexpected profile_image path: %q", uploadResp.ProfileImage)
	}
	fileName := strings.TrimPrefix(uploadResp.ProfileImage, "/uploads/")
	if _, err := os.Stat(filepath.Join(tempDir, "uploads", fileName)); err != nil {
		t.Fatalf("uploaded file missing at ./uploads/%s: %v", fileName, err)
	}

	var mediaOwner int
	if err := master.QueryRow("SELECT account_id FROM media_objects WHERE filename = ?", fileName).Scan(&mediaOwner); err != nil || mediaOwner != 1 {
		t.Fatalf("media_objects owner = %d, err=%v (want 1)", mediaOwner, err)
	}

	// Same-tenant staff can fetch it.
	sameReq := httptest.NewRequest(http.MethodGet, "/api/media/"+fileName, nil)
	sameReq.Header.Set("Authorization", "Bearer "+staff1Token)
	sameRec := httptest.NewRecorder()
	router.ServeHTTP(sameRec, sameReq)
	if sameRec.Code != http.StatusOK || !bytes.Equal(sameRec.Body.Bytes(), pngBytes) {
		t.Fatalf("same-tenant media fetch = %d (len=%d)", sameRec.Code, sameRec.Body.Len())
	}

	// Cross-tenant admin is blocked.
	crossReq := httptest.NewRequest(http.MethodGet, "/api/media/"+fileName, nil)
	crossReq.Header.Set("Authorization", "Bearer "+owner2Token)
	crossRec := httptest.NewRecorder()
	router.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant media fetch status = %d, want 404", crossRec.Code)
	}

	// Cleanup preserves both /uploads/<file> and legacy /uploads/profiles/<file> references, deleting orphans.
	legacyFile := "legacy_admin_3.png"
	orphanFile := "orphan_old.png"
	if _, err := master.Exec("UPDATE admins SET profile_image = ? WHERE id = 3", "/uploads/profiles/"+legacyFile); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{legacyFile, orphanFile} {
		p := filepath.Join(tempDir, "uploads", fn)
		if err := os.WriteFile(p, pngBytes, 0600); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(tempDir, "uploads", fileName), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	RunMediaCleanup(master, filepath.Join(tempDir, "uploads"))

	if _, err := os.Stat(filepath.Join(tempDir, "uploads", fileName)); err != nil {
		t.Fatalf("cleanup removed referenced /uploads/ admin image: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tempDir, "uploads", legacyFile)); err != nil {
		t.Fatalf("cleanup removed referenced /uploads/profiles/ admin image: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tempDir, "uploads", orphanFile)); !os.IsNotExist(err) {
		t.Fatalf("cleanup failed to remove orphan file (err=%v)", err)
	}
}

func TestSignedLineQRURLAndHandler(t *testing.T) {
	_, _ = setupRemediationEnv(t)
	t.Setenv("PUBLIC_BASE_URL", "https://dorminet.example")

	qrURL := SignedLineQRURL("00020101021229370016A000000677010111011300668123456785802TH53037645406100.006304ABCD")
	if !strings.HasPrefix(qrURL, "https://dorminet.example/line-qr?") {
		t.Fatalf("unexpected SignedLineQRURL: %q", qrURL)
	}
	parsed, err := url.Parse(qrURL)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil)
	rec := httptest.NewRecorder()
	HandleSignedLineQR()(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid signed QR status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("response does not begin with PNG magic bytes")
	}

	tampered := *parsed
	q := tampered.Query()
	q.Set("sig", strings.Repeat("0", 64))
	tampered.RawQuery = q.Encode()
	tamperedRec := httptest.NewRecorder()
	HandleSignedLineQR()(tamperedRec, httptest.NewRequest(http.MethodGet, tampered.RequestURI(), nil))
	if tamperedRec.Code != http.StatusNotFound {
		t.Fatalf("tampered QR signature status = %d, want 404", tamperedRec.Code)
	}

	expired := *parsed
	qe := expired.Query()
	qe.Set("expires", "1")
	expired.RawQuery = qe.Encode()
	expiredRec := httptest.NewRecorder()
	HandleSignedLineQR()(expiredRec, httptest.NewRequest(http.MethodGet, expired.RequestURI(), nil))
	if expiredRec.Code != http.StatusNotFound {
		t.Fatalf("expired QR signature status = %d, want 404", expiredRec.Code)
	}
}

func TestLoginsEmbedAccountIDInJWTAndResponse(t *testing.T) {
	master, _ := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	hash, _ := bcrypt.GenerateFromPassword([]byte("Password123"), bcrypt.MinCost)
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email, backup_email) VALUES
		(10, 'owner10', ?, 'superadmin', 'ten@dorm.test', ''),
		(11, 'staff11', ?, 'dorm', 'ten@dorm.test', 'staff11@dorm.test')`, string(hash), string(hash)); err != nil {
		t.Fatal(err)
	}

	assertTokenClaims := func(t *testing.T, tokenStr string, wantAdminID, wantAccountID int) {
		t.Helper()
		claims, err := parseSessionToken(tokenStr)
		if err != nil {
			t.Fatalf("parseSessionToken failed: %v", err)
		}
		if claims.AdminID != wantAdminID || claims.AccountID != wantAccountID {
			t.Fatalf("claims admin_id=%d account_id=%d, want %d/%d", claims.AdminID, claims.AccountID, wantAdminID, wantAccountID)
		}
	}

	// 1. Owner normal login (/api/login and /api/auth/login)
	for _, endpoint := range []string{"/api/login", "/api/auth/login"} {
		body := `{"email":"ten@dorm.test","username":"owner10","password":"Password123"}`
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
		req.RemoteAddr = "198.51.100.20:1234"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s owner status = %d, want 200 (body=%s)", endpoint, rec.Code, rec.Body.String())
		}
		var resp struct {
			AccountID int    `json:"account_id"`
			Token     string `json:"token"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.AccountID != 10 {
			t.Fatalf("%s owner account_id = %d, want 10", endpoint, resp.AccountID)
		}
		assertTokenClaims(t, resp.Token, 10, 10)
	}

	// 2. Staff normal login (/api/login and /api/auth/login) -> account_id resolves to owner (10)
	for _, endpoint := range []string{"/api/login", "/api/auth/login"} {
		body := `{"email":"staff11@dorm.test","username":"staff11","password":"Password123"}`
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
		req.RemoteAddr = "198.51.100.21:1234"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s staff status = %d, want 200 (body=%s)", endpoint, rec.Code, rec.Body.String())
		}
		var resp struct {
			AccountID int    `json:"account_id"`
			Token     string `json:"token"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.AccountID != 10 {
			t.Fatalf("%s staff account_id = %d, want 10", endpoint, resp.AccountID)
		}
		assertTokenClaims(t, resp.Token, 11, 10)
	}

	// 3. QR login for staff11 (/api/login/qr) -> account_id resolves to owner (10)
	if err := storeOneTimeToken(master, "qr-jti-staff11", "login_qr", 11, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	qrJWT, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"username": "staff11",
		"role":     "login_qr",
		"jti":      "qr-jti-staff11",
		"exp":      time.Now().Add(time.Minute).Unix(),
	}).SignedString(getJWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	qrBody, _ := json.Marshal(map[string]string{"login_token": qrJWT})
	qrReq := httptest.NewRequest(http.MethodPost, "/api/login/qr", bytes.NewReader(qrBody))
	qrReq.RemoteAddr = "198.51.100.22:1234"
	qrRec := httptest.NewRecorder()
	router.ServeHTTP(qrRec, qrReq)
	if qrRec.Code != http.StatusOK {
		t.Fatalf("QR login status = %d, want 200 (body=%s)", qrRec.Code, qrRec.Body.String())
	}
	var qrResp struct {
		AccountID int    `json:"account_id"`
		Token     string `json:"token"`
	}
	if err := json.Unmarshal(qrRec.Body.Bytes(), &qrResp); err != nil {
		t.Fatal(err)
	}
	if qrResp.AccountID != 10 {
		t.Fatalf("QR login account_id = %d, want 10", qrResp.AccountID)
	}
	assertTokenClaims(t, qrResp.Token, 11, 10)

	// Keep context-based RequestTenantDB sanity check as well.
	ctxReq := httptest.NewRequest(http.MethodGet, "/api/rooms", nil)
	ctxReq = ctxReq.WithContext(context.WithValue(ctxReq.Context(), "admin_id", 11))
	if _, err := RequestTenantDB(ctxReq, master); err != nil {
		t.Fatalf("RequestTenantDB for staff11 failed: %v", err)
	}
}
