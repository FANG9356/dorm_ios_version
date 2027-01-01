package handlers

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type tenantDBEntry struct {
	db       *sql.DB
	lastUsed time.Time
}

const (
	defaultMaxOpenTenantDBs = 64
	defaultTenantDBIdleTTL  = 15 * time.Minute
)

var (
	tenantDBs = make(map[int]*tenantDBEntry)
	dbMutex   sync.Mutex
)

func maxOpenTenantDBs() int {
	if raw := strings.TrimSpace(os.Getenv("MAX_OPEN_TENANT_DBS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return defaultMaxOpenTenantDBs
}

func tenantDBIdleTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("TENANT_DB_IDLE_TTL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return defaultTenantDBIdleTTL
}

// evictIdleTenantDBsLocked closes only cached tenant DB handles that have been
// idle longer than idleTTL. Active handles are never closed mid-request.
func evictIdleTenantDBsLocked(now time.Time, maxOpen int, idleTTL time.Duration) {
	if len(tenantDBs) < maxOpen {
		return
	}
	type candidate struct {
		id       int
		lastUsed time.Time
	}
	var idle []candidate
	for id, entry := range tenantDBs {
		if now.Sub(entry.lastUsed) >= idleTTL {
			idle = append(idle, candidate{id: id, lastUsed: entry.lastUsed})
		}
	}
	sort.Slice(idle, func(i, j int) bool {
		return idle[i].lastUsed.Before(idle[j].lastUsed)
	})
	for _, c := range idle {
		if len(tenantDBs) < maxOpen {
			break
		}
		if entry, ok := tenantDBs[c.id]; ok {
			_ = entry.db.Close()
			delete(tenantDBs, c.id)
		}
	}
}

// GetTenantDB returns the *sql.DB for the given adminID.
// It opens a new connection if one doesn't exist, and ensures the database is initialized.
func GetTenantDB(adminID int) (*sql.DB, error) {
	now := time.Now()
	dbMutex.Lock()
	defer dbMutex.Unlock()

	if entry, exists := tenantDBs[adminID]; exists {
		entry.lastUsed = now
		return entry.db, nil
	}

	evictIdleTenantDBsLocked(now, maxOpenTenantDBs(), tenantDBIdleTTL())

	// Create directory if not exists
	err := os.MkdirAll("./dorm_data", 0700)
	if err != nil {
		return nil, fmt.Errorf("failed to create dorm_data directory: %w", err)
	}

	dbPath := fmt.Sprintf("./dorm_data/tenant_%d.db?_journal_mode=WAL&_busy_timeout=5000&_synchronous=NORMAL&_foreign_keys=ON", adminID)
	newDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open tenant DB: %w", err)
	}

	if _, err := newDB.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		_ = newDB.Close()
		return nil, fmt.Errorf("failed to enable WAL mode on tenant DB: %w", err)
	}
	if _, err := newDB.Exec("PRAGMA busy_timeout=5000;"); err != nil {
		_ = newDB.Close()
		return nil, fmt.Errorf("failed to configure busy_timeout on tenant DB: %w", err)
	}
	newDB.SetMaxOpenConns(10)
	newDB.SetMaxIdleConns(5)
	newDB.SetConnMaxLifetime(5 * time.Minute)
	newDB.SetConnMaxIdleTime(5 * time.Minute)

	// Initialize tables for this tenant
	InitializeTenantDatabase(newDB)

	tenantDBs[adminID] = &tenantDBEntry{db: newDB, lastUsed: time.Now()}
	return newDB, nil
}

// CloseAllTenantDBs cleanly closes all cached tenant DB connections.
func CloseAllTenantDBs() {
	dbMutex.Lock()
	defer dbMutex.Unlock()
	for id, entry := range tenantDBs {
		_ = entry.db.Close()
		delete(tenantDBs, id)
	}
}

func execTenantMigration(db *sql.DB, stmt string) {
	if _, err := db.Exec(stmt); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			log.Printf("[Tenant Schema Migration] error executing %q: %v", stmt, err)
		}
	}
}

// InitializeTenantDatabase creates the tables required for a tenant.
func InitializeTenantDatabase(db *sql.DB) {
	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS users (user_id INTEGER PRIMARY KEY AUTOINCREMENT, prefix TEXT, first_name TEXT, last_name TEXT, full_name TEXT, room_number TEXT, status TEXT, national_id TEXT, phone TEXT, address TEXT, move_in_date TEXT, contract_end_date TEXT, deposit REAL DEFAULT 0)`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_users_active_room ON users (room_number) WHERE status = 'กำลังพักอาศัย' OR status = 'จอง'`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS room_types (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE, price REAL DEFAULT 0)`)
	execTenantMigration(db, `ALTER TABLE room_types ADD COLUMN water_fee_default REAL DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE room_types ADD COLUMN electric_fee_default REAL DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE room_types ADD COLUMN common_fee_default REAL DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE room_types ADD COLUMN late_fee_default REAL DEFAULT 0`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS rooms (room_id INTEGER PRIMARY KEY AUTOINCREMENT, room_number TEXT UNIQUE, room_type TEXT)`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS payments (
		payment_id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER,
		room_number TEXT,
		rent_fee REAL,
		water_fee REAL,
		electric_fee REAL,
		common_fee REAL,
		late_fee REAL,
		amount REAL,
		month TEXT,
		payment_date TEXT,
		method TEXT,
		slip_path TEXT,
		water_meter_prev REAL DEFAULT 0,
		water_meter_curr REAL DEFAULT 0,
		electric_meter_prev REAL DEFAULT 0,
		electric_meter_curr REAL DEFAULT 0,
		payment_plan TEXT DEFAULT '',
		installment_phase INTEGER DEFAULT 0,
		due_date TEXT DEFAULT '',
		payment_status TEXT DEFAULT 'pending',
		slip_path_array TEXT DEFAULT '[]',
		paid_amount REAL DEFAULT 0,
		last_updated TEXT DEFAULT '',
		appliance_fee REAL DEFAULT 0,
		external_id TEXT DEFAULT '',
		deposit_fee REAL DEFAULT 0,
		slip_payload TEXT DEFAULT ''
	)`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS system_logs (log_id INTEGER PRIMARY KEY AUTOINCREMENT, action_type TEXT, details TEXT, timestamp TEXT)`)
	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS financial_audits (id INTEGER PRIMARY KEY AUTOINCREMENT, payment_id INTEGER, maintenance_id INTEGER, action_type TEXT, actor TEXT, reason TEXT, previous_amount REAL, new_amount REAL, previous_status TEXT, new_status TEXT, created_at TEXT)`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS deposit_refunds (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER, room_number TEXT, original_deposit REAL, cleaning_fee REAL, damage_fee REAL, net_refund REAL, refund_date TEXT)`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS room_conditions (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER, room_number TEXT, image_path TEXT, uploaded_at TEXT)`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS maintenances (id INTEGER PRIMARY KEY AUTOINCREMENT, room_number TEXT, issue TEXT, status TEXT DEFAULT 'รอดำเนินการ', cost REAL DEFAULT 0, reported_at TEXT, resolved_at TEXT, payment_method TEXT DEFAULT '', slip_path TEXT DEFAULT '')`)
	execTenantMigration(db, `ALTER TABLE maintenances ADD COLUMN issue_image TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE maintenances ADD COLUMN last_updated TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE maintenances ADD COLUMN quote_approved_at TEXT DEFAULT ''`)

	execTenantMigration(db, `ALTER TABLE users ADD COLUMN booking_status TEXT`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN payment_method TEXT`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN indefinite_contract INTEGER DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN booking_slips TEXT`)

	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN payment_plan TEXT`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN installment_phase INTEGER`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN due_date TEXT`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN payment_status TEXT DEFAULT 'pending'`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN slip_path_array TEXT`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN paid_amount REAL DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN last_updated TEXT DEFAULT ''`)

	execTenantMigration(db, `ALTER TABLE users ADD COLUMN additional_appliances TEXT`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN additional_appliance_fee REAL DEFAULT 0`)

	execTenantMigration(db, `ALTER TABLE users ADD COLUMN line_user_id TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN additional_details TEXT`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN bot_state TEXT DEFAULT 'none'`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN appliance_fee REAL DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE users ADD COLUMN external_id TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN external_id TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN deposit_fee REAL DEFAULT 0`)
	execTenantMigration(db, `ALTER TABLE maintenances ADD COLUMN external_id TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE rooms ADD COLUMN external_id TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE room_types ADD COLUMN external_id TEXT DEFAULT ''`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_users_external_id ON users(external_id) WHERE external_id != ''`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_payments_external_id ON payments(external_id) WHERE external_id != ''`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_maintenance_external_id ON maintenances(external_id) WHERE external_id != ''`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_payments_unique ON payments (user_id, month, COALESCE(installment_phase, 0)) WHERE user_id > 0`)

	// Replay Protection for slips
	execTenantMigration(db, `ALTER TABLE payments ADD COLUMN slip_payload TEXT DEFAULT ''`)
	execTenantMigration(db, `ALTER TABLE maintenances ADD COLUMN slip_payload TEXT DEFAULT ''`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_payments_slip_payload ON payments(slip_payload) WHERE slip_payload != '' AND slip_payload IS NOT NULL`)
	execTenantMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_maintenances_slip_payload ON maintenances(slip_payload) WHERE slip_payload != '' AND slip_payload IS NOT NULL`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS line_notification_outbox (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER, line_user_id TEXT, message_type TEXT, payload TEXT, status TEXT DEFAULT 'pending', created_at TEXT, updated_at TEXT, retry_count INTEGER DEFAULT 0, next_retry_at TEXT, error_message TEXT)`)

	execTenantMigration(db, `CREATE TABLE IF NOT EXISTS resident_messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id INTEGER DEFAULT 0,
		room_number TEXT DEFAULT '',
		line_user_id TEXT NOT NULL DEFAULT '',
		sender_role TEXT NOT NULL DEFAULT 'resident',
		sender_name TEXT DEFAULT '',
		message TEXT NOT NULL DEFAULT '',
		is_read INTEGER DEFAULT 0,
		is_submitted INTEGER DEFAULT 1,
		created_at TEXT NOT NULL DEFAULT ''
	)`)
	execTenantMigration(db, `ALTER TABLE resident_messages ADD COLUMN is_submitted INTEGER DEFAULT 1`)
	execTenantMigration(db, `CREATE INDEX IF NOT EXISTS idx_resident_messages_line_user ON resident_messages(line_user_id, id)`)
	execTenantMigration(db, `CREATE INDEX IF NOT EXISTS idx_resident_messages_unread ON resident_messages(sender_role, is_read, is_submitted)`)
}
