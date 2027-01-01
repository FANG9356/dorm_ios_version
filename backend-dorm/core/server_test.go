package core

import (
	"context"
	"database/sql"
	"dorm_os/handlers"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestServicesHtmlExists(t *testing.T) {
	servicesPath := filepath.Join("..", "public", "services.html")
	info, err := os.Stat(servicesPath)
	if err != nil {
		t.Fatalf("services.html not found: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("services.html is empty")
	}
}

func TestInitializeDatabaseEnforcesOnePasswordResetPerEmail(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "master.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err = db.Exec(`
		CREATE TABLE password_resets (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT, token TEXT, expires_at DATETIME);
		INSERT INTO password_resets (email, token, expires_at) VALUES
			('PERSON@example.test', '111111', '2099-01-01T00:00:00Z'),
			('person@example.test', '222222', '2099-01-01T00:00:00Z');
	`); err != nil {
		t.Fatal(err)
	}

	InitializeDatabase(db)

	var count int
	if err = db.QueryRow("SELECT COUNT(*) FROM password_resets WHERE LOWER(email) = 'person@example.test'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("legacy duplicate count = %d, want 1", count)
	}
	if _, err = db.Exec("INSERT INTO password_resets (email, token, expires_at) VALUES ('Person@example.test', '333333', '2099-01-01T00:00:00Z')"); err == nil {
		t.Fatal("case-insensitive duplicate OTP was accepted")
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO password_resets (email, token, expires_at) VALUES ('person@example.test', '444444', '2099-01-01T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT COUNT(*) FROM password_resets WHERE LOWER(email) = 'person@example.test'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("OTP count after replace = %d, want 1", count)
	}
}

func TestSystemResetHandlerMethodGuardAndTenantScopedCleanup(t *testing.T) {
	tempDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tempDir); err != nil {
		t.Fatal(err)
	}
	handlers.CloseAllTenantDBs()
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	t.Cleanup(handlers.CloseAllTenantDBs)

	db, err := sql.Open("sqlite3", filepath.Join(tempDir, "master.db")+"?_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	InitializeDatabase(db)
	handlers.InitializeLineIntegration(db)

	if _, err := db.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES
		(1, 'owner1', 'h', 'superadmin', 'one@dorm.test'),
		(2, 'owner2', 'h', 'superadmin', 'two@dorm.test')`); err != nil {
		t.Fatal(err)
	}

	tenant1, err := handlers.GetTenantDB(1)
	if err != nil {
		t.Fatal(err)
	}
	tenant2, err := handlers.GetTenantDB(2)
	if err != nil {
		t.Fatal(err)
	}

	seedTenant := func(tdb *sql.DB, room string) {
		t.Helper()
		for _, stmt := range []string{
			`INSERT INTO users (user_id, full_name, room_number, status) VALUES (1, 'Resident', '` + room + `', 'กำลังพักอาศัย')`,
			`INSERT INTO rooms (room_number, room_type) VALUES ('` + room + `', 'Standard')`,
			`INSERT INTO room_types (name, price) VALUES ('Standard', 3500)`,
			`INSERT INTO payments (user_id, room_number, amount, month, payment_status) VALUES (1, '` + room + `', 3500, '2026-11', 'pending')`,
			`INSERT INTO maintenances (room_number, issue, status) VALUES ('` + room + `', 'leak', 'รอดำเนินการ')`,
			`INSERT INTO deposit_refunds (user_id, room_number, original_deposit, cleaning_fee, damage_fee, net_refund, refund_date) VALUES (1, '` + room + `', 3500, 0, 0, 3500, '2026-11-01')`,
			`INSERT INTO room_conditions (user_id, room_number, image_path, uploaded_at) VALUES (1, '` + room + `', 'cond.jpg', '2026-11-01')`,
			`INSERT INTO financial_audits (payment_id, action_type, actor, reason, previous_amount, new_amount, previous_status, new_status, created_at) VALUES (1, 'ADJUST', 'owner', 'test', 3000, 3500, 'pending', 'pending', '2026-11-01')`,
			`INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Create', 'seed', '2026-11-01')`,
		} {
			if _, execErr := tdb.Exec(stmt); execErr != nil {
				t.Fatalf("seed tenant stmt failed (%s): %v", stmt, execErr)
			}
		}
	}
	seedTenant(tenant1, "101")
	seedTenant(tenant2, "201")

	for _, stmt := range []string{
		`INSERT INTO sync_snapshots (snapshot_id, account_id, version, payload, checksum, size, device_id, created_at, created_by_admin_id) VALUES
			('s1', 1, 1, '{}', 'c1', 2, 'dev1', '2026-11-01T00:00:00Z', 1),
			('s2', 2, 1, '{}', 'c2', 2, 'dev2', '2026-11-01T00:00:00Z', 2)`,
		`INSERT INTO line_links (line_user_id, account_id, tenant_id, status) VALUES
			('U1', 1, 't1', 'linked'),
			('U2', 2, 't2', 'linked')`,
		`INSERT INTO line_delivery_logs (account_id, tenant_id, payment_id, status, detail, created_at) VALUES
			(1, 't1', 'p1', 'sent', '', '2026-11-01T00:00:00Z'),
			(2, 't2', 'p2', 'sent', '', '2026-11-01T00:00:00Z')`,
		`INSERT INTO line_notification_outbox (event_key, account_id, line_user_id, room_number, issue, maintenance_status, status, next_attempt_at, created_at) VALUES
			('k1', 1, 'U1', '101', 'leak', 'รอดำเนินการ', 'pending', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
			('k2', 2, 'U2', '201', 'leak', 'รอดำเนินการ', 'pending', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z')`,
		`INSERT INTO media_objects (filename, account_id, created_at) VALUES
			('m1.jpg', 1, '2026-11-01T00:00:00Z'),
			('m2.jpg', 2, '2026-11-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed master stmt failed: %v", err)
		}
	}

	handler := systemResetHandler(db)

	// 1. GET returns 405 Method Not Allowed.
	getReq := httptest.NewRequest(http.MethodGet, "/api/system/reset", nil)
	getReq = getReq.WithContext(context.WithValue(context.WithValue(getReq.Context(), "admin_id", 1), "admin_role", "superadmin"))
	getRec := httptest.NewRecorder()
	handler(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/system/reset status = %d, want 405", getRec.Code)
	}

	// 2. Non-superadmin POST returns 403 Forbidden.
	staffReq := httptest.NewRequest(http.MethodPost, "/api/system/reset", nil)
	staffReq = staffReq.WithContext(context.WithValue(context.WithValue(staffReq.Context(), "admin_id", 1), "admin_role", "admin"))
	staffRec := httptest.NewRecorder()
	handler(staffRec, staffReq)
	if staffRec.Code != http.StatusForbidden {
		t.Fatalf("non-superadmin POST /api/system/reset status = %d, want 403", staffRec.Code)
	}

	// 3. Superadmin POST for account 1 clears tenant 1 tables + master rows for account 1 only.
	postReq := httptest.NewRequest(http.MethodPost, "/api/system/reset", nil)
	postReq = postReq.WithContext(context.WithValue(context.WithValue(postReq.Context(), "admin_id", 1), "admin_role", "superadmin"))
	postRec := httptest.NewRecorder()
	handler(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/system/reset status = %d, want 200 (body=%s)", postRec.Code, postRec.Body.String())
	}

	for _, table := range []string{"payments", "users", "rooms", "room_types", "deposit_refunds", "room_conditions", "maintenances", "financial_audits"} {
		var c1, c2 int
		if err := tenant1.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&c1); err != nil {
			t.Fatal(err)
		}
		if err := tenant2.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&c2); err != nil {
			t.Fatal(err)
		}
		if c1 != 0 {
			t.Fatalf("tenant1 %s count = %d, want 0", table, c1)
		}
		if c2 != 1 {
			t.Fatalf("tenant2 %s count = %d, want 1 (untouched)", table, c2)
		}
	}

	var resetLogCount int
	if err := tenant1.QueryRow("SELECT COUNT(*) FROM system_logs WHERE action_type = 'System Reset'").Scan(&resetLogCount); err != nil || resetLogCount != 1 {
		t.Fatalf("tenant1 System Reset log count = %d, err=%v (want 1)", resetLogCount, err)
	}

	for _, masterTable := range []string{"sync_snapshots", "line_links", "line_delivery_logs", "line_notification_outbox", "media_objects"} {
		var c1, c2 int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + masterTable + " WHERE account_id = 1").Scan(&c1); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow("SELECT COUNT(*) FROM " + masterTable + " WHERE account_id = 2").Scan(&c2); err != nil {
			t.Fatal(err)
		}
		if c1 != 0 {
			t.Fatalf("master %s for account 1 = %d, want 0", masterTable, c1)
		}
		if c2 != 1 {
			t.Fatalf("master %s for account 2 = %d, want 1 (untouched)", masterTable, c2)
		}
	}
}
