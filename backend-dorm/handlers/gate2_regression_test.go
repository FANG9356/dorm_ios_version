package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// TestGate2RegressionConcurrentOTPReuseAndMaxTenantsBypass verifies that a
// single signup verification OTP cannot be redeemed concurrently by multiple
// requests to create multiple superadmin accounts or exceed MAX_TENANTS.
func TestGate2RegressionConcurrentOTPReuseAndMaxTenantsBypass(t *testing.T) {
	master, _ := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)
	t.Setenv("MAX_TENANTS", "1")

	otpReq := httptest.NewRequest(http.MethodPost, "/api/auth/register/request-otp",
		strings.NewReader(`{"name":"ownerA","email":"shared-otp@dorm.test","password":"Password123"}`))
	otpReq.RemoteAddr = "198.51.100.40:1234"
	otpRec := httptest.NewRecorder()
	router.ServeHTTP(otpRec, otpReq)
	if otpRec.Code != http.StatusOK {
		t.Fatalf("request-otp status = %d: %s", otpRec.Code, otpRec.Body.String())
	}

	if _, err := master.Exec("UPDATE signup_verifications SET otp_hash = ? WHERE email = ?",
		hashSignupOTP("shared-otp@dorm.test", "777888"), "shared-otp@dorm.test"); err != nil {
		t.Fatal(err)
	}

	const workers = 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	codes := make([]int, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			body := fmt.Sprintf(`{"name":"concurrent_owner_%d","email":"shared-otp@dorm.test","password":"Password123","otp":"777888"}`, idx)
			req := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(body))
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1234", 50+idx)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			codes[idx] = rec.Code
		}(i)
	}
	close(start)
	wg.Wait()

	var superadminCount int
	if err := master.QueryRow("SELECT COUNT(*) FROM admins WHERE role = 'superadmin'").Scan(&superadminCount); err != nil {
		t.Fatal(err)
	}
	if superadminCount != 1 {
		t.Fatalf("expected exactly 1 superadmin from single OTP and MAX_TENANTS=1, got %d (codes=%v)", superadminCount, codes)
	}
}

// TestGate2RegressionUsernameEmailShadowingLoginDoS verifies that public signup
// rejects a username that collides with an existing admin's email or backup_email
// so an attacker cannot shadow an owner's email login.
func TestGate2RegressionUsernameEmailShadowingLoginDoS(t *testing.T) {
	master, _ := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	hash, _ := bcrypt.GenerateFromPassword([]byte("VictimPass123"), bcrypt.MinCost)
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES
		(1, 'victim_owner', ?, 'superadmin', 'victim@dorm.test')`, string(hash)); err != nil {
		t.Fatal(err)
	}

	otpReq := httptest.NewRequest(http.MethodPost, "/api/auth/register/request-otp",
		strings.NewReader(`{"name":"victim@dorm.test","email":"attacker@evil.test","password":"AttackerPass123"}`))
	otpReq.RemoteAddr = "198.51.100.60:1234"
	otpRec := httptest.NewRecorder()
	router.ServeHTTP(otpRec, otpReq)

	if otpRec.Code == http.StatusOK {
		if _, err := master.Exec("UPDATE signup_verifications SET otp_hash = ? WHERE email = ?",
			hashSignupOTP("attacker@evil.test", "123456"), "attacker@evil.test"); err != nil {
			t.Fatal(err)
		}
		regReq := httptest.NewRequest(http.MethodPost, "/api/auth/register",
			strings.NewReader(`{"name":"victim@dorm.test","email":"attacker@evil.test","password":"AttackerPass123","otp":"123456"}`))
		regReq.RemoteAddr = "198.51.100.60:1234"
		regRec := httptest.NewRecorder()
		router.ServeHTTP(regRec, regReq)
	}

	loginReq := httptest.NewRequest(http.MethodPost, "/api/login",
		strings.NewReader(`{"email":"victim@dorm.test","password":"VictimPass123"}`))
	loginReq.RemoteAddr = "198.51.100.61:1234"
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("victim email login failed with status %d (%s) due to username shadowing", loginRec.Code, loginRec.Body.String())
	}
}

// TestGate2RegressionPaidAndPartialBillTampering verifies that PUT, POST, and PATCH
// /api/payments cannot mutate paid bills without audit trails or set paid bill
// amounts below paid_amount.
func TestGate2RegressionPaidAndPartialBillTampering(t *testing.T) {
	_, tenantDB, router, ownerToken, _ := newM3SeededEnv(t)

	if _, err := tenantDB.Exec(`INSERT INTO payments (payment_id, user_id, room_number, amount, paid_amount, month, payment_status, external_id, last_updated) VALUES
		(10, 1, '101', 3500, 3500, '2026-10', 'paid', 'ext-paid-10', '2026-10-01T00:00:00.000000000Z'),
		(11, 1, '101', 4000, 4000, '2026-11', 'paid', 'ext-paid-11', '2026-11-01T00:00:00.000000000Z'),
		(12, 1, '101', 3500, 1000, '2026-12', 'partial', 'ext-part-12', '2026-12-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}

	// 1. PUT /api/payments must reject mutating an already-paid bill.
	putForm := url.Values{
		"payment_id":     {"10"},
		"user_id":        {"1"},
		"amount":         {"1"},
		"rent_fee":       {"1"},
		"water_fee":      {"0"},
		"electric_fee":   {"0"},
		"common_fee":     {"0"},
		"late_fee":       {"0"},
		"appliance_fee":  {"0"},
		"date":           {""},
		"method":         {""},
		"payment_status": {"pending"},
		"paid_amount":    {"0"},
	}
	putReq := httptest.NewRequest(http.MethodPut, "/api/payments", strings.NewReader(putForm.Encode()))
	putReq.Header.Set("Authorization", "Bearer "+ownerToken)
	putReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	if putRec.Code == http.StatusOK {
		t.Errorf("PUT /api/payments unexpectedly allowed tampering a paid bill (status=200)")
	}

	// 2. POST /api/payments on an existing paid bill must not alter its amount.
	postForm := url.Values{
		"user_id":     {"1"},
		"room_number": {"101"},
		"month":       {"2026-11"},
		"amount":      {"5"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(postForm.Encode()))
	postReq.Header.Set("Authorization", "Bearer "+ownerToken)
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)
	var amt11 float64
	_ = tenantDB.QueryRow("SELECT amount FROM payments WHERE payment_id = 11").Scan(&amt11)
	if amt11 != 4000 {
		t.Errorf("POST /api/payments altered paid bill amount from 4000 to %v", amt11)
	}

	// 3. PATCH /api/payments must not lower amount below paid_amount on a partial bill.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/payments", strings.NewReader(`{"payment_id":12,"amount":100}`))
	patchReq.Header.Set("Authorization", "Bearer "+ownerToken)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	router.ServeHTTP(patchRec, patchReq)
	if patchRec.Code == http.StatusOK {
		t.Errorf("PATCH /api/payments allowed setting amount=100 below paid_amount=1000")
	}
}

// TestGate2RegressionCrossTenantMediaDeletionBlocked verifies that one tenant
// cannot delete another tenant's uploaded file by referencing its filename.
func TestGate2RegressionCrossTenantMediaDeletionBlocked(t *testing.T) {
	master, tempDir := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	hash, _ := bcrypt.GenerateFromPassword([]byte("Password123"), bcrypt.MinCost)
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES
		(1, 'owner1', ?, 'superadmin', 'one@dorm.test'),
		(2, 'owner2', ?, 'superadmin', 'two@dorm.test')`, string(hash), string(hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := GetTenantDB(1); err != nil {
		t.Fatal(err)
	}
	t2DB, err := GetTenantDB(2)
	if err != nil {
		t.Fatal(err)
	}
	t2Token, err := issueSessionToken(master, 2, "owner2", "superadmin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(tempDir, "uploads"), 0700); err != nil {
		t.Fatal(err)
	}
	secretFile := "tenant1_secret_slip.png"
	if err := os.WriteFile(filepath.Join(tempDir, "uploads", secretFile), makeMinimalPNGBytes(t), 0600); err != nil {
		t.Fatal(err)
	}
	RecordMediaOwner(master, secretFile, 1)

	userPayload, _ := json.Marshal(map[string]interface{}{
		"first_name":    "Attacker",
		"last_name":     "User",
		"room_number":   "201",
		"status":        "ย้ายออกแล้ว",
		"booking_slips": []string{secretFile},
	})
	createReq := httptest.NewRequest(http.MethodPost, "/api/users", bytes.NewReader(userPayload))
	createReq.Header.Set("Authorization", "Bearer "+t2Token)
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create user status = %d: %s", createRec.Code, createRec.Body.String())
	}
	var uid int
	if err := t2DB.QueryRow("SELECT user_id FROM users LIMIT 1").Scan(&uid); err != nil {
		t.Fatal(err)
	}

	delReq := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/users?id=%d&room_number=201", uid), nil)
	delReq.Header.Set("Authorization", "Bearer "+t2Token)
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, delReq)

	if _, err := os.Stat(filepath.Join(tempDir, "uploads", secretFile)); os.IsNotExist(err) {
		t.Fatalf("Tenant 2 deleted Tenant 1's media file %q via DELETE /api/users", secretFile)
	}
}
