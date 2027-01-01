package handlers

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var canonicalUTCTimestampRegex = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)

func newM3SeededEnv(t *testing.T) (*sql.DB, *sql.DB, http.Handler, string, string) {
	t.Helper()
	master, _ := setupRemediationEnv(t)
	router := newIsolatedDormRouter(t, master)

	// Ensure any background notification worker started during the test completes
	// before setupRemediationEnv closes master DB.
	t.Cleanup(func() {
		lineNotificationWorkerMu.Lock()
		lineNotificationWorkerMu.Unlock()
	})

	hash, _ := bcrypt.GenerateFromPassword([]byte("Password123"), bcrypt.MinCost)
	if _, err := master.Exec(`INSERT INTO admins (id, username, password, role, email, promptpay_id) VALUES
		(1, 'owner', ?, 'superadmin', 'owner@dorm.test', '0812345678'),
		(2, 'dormstaff', ?, 'dorm', 'owner@dorm.test', '')`, string(hash), string(hash)); err != nil {
		t.Fatal(err)
	}

	tenantDB, err := GetTenantDB(1)
	if err != nil {
		t.Fatal(err)
	}

	ownerToken, err := issueSessionToken(master, 1, "owner", "superadmin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dormToken, err := issueSessionToken(master, 2, "dormstaff", "dorm", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	return master, tenantDB, router, ownerToken, dormToken
}

func seedInitialSyncSnapshot(t *testing.T, master *sql.DB, accountID int, payments []map[string]interface{}) {
	t.Helper()
	payloadObj := map[string]interface{}{
		"snapshotID":  "seed-snap-1",
		"accountID":   accountID,
		"rooms":       []interface{}{},
		"tenants":     []interface{}{},
		"payments":    payments,
		"maintenance": []interface{}{},
		"roomTypes":   []interface{}{},
	}
	encoded, err := json.Marshal(payloadObj)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := master.Exec(`INSERT INTO sync_snapshots
		(snapshot_id, account_id, version, payload, checksum, size, device_id, created_at, created_by_admin_id)
		VALUES ('seed-snap-1', ?, 1, ?, 'seedsum', ?, 'ios-seed', ?, ?)`,
		accountID, string(encoded), len(encoded), canonicalUTCTimestamp(), accountID); err != nil {
		t.Fatal(err)
	}
}

func latestSnapshotVersion(t *testing.T, master *sql.DB, accountID int) int {
	t.Helper()
	var version int
	if err := master.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM sync_snapshots WHERE account_id = ?`, accountID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func TestDormRoleRBACPaymentsMaintenancesUsersRooms(t *testing.T) {
	_, tenantDB, router, _, dormToken := newM3SeededEnv(t)

	if _, err := tenantDB.Exec(`INSERT INTO maintenances (id, room_number, issue, status, cost) VALUES (1, '101', 'tap leak', 'รอดำเนินการ', 0)`); err != nil {
		t.Fatal(err)
	}

	// Allowed for "dorm" operational role:
	allowedCases := []struct {
		method string
		path   string
		body   string
		want   int
	}{
		{http.MethodGet, "/api/payments", "", http.StatusOK},
		{http.MethodGet, "/api/maintenances", "", http.StatusOK},
		{http.MethodPost, "/api/maintenances", `{"room_number":"101","issue":"light out"}`, http.StatusCreated},
		{http.MethodPut, "/api/maintenances", `{"id":1,"status":"กำลังติดต่อช่าง","cost":0}`, http.StatusOK},
	}
	for _, tc := range allowedCases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+dormToken)
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("dorm %s %s status = %d, want %d (body=%s)", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}

	// Blocked (403) for "dorm" role:
	blockedCases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/payments", `user_id=1&room_number=101&amount=3500&month=2026-11`},
		{http.MethodPut, "/api/payments", `payment_id=1&amount=3500`},
		{http.MethodPatch, "/api/payments", `{"payment_id":1,"amount":3500}`},
		{http.MethodDelete, "/api/payments?payment_id=1", ""},
		{http.MethodPost, "/api/users", `{"first_name":"A","last_name":"B","room_number":"101","status":"กำลังพักอาศัย"}`},
		{http.MethodPost, "/api/rooms", `{"room_number":"102","room_type":"Standard"}`},
		{http.MethodDelete, "/api/maintenances?id=1", ""},
	}
	for _, tc := range blockedCases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+dormToken)
		if tc.method == http.MethodPost && tc.path == "/api/payments" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("dorm %s %s status = %d, want 403 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestPaymentsAndMaintenancesSyncTimestampsAndOutbox(t *testing.T) {
	master, tenantDB, router, ownerToken, _ := newM3SeededEnv(t)

	if _, err := tenantDB.Exec(`INSERT INTO users (user_id, full_name, room_number, status, line_user_id, external_id)
		VALUES (1, 'Tenant 101', '101', 'กำลังพักอาศัย', 'U_RESIDENT_101', 'tenant-101')`); err != nil {
		t.Fatal(err)
	}
	payExtID := "aaaaaaaa-1111-4111-8111-111111111111"
	if _, err := tenantDB.Exec(`INSERT INTO payments (payment_id, user_id, room_number, amount, month, payment_status, external_id, last_updated)
		VALUES (10, 1, '101', 3500, '2026-11', 'pending', ?, '2026-11-01T00:00:00.000000000Z')`, payExtID); err != nil {
		t.Fatal(err)
	}
	seedInitialSyncSnapshot(t, master, 1, []map[string]interface{}{
		{
			"id":            payExtID,
			"userId":        1,
			"roomNumber":    "101",
			"amount":        3500,
			"month":         "2026-11",
			"paymentStatus": "pending",
			"lastUpdated":   "2026-11-01T00:00:00.000000000Z",
		},
	})

	// 1. POST /api/maintenances queries master.admins without error, writes fixed-width last_updated, publishes snapshot.
	vBefore := latestSnapshotVersion(t, master, 1)
	postMaintReq := httptest.NewRequest(http.MethodPost, "/api/maintenances", strings.NewReader(`{"room_number":"101","issue":"AC broken"}`))
	postMaintReq.Header.Set("Authorization", "Bearer "+ownerToken)
	postMaintReq.Header.Set("Content-Type", "application/json")
	postMaintRec := httptest.NewRecorder()
	router.ServeHTTP(postMaintRec, postMaintReq)
	if postMaintRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/maintenances status = %d, want 201 (body=%s)", postMaintRec.Code, postMaintRec.Body.String())
	}

	var maintID int
	var maintUpdated string
	if err := tenantDB.QueryRow(`SELECT id, last_updated FROM maintenances ORDER BY id DESC LIMIT 1`).Scan(&maintID, &maintUpdated); err != nil {
		t.Fatal(err)
	}
	if !canonicalUTCTimestampRegex.MatchString(maintUpdated) {
		t.Fatalf("POST /api/maintenances last_updated = %q, want fixed-width UTC", maintUpdated)
	}
	vAfterPostMaint := latestSnapshotVersion(t, master, 1)
	if vAfterPostMaint <= vBefore {
		t.Fatalf("POST /api/maintenances did not publish snapshot: before=%d after=%d", vBefore, vAfterPostMaint)
	}

	// 2. PUT /api/maintenances (JSON) updates last_updated, enqueues outbox, publishes snapshot.
	putMaintJSON := fmt.Sprintf(`{"id":%d,"status":"กำลังติดต่อช่าง","cost":0}`, maintID)
	putMaintReq := httptest.NewRequest(http.MethodPut, "/api/maintenances", strings.NewReader(putMaintJSON))
	putMaintReq.Header.Set("Authorization", "Bearer "+ownerToken)
	putMaintReq.Header.Set("Content-Type", "application/json")
	putMaintRec := httptest.NewRecorder()
	router.ServeHTTP(putMaintRec, putMaintReq)
	if putMaintRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/maintenances (JSON) status = %d, want 200 (body=%s)", putMaintRec.Code, putMaintRec.Body.String())
	}
	var maintUpdated2 string
	if err := tenantDB.QueryRow(`SELECT last_updated FROM maintenances WHERE id = ?`, maintID).Scan(&maintUpdated2); err != nil {
		t.Fatal(err)
	}
	if !canonicalUTCTimestampRegex.MatchString(maintUpdated2) {
		t.Fatalf("PUT /api/maintenances last_updated = %q, want fixed-width UTC", maintUpdated2)
	}
	vAfterPutMaintJSON := latestSnapshotVersion(t, master, 1)
	if vAfterPutMaintJSON <= vAfterPostMaint {
		t.Fatalf("PUT /api/maintenances (JSON) did not publish snapshot: before=%d after=%d", vAfterPostMaint, vAfterPutMaintJSON)
	}
	var outboxCount int
	if err := master.QueryRow(`SELECT COUNT(*) FROM line_notification_outbox WHERE account_id = 1 AND maintenance_status = 'กำลังติดต่อช่าง'`).Scan(&outboxCount); err != nil || outboxCount != 1 {
		t.Fatalf("outbox count after JSON status change = %d, err=%v (want 1)", outboxCount, err)
	}

	// 3. PUT /api/maintenances (multipart) updates last_updated, enqueues outbox, publishes snapshot.
	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	_ = mw.WriteField("id", fmt.Sprintf("%d", maintID))
	_ = mw.WriteField("status", "กำลังซ่อม")
	_ = mw.WriteField("cost", "0")
	_ = mw.Close()

	putMaintMPReq := httptest.NewRequest(http.MethodPut, "/api/maintenances", &mpBody)
	putMaintMPReq.Header.Set("Authorization", "Bearer "+ownerToken)
	putMaintMPReq.Header.Set("Content-Type", mw.FormDataContentType())
	putMaintMPRec := httptest.NewRecorder()
	router.ServeHTTP(putMaintMPRec, putMaintMPReq)
	if putMaintMPRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/maintenances (multipart) status = %d, want 200 (body=%s)", putMaintMPRec.Code, putMaintMPRec.Body.String())
	}
	if err := master.QueryRow(`SELECT COUNT(*) FROM line_notification_outbox WHERE account_id = 1 AND maintenance_status = 'กำลังซ่อม'`).Scan(&outboxCount); err != nil || outboxCount != 1 {
		t.Fatalf("outbox count after multipart status change = %d, err=%v (want 1)", outboxCount, err)
	}
	vAfterPutMaintMP := latestSnapshotVersion(t, master, 1)
	if vAfterPutMaintMP <= vAfterPutMaintJSON {
		t.Fatalf("PUT /api/maintenances (multipart) did not publish snapshot: before=%d after=%d", vAfterPutMaintJSON, vAfterPutMaintMP)
	}

	// Wait for the background ProcessPendingLineNotifications goroutines spawned by
	// the two PUT /api/maintenances calls to finish touching master before t.Cleanup closes it.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var pendingWithZeroAttempts int
		if err := master.QueryRow(`SELECT COUNT(*) FROM line_notification_outbox WHERE account_id = 1 AND attempts = 0`).Scan(&pendingWithZeroAttempts); err == nil && pendingWithZeroAttempts == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 4. POST /api/payments (existing bill) updates fixed-width last_updated and publishes snapshot.
	form := url.Values{
		"user_id":        {"1"},
		"room_number":    {"101"},
		"month":          {"2026-11"},
		"amount":         {"3600"},
		"payment_status": {"pending"},
	}
	postPayReq := httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(form.Encode()))
	postPayReq.Header.Set("Authorization", "Bearer "+ownerToken)
	postPayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postPayRec := httptest.NewRecorder()
	router.ServeHTTP(postPayRec, postPayReq)
	if postPayRec.Code != http.StatusOK {
		t.Fatalf("POST /api/payments (existing) status = %d, want 200 (body=%s)", postPayRec.Code, postPayRec.Body.String())
	}
	var payUpdated1 string
	if err := tenantDB.QueryRow(`SELECT last_updated FROM payments WHERE payment_id = 10`).Scan(&payUpdated1); err != nil {
		t.Fatal(err)
	}
	if !canonicalUTCTimestampRegex.MatchString(payUpdated1) {
		t.Fatalf("POST /api/payments last_updated = %q, want fixed-width UTC", payUpdated1)
	}
	vAfterPostPay := latestSnapshotVersion(t, master, 1)
	if vAfterPostPay <= vAfterPutMaintMP {
		t.Fatalf("POST /api/payments did not publish snapshot: before=%d after=%d", vAfterPutMaintMP, vAfterPostPay)
	}

	// 5. PUT /api/payments updates fixed-width last_updated and publishes snapshot.
	putForm := url.Values{
		"payment_id":     {"10"},
		"user_id":        {"1"},
		"amount":         {"3700"},
		"rent_fee":       {"3700"},
		"water_fee":      {"0"},
		"electric_fee":   {"0"},
		"common_fee":     {"0"},
		"late_fee":       {"0"},
		"appliance_fee":  {"0"},
		"date":           {"2026-11-15"},
		"method":         {"โอนเงิน"},
		"payment_status": {"partial"},
		"paid_amount":    {"1000"},
	}
	putPayReq := httptest.NewRequest(http.MethodPut, "/api/payments", strings.NewReader(putForm.Encode()))
	putPayReq.Header.Set("Authorization", "Bearer "+ownerToken)
	putPayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	putPayRec := httptest.NewRecorder()
	router.ServeHTTP(putPayRec, putPayReq)
	if putPayRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/payments status = %d, want 200 (body=%s)", putPayRec.Code, putPayRec.Body.String())
	}
	var payUpdated2 string
	if err := tenantDB.QueryRow(`SELECT last_updated FROM payments WHERE payment_id = 10`).Scan(&payUpdated2); err != nil {
		t.Fatal(err)
	}
	if !canonicalUTCTimestampRegex.MatchString(payUpdated2) {
		t.Fatalf("PUT /api/payments last_updated = %q, want fixed-width UTC", payUpdated2)
	}
	vAfterPutPay := latestSnapshotVersion(t, master, 1)
	if vAfterPutPay <= vAfterPostPay {
		t.Fatalf("PUT /api/payments did not publish snapshot: before=%d after=%d", vAfterPostPay, vAfterPutPay)
	}
}

func TestPaymentIntegrityAndLedgerActionsByExternalID(t *testing.T) {
	master, tenantDB, router, ownerToken, _ := newM3SeededEnv(t)

	paidExtID := "bbbbbbbb-2222-4222-8222-222222222222"
	pendingExtID := "cccccccc-3333-4333-8333-333333333333"
	voidExtID := "dddddddd-4444-4444-8444-444444444444"

	if _, err := tenantDB.Exec(`INSERT INTO payments (payment_id, user_id, room_number, amount, paid_amount, month, payment_status, external_id, last_updated) VALUES
		(21, 1, '101', 3500, 3500, '2026-10', 'paid', ?, '2026-10-01T00:00:00.000000000Z'),
		(22, 1, '101', 3500, 1000, '2026-11', 'partial', ?, '2026-11-01T00:00:00.000000000Z'),
		(23, 1, '101', 3500, 0, '2026-12', 'pending', ?, '2026-12-01T00:00:00.000000000Z')`,
		paidExtID, pendingExtID, voidExtID); err != nil {
		t.Fatal(err)
	}
	seedInitialSyncSnapshot(t, master, 1, []map[string]interface{}{
		{"id": paidExtID, "userId": 1, "roomNumber": "101", "amount": 3500, "paidAmount": 3500, "month": "2026-10", "paymentStatus": "paid", "lastUpdated": "2026-10-01T00:00:00.000000000Z"},
		{"id": pendingExtID, "userId": 1, "roomNumber": "101", "amount": 3500, "paidAmount": 1000, "month": "2026-11", "paymentStatus": "partial", "lastUpdated": "2026-11-01T00:00:00.000000000Z"},
		{"id": voidExtID, "userId": 1, "roomNumber": "101", "amount": 3500, "paidAmount": 0, "month": "2026-12", "paymentStatus": "pending", "lastUpdated": "2026-12-01T00:00:00.000000000Z"},
	})

	// 1. DELETE on paid bill returns 400.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/payments?payment_id=21", nil)
	delReq.Header.Set("Authorization", "Bearer "+ownerToken)
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusBadRequest {
		t.Fatalf("DELETE paid bill status = %d, want 400 (body=%s)", delRec.Code, delRec.Body.String())
	}

	// 2. PATCH amount edit on paid bill returns 400.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/payments", strings.NewReader(`{"payment_id":21,"amount":100}`))
	patchReq.Header.Set("Authorization", "Bearer "+ownerToken)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	router.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH amount on paid bill status = %d, want 400 (body=%s)", patchRec.Code, patchRec.Body.String())
	}

	// 3. POST existing pending bill with payment_status=paid but NO slip and NO valid paid_amount does NOT force paid.
	postForm := url.Values{
		"user_id":        {"1"},
		"room_number":    {"101"},
		"month":          {"2026-12"},
		"payment_status": {"paid"},
		"paid_amount":    {"0"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(postForm.Encode()))
	postReq.Header.Set("Authorization", "Bearer "+ownerToken)
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	router.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST existing bill status = %d, want 200 (body=%s)", postRec.Code, postRec.Body.String())
	}
	var st23 string
	if err := tenantDB.QueryRow(`SELECT payment_status FROM payments WHERE payment_id = 23`).Scan(&st23); err != nil {
		t.Fatal(err)
	}
	if st23 == "paid" {
		t.Fatalf("POST existing bill forced status to 'paid' without slip or valid paid_amount")
	}

	// 4. /api/payments/adjust rejects new_amount < paid_amount (case-insensitive UUID).
	badAdjReq := httptest.NewRequest(http.MethodPost, "/api/payments/adjust",
		strings.NewReader(fmt.Sprintf(`{"external_id":%q,"new_amount":500,"reason":"too low"}`, strings.ToUpper(pendingExtID))))
	badAdjReq.Header.Set("Authorization", "Bearer "+ownerToken)
	badAdjReq.Header.Set("Content-Type", "application/json")
	badAdjRec := httptest.NewRecorder()
	router.ServeHTTP(badAdjRec, badAdjReq)
	if badAdjRec.Code != http.StatusBadRequest {
		t.Fatalf("adjust below paid_amount status = %d, want 400 (body=%s)", badAdjRec.Code, badAdjRec.Body.String())
	}

	// 5. /api/payments/adjust succeeds with uppercase external_id, writes financial_audits, updates last_updated, publishes snapshot.
	vBefore := latestSnapshotVersion(t, master, 1)
	adjReq := httptest.NewRequest(http.MethodPost, "/api/payments/adjust",
		strings.NewReader(fmt.Sprintf(`{"external_id":%q,"new_amount":4200,"reason":"water adjustment"}`, strings.ToUpper(pendingExtID))))
	adjReq.Header.Set("Authorization", "Bearer "+ownerToken)
	adjReq.Header.Set("Content-Type", "application/json")
	adjRec := httptest.NewRecorder()
	router.ServeHTTP(adjRec, adjReq)
	if adjRec.Code != http.StatusOK {
		t.Fatalf("adjust by external_id status = %d, want 200 (body=%s)", adjRec.Code, adjRec.Body.String())
	}
	var adjAmt float64
	var adjUpdated string
	if err := tenantDB.QueryRow(`SELECT amount, last_updated FROM payments WHERE payment_id = 22`).Scan(&adjAmt, &adjUpdated); err != nil {
		t.Fatal(err)
	}
	if adjAmt != 4200 || !canonicalUTCTimestampRegex.MatchString(adjUpdated) {
		t.Fatalf("after adjust: amount=%v last_updated=%q", adjAmt, adjUpdated)
	}
	vAfterAdj := latestSnapshotVersion(t, master, 1)
	if vAfterAdj <= vBefore {
		t.Fatalf("adjust did not publish snapshot: before=%d after=%d", vBefore, vAfterAdj)
	}

	// 6. /api/payments/void by uppercase external_id.
	voidReq := httptest.NewRequest(http.MethodPost, "/api/payments/void",
		strings.NewReader(fmt.Sprintf(`{"external_id":%q,"reason":"duplicate"}`, strings.ToUpper(voidExtID))))
	voidReq.Header.Set("Authorization", "Bearer "+ownerToken)
	voidReq.Header.Set("Content-Type", "application/json")
	voidRec := httptest.NewRecorder()
	router.ServeHTTP(voidRec, voidReq)
	if voidRec.Code != http.StatusOK {
		t.Fatalf("void by external_id status = %d, want 200 (body=%s)", voidRec.Code, voidRec.Body.String())
	}
	var voidStatus string
	if err := tenantDB.QueryRow(`SELECT payment_status FROM payments WHERE payment_id = 23`).Scan(&voidStatus); err != nil || voidStatus != "voided" {
		t.Fatalf("void status = %q, err=%v (want voided)", voidStatus, err)
	}
	vAfterVoid := latestSnapshotVersion(t, master, 1)
	if vAfterVoid <= vAfterAdj {
		t.Fatalf("void did not publish snapshot: before=%d after=%d", vAfterAdj, vAfterVoid)
	}

	// 7. /api/payments/refund by uppercase external_id on paid bill.
	refundReq := httptest.NewRequest(http.MethodPost, "/api/payments/refund",
		strings.NewReader(fmt.Sprintf(`{"external_id":%q,"reason":"overcharged"}`, strings.ToUpper(paidExtID))))
	refundReq.Header.Set("Authorization", "Bearer "+ownerToken)
	refundReq.Header.Set("Content-Type", "application/json")
	refundRec := httptest.NewRecorder()
	router.ServeHTTP(refundRec, refundReq)
	if refundRec.Code != http.StatusOK {
		t.Fatalf("refund by external_id status = %d, want 200 (body=%s)", refundRec.Code, refundRec.Body.String())
	}
	var refundStatus string
	if err := tenantDB.QueryRow(`SELECT payment_status FROM payments WHERE payment_id = 21`).Scan(&refundStatus); err != nil || refundStatus != "refunded" {
		t.Fatalf("refund status = %q, err=%v (want refunded)", refundStatus, err)
	}
	vAfterRefund := latestSnapshotVersion(t, master, 1)
	if vAfterRefund <= vAfterVoid {
		t.Fatalf("refund did not publish snapshot: before=%d after=%d", vAfterVoid, vAfterRefund)
	}

	var auditCount int
	if err := tenantDB.QueryRow(`SELECT COUNT(*) FROM financial_audits WHERE action_type IN ('ADJUST','VOID','REFUND')`).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatalf("financial_audits count = %d, err=%v (want 3)", auditCount, err)
	}
}

func TestTimestampSubsecondOrderingAndSnapshotValidation(t *testing.T) {
	master, tenantDB, _, _, _ := newM3SeededEnv(t)

	// Sub-second timestamp (2026-11-24T12:00:00.500000000Z) is newer than whole-second (2026-11-24T12:00:00Z),
	// even though '.' < 'Z' in ASCII lexicographical order.
	newerTS := "2026-11-24T12:00:00.500000000Z"
	olderTS := "2026-11-24T12:00:00Z"

	norm := normalizePaymentSnapshots([]linePaymentSnapshot{
		{ID: "pay-1", UserID: 1, RoomNumber: "101", Month: "2026-11", Amount: 3500, PaymentStatus: "pending", LastUpdated: olderTS},
		{ID: "pay-1", UserID: 1, RoomNumber: "101", Month: "2026-11", Amount: 3500, PaymentStatus: "paid", LastUpdated: newerTS},
	})
	if len(norm) != 1 || norm[0].PaymentStatus != "paid" || norm[0].LastUpdated != newerTS {
		t.Fatalf("normalizePaymentSnapshots picked wrong item: %+v", norm)
	}
	// Reverse order: older arrives second and must NOT overwrite newer.
	normRev := normalizePaymentSnapshots([]linePaymentSnapshot{
		{ID: "pay-1", UserID: 1, RoomNumber: "101", Month: "2026-11", Amount: 3500, PaymentStatus: "paid", LastUpdated: newerTS},
		{ID: "pay-1", UserID: 1, RoomNumber: "101", Month: "2026-11", Amount: 3500, PaymentStatus: "pending", LastUpdated: olderTS},
	})
	if len(normRev) != 1 || normRev[0].PaymentStatus != "paid" || normRev[0].LastUpdated != newerTS {
		t.Fatalf("normalizePaymentSnapshots (reversed) picked wrong item: %+v", normRev)
	}

	// Materialize: older in DB, newer arrives -> updates to paid + newerTS.
	snap1 := lineSyncEnvelope{
		SnapshotID: "snap-old",
		AccountID:  1,
		Payments: []linePaymentSnapshot{{
			ID: "pay-subsec", UserID: 1, RoomNumber: "101", Month: "2026-11", Amount: 3500, PaymentStatus: "pending", LastUpdated: olderTS,
		}},
	}
	if err := materializeLineSnapshotIntoWithNotifier(master, tenantDB, 1, snap1, nil); err != nil {
		t.Fatal(err)
	}
	snap2 := lineSyncEnvelope{
		SnapshotID: "snap-new",
		AccountID:  1,
		Payments: []linePaymentSnapshot{{
			ID: "pay-subsec", UserID: 1, RoomNumber: "101", Month: "2026-11", Amount: 3500, PaymentStatus: "paid", LastUpdated: newerTS,
		}},
	}
	if err := materializeLineSnapshotIntoWithNotifier(master, tenantDB, 1, snap2, nil); err != nil {
		t.Fatal(err)
	}
	var dbStatus, dbTS string
	if err := tenantDB.QueryRow(`SELECT payment_status, last_updated FROM payments WHERE external_id = 'pay-subsec'`).Scan(&dbStatus, &dbTS); err != nil {
		t.Fatal(err)
	}
	if dbStatus != "paid" || dbTS != newerTS {
		t.Fatalf("newer sub-second snapshot did not win: status=%q ts=%q", dbStatus, dbTS)
	}

	// Stale whole-second snapshot arriving later must NOT downgrade newer sub-second DB state.
	if err := materializeLineSnapshotIntoWithNotifier(master, tenantDB, 1, snap1, nil); err != nil {
		t.Fatal(err)
	}
	if err := tenantDB.QueryRow(`SELECT payment_status, last_updated FROM payments WHERE external_id = 'pay-subsec'`).Scan(&dbStatus, &dbTS); err != nil {
		t.Fatal(err)
	}
	if dbStatus != "paid" || dbTS != newerTS {
		t.Fatalf("older whole-second snapshot overwrote newer sub-second state: status=%q ts=%q", dbStatus, dbTS)
	}

	// validateLineSnapshotForPush: allows empty-array minimal push, rejects empty ID inside non-empty operational arrays.
	if err := validateLineSnapshotForPush(1, []byte(`{"snapshotID":"","accountID":1,"rooms":[],"tenants":[],"payments":[],"maintenance":[],"roomTypes":[]}`)); err != nil {
		t.Fatalf("minimal empty-array push unexpectedly rejected: %v", err)
	}
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"empty room id", `{"snapshotID":"s1","accountID":1,"rooms":[{"id":"","roomNumber":"101"}]}`},
		{"empty tenant id", `{"snapshotID":"s1","accountID":1,"tenants":[{"id":"","roomNumber":"101"}]}`},
		{"empty payment id", `{"snapshotID":"s1","accountID":1,"payments":[{"id":"","roomNumber":"101","amount":100}]}`},
		{"empty maintenance id", `{"snapshotID":"s1","accountID":1,"maintenance":[{"id":"","roomNumber":"101","issue":"leak"}]}`},
		{"empty roomType id", `{"snapshotID":"s1","accountID":1,"roomTypes":[{"id":"","name":"Std"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateLineSnapshotForPush(1, []byte(tc.payload)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMaintenanceStatusStepOrderAndFailedSlipBubble(t *testing.T) {
	if got := maintenanceStatusStep("รอตรวจสอบชำระเงิน"); got != 3 {
		t.Fatalf("maintenanceStatusStep(รอตรวจสอบชำระเงิน) = %d, want 3", got)
	}
	if got := maintenanceStatusStep("กำลังซ่อม"); got != 4 {
		t.Fatalf("maintenanceStatusStep(กำลังซ่อม) = %d, want 4", got)
	}

	master, tenantDB, _, _, _ := newM3SeededEnv(t)

	// Configure LINE credentials for webhook signature & reply test, restoring after test.
	lineConfigMu.Lock()
	prevToken, prevSecret := lineChannelAccessToken, lineChannelSecret
	lineChannelAccessToken = "test-line-token"
	lineChannelSecret = "test-line-secret"
	lineConfigMu.Unlock()
	t.Cleanup(func() {
		lineConfigMu.Lock()
		lineChannelAccessToken = prevToken
		lineChannelSecret = prevSecret
		lineConfigMu.Unlock()
	})

	if err := os.MkdirAll("uploads", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec(`INSERT INTO users (user_id, full_name, room_number, status, line_user_id, bot_state, external_id)
		VALUES (1, 'Resident 101', '101', 'กำลังพักอาศัย', 'U_SLIP_TEST', 'slip', 'tenant-slip')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec(`INSERT INTO payments (payment_id, user_id, room_number, amount, paid_amount, month, payment_status, external_id)
		VALUES (50, 1, '101', 3500, 0, '2026-11', 'pending', 'pay-slip-50')`); err != nil {
		t.Fatal(err)
	}
	if _, err := master.Exec(`INSERT INTO line_links (line_user_id, account_id, tenant_id, status) VALUES ('U_SLIP_TEST', 1, 'tenant-slip', 'linked')`); err != nil {
		t.Fatal(err)
	}
	seedInitialSyncSnapshot(t, master, 1, []map[string]interface{}{
		{"id": "pay-slip-50", "userId": 1, "roomNumber": "101", "amount": 3500, "paidAmount": 0, "month": "2026-11", "paymentStatus": "pending"},
	})

	pngNoQR := makeMinimalPNGBytes(t)
	var mu sync.Mutex
	var capturedReplies []string

	prevTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api-data.line.me" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(pngNoQR)),
				Header:     make(http.Header),
			}, nil
		}
		if r.URL.Host == "api.line.me" {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			capturedReplies = append(capturedReplies, string(b))
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{}`)),
				Header:     make(http.Header),
			}, nil
		}
		return prevTransport.RoundTrip(r)
	})
	t.Cleanup(func() { http.DefaultTransport = prevTransport })

	webhookPayload := `{"events":[{"type":"message","replyToken":"reply-123","source":{"userId":"U_SLIP_TEST"},"message":{"id":"msg999","type":"image"}}]}`
	mac := hmac.New(sha256.New, []byte("test-line-secret"))
	_, _ = mac.Write([]byte(webhookPayload))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, "/api/webhook/line", strings.NewReader(webhookPayload))
	req.Header.Set("X-Line-Signature", sig)
	rec := httptest.NewRecorder()
	HandleLineWebhook(master)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("webhook status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	mu.Lock()
	allReplies := strings.Join(capturedReplies, "\n")
	mu.Unlock()
	if allReplies == "" {
		t.Fatal("expected LINE reply payload to be captured")
	}
	if strings.Contains(allReplies, `"RECEIPT"`) || strings.Contains(allReplies, "ใบเสร็จรับเงิน") {
		t.Fatalf("failed slip verification sent a RECEIPT bubble: %s", allReplies)
	}
	if !strings.Contains(allReplies, "PENDING VERIFICATION") {
		t.Fatalf("failed slip verification missing PENDING VERIFICATION bubble: %s", allReplies)
	}

	var payStatus string
	if err := tenantDB.QueryRow(`SELECT payment_status FROM payments WHERE payment_id = 50`).Scan(&payStatus); err != nil {
		t.Fatal(err)
	}
	if payStatus != "checking" {
		t.Fatalf("payment_status after failed slip = %q, want checking", payStatus)
	}
	_ = os.RemoveAll("uploads")
}

func TestLookupPaymentLineUserIDDoesNotLeakToMovedOutResident(t *testing.T) {
	_, tenantDB, _, _, _ := newM3SeededEnv(t)

	if _, err := tenantDB.Exec(`INSERT INTO users (user_id, full_name, room_number, status, line_user_id) VALUES
		(10, 'Former Tenant', '101', 'ย้ายออกแล้ว', 'U_MOVED_OUT')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec(`INSERT INTO payments (payment_id, user_id, room_number, amount, month, payment_status) VALUES
		(100, 10, '101', 3500, '2026-10', 'paid'),
		(101, 999, '101', 3500, '2026-11', 'paid')`); err != nil {
		t.Fatal(err)
	}

	// Neither the former tenant's bill nor an orphaned room-101 bill may resolve to U_MOVED_OUT.
	for _, pid := range []int{100, 101} {
		_, _, _, _, lineUserID, err := lookupPaymentLineUserID(tenantDB, pid)
		if err != nil {
			t.Fatalf("lookupPaymentLineUserID(%d) error: %v", pid, err)
		}
		if lineUserID != "" {
			t.Fatalf("lookupPaymentLineUserID(%d) leaked moved-out line_user_id %q", pid, lineUserID)
		}
	}

	// Add an active resident in room 101 and verify active resident's own bill resolves to U_ACTIVE,
	// while the former resident's bill (user_id=10) still does not trigger a receipt to U_ACTIVE.
	if _, err := tenantDB.Exec(`INSERT INTO users (user_id, full_name, room_number, status, line_user_id) VALUES
		(11, 'Active Tenant', '101', 'กำลังพักอาศัย', 'U_ACTIVE')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec(`INSERT INTO payments (payment_id, user_id, room_number, amount, month, payment_status) VALUES
		(102, 11, '101', 3500, '2026-12', 'paid')`); err != nil {
		t.Fatal(err)
	}

	_, _, _, _, formerLineID, err := lookupPaymentLineUserID(tenantDB, 100)
	if err != nil {
		t.Fatal(err)
	}
	if formerLineID != "" {
		t.Fatalf("former tenant bill (100) resolved to %q, want empty", formerLineID)
	}

	_, _, _, _, activeLineID, err := lookupPaymentLineUserID(tenantDB, 102)
	if err != nil {
		t.Fatal(err)
	}
	if activeLineID != "U_ACTIVE" {
		t.Fatalf("active tenant bill (102) resolved to %q, want U_ACTIVE", activeLineID)
	}
}
