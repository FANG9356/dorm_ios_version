package core

import (
	"context"
	"database/sql"
	"dorm_os/handlers"
	"dorm_os/p2p"
	"dorm_os/utils"
	"encoding/json"
	"fmt"
	"github.com/joho/godotenv"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Models moved to models.go

func RunServer() {
	defer func() {
		if r := recover(); r != nil {
			errStr := fmt.Sprintf("Panic in RunServer: %v", r)
			os.WriteFile("panic_log.txt", []byte(errStr), 0644)
		}
	}()
	_ = godotenv.Load()
	if err := handlers.InitializeJWTSecret(); err != nil {
		log.Fatal(err)
	}

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "./dormitory.db"
	}

	dsnSep := "?"
	if strings.Contains(dbPath, "?") {
		dsnSep = "&"
	}
	db, err := sql.Open("sqlite3", dbPath+dsnSep+"_journal_mode=WAL&_busy_timeout=5000&_synchronous=NORMAL&_foreign_keys=ON")
	if err != nil {
		log.Fatal(err)
	}

	// Ensure WAL mode and pool settings
	db.Exec("PRAGMA journal_mode=WAL;")
	db.Exec("PRAGMA busy_timeout=5000;")
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(25)
	db.SetConnMaxLifetime(5 * time.Minute)
	defer db.Close()

	// Start P2P Node
	if _, err := p2p.StartP2PNode(); err != nil {
		log.Printf("Failed to start P2P node: %v\n", err)
	}

	os.MkdirAll("./uploads", os.ModePerm)
	os.MkdirAll("./backups", 0700)
	os.MkdirAll("./backups_zip", 0700)
	if err := os.Chmod("./backups", 0700); err != nil {
		log.Printf("Failed to protect legacy backup directory: %v", err)
	}
	if err := os.Chmod("./backups_zip", 0700); err != nil {
		log.Printf("Failed to protect backup directory: %v", err)
	}
	http.HandleFunc("/uploads/", handlers.HandleLegacyPublicUploadsDisabled)
	http.HandleFunc("/line-media/", handlers.HandleSignedLineMedia())
	http.HandleFunc("/line-qr", handlers.HandleSignedLineQR())
	http.HandleFunc("/line-qr/", handlers.HandleSignedLineQR())

	InitializeDatabase(db)
	handlers.InitializeLineIntegration(db)
	handlers.StartLineNotificationWorker(db)
	if err := handlers.ReconcileLineTenantChanges(db); err != nil {
		log.Printf("LINE change reconciliation failed: %v", err)
	}
	if err := handlers.MaterializeLatestLineSnapshots(db); err != nil {
		log.Printf("LINE snapshot preparation failed: %v", err)
	}
	handlers.InitAdminTable(db)
	handlers.SetupDormRoutes(db, db)

	http.HandleFunc("/api/login", handlers.LoginHandler(db))
	http.HandleFunc("/api/setup/status", handlers.CheckSetupStatus(db))
	http.HandleFunc("/api/setup", handlers.PerformSetup(db))
	http.HandleFunc("/api/system/ping", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"online"}`))
	})
	http.HandleFunc("/api/change-password", handlers.ChangePasswordHandler(db))
	http.HandleFunc("/api/webhook/line", handlers.HandleLineWebhook(db))
	http.HandleFunc("/api/admin/push-invoices", handlers.HandlePushInvoices(db))
	http.HandleFunc("/api/line/invoices/send", handlers.HandleSendLineInvoice(db))
	http.HandleFunc("/api/media/", handlers.HandleTenantMedia(db))
	http.HandleFunc("/api/liff/rooms", handlers.HandleLiffRooms(db))
	http.HandleFunc("/api/liff/status", handlers.HandleLiffStatus(db))
	http.HandleFunc("/api/liff/verify-tenant", handlers.HandleLiffVerify(db))
	http.HandleFunc("/api/liff/link", handlers.HandleLiffLink(db))

	http.HandleFunc("/api/admins", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" || r.Method == "OPTIONS" {
			handlers.GetAdminsHandler(db)(w, r)
		} else if r.Method == "POST" {
			handlers.CreateAdminHandler(db)(w, r)
		} else {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})
	http.HandleFunc("/api/admins/profile-image", handlers.UpdateProfileImageHandler(db))
	http.HandleFunc("/api/device-token", handlers.RegisterDeviceTokenHandler(db))
	http.HandleFunc("/api/admins/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" || r.Method == "OPTIONS" {
			handlers.DeleteAdminHandler(db)(w, r)
		} else if r.Method == "PUT" {
			handlers.UpdateAdminHandler(db)(w, r)
		} else {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})
	http.HandleFunc("/api/admins/ping", handlers.PingAdminHandler(db))
	http.HandleFunc("/api/logout", handlers.LogoutAdminHandler(db))

	http.HandleFunc("/api/admins/invite/generate", handlers.GenerateInviteTokenHandler(db))
	http.HandleFunc("/api/admins/invite/register", handlers.RegisterWithInviteHandler(db))

	http.HandleFunc("/api/register/request-otp", handlers.RequestSignupOTPHandler(db))
	http.HandleFunc("/api/register", handlers.RegisterHandler(db))

	http.HandleFunc("/api/admins/login-qr/generate", handlers.GenerateLoginTokenHandler(db))
	http.HandleFunc("/api/login/qr", handlers.LoginWithQRHandler(db))

	// [NEW] Setup Forgot Password routes
	handlers.SetupAuthResetRoutes(db)

	// Start daily backup scheduler at 10 PM
	go handlers.StartBackupScheduler(db, dbPath, "./uploads", "./backups")

	// Start daily media cleanup scheduler at 3 AM
	go handlers.StartMediaCleanupScheduler(db, "./uploads")

	// Start hourly maintenance cleanup scheduler
	go handlers.StartMaintenanceCleanupScheduler(db)

	http.HandleFunc("/api/system/backup/auto", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		go func() {
			if _, err := handlers.PerformServerBackup(db, dbPath, "./dorm_data", "./uploads", "./backups_zip"); err != nil {
				log.Printf("Manual server backup failed: %v", err)
			}
		}()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	http.HandleFunc("/api/system/backup/zip", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "GET" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		filePath, err := handlers.PerformServerBackup(db, dbPath, "./dorm_data", "./uploads", "./backups_zip")
		if err != nil {
			http.Error(w, "Backup generation failed: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok", "name": filepath.Base(filePath)})
	})

	http.HandleFunc("/api/system/backups", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method == "GET" {
			type BackupItem struct {
				Name      string    `json:"name"`
				Type      string    `json:"type"` // "zip"
				Size      int64     `json:"size"`
				CreatedAt time.Time `json:"created_at"`
			}
			var list []BackupItem

			zFiles, err := os.ReadDir("./backups_zip")
			if err == nil {
				for _, f := range zFiles {
					if !f.IsDir() && utils.IsSafeBackupName(f.Name()) {
						info, err := f.Info()
						if err == nil {
							list = append(list, BackupItem{
								Name:      f.Name(),
								Type:      "zip",
								Size:      info.Size(),
								CreatedAt: info.ModTime(),
							})
						}
					}
				}
			}

			sort.Slice(list, func(i, j int) bool {
				return list[i].CreatedAt.After(list[j].CreatedAt)
			})

			utils.WriteJSON(w, http.StatusOK, list)
			return
		}
		if r.Method == "DELETE" {
			name := r.URL.Query().Get("name")
			if name == "" {
				http.Error(w, "Missing name", http.StatusBadRequest)
				return
			}
			if !utils.IsSafeBackupName(name) {
				http.Error(w, "Invalid name", http.StatusBadRequest)
				return
			}
			targetPath := filepath.Join("./backups_zip", name)
			if _, err := os.Stat(targetPath); os.IsNotExist(err) {
				http.Error(w, "Backup not found", http.StatusNotFound)
				return
			}
			if err := os.Remove(targetPath); err != nil {
				http.Error(w, "Delete failed: "+err.Error(), http.StatusInternalServerError)
				return
			}
			db.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Backup Delete', ?, ?)", "ลบไฟล์สำรองข้อมูล (zip) "+name, time.Now().Format("2006-01-02 15:04:05"))
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	})

	http.HandleFunc("/api/system/backups/open-folder", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "GET" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if runtime.GOOS == "linux" && !strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_LOCAL_FOLDER_OPEN")), "true") {
			http.Error(w, `{"error":"Local folder open is disabled in headless environments"}`, http.StatusNotImplemented)
			return
		}
		absPath, err := filepath.Abs("./backups_zip")
		if err != nil {
			http.Error(w, "Cannot get absolute path", http.StatusInternalServerError)
			return
		}

		var cmd *exec.Cmd
		switch runtime.GOOS {
		case "darwin":
			cmd = exec.Command("open", absPath)
		case "windows":
			cmd = exec.Command("explorer", absPath)
		default: // "linux", "freebsd", "openbsd", "netbsd"
			cmd = exec.Command("xdg-open", absPath)
		}

		if err := cmd.Start(); err != nil {
			http.Error(w, "Failed to open folder: "+err.Error(), http.StatusInternalServerError)
			return
		}
		go func() { _ = cmd.Wait() }()

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok", "path": absPath})
	})

	http.HandleFunc("/api/system/backups/all", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "DELETE" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		os.RemoveAll("./backups_zip")
		if err := os.MkdirAll("./backups_zip", 0700); err != nil {
			http.Error(w, "Delete failed: "+err.Error(), http.StatusInternalServerError)
			return
		}

		db.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Backup Delete All', ?, ?)", "ลบไฟล์สำรองข้อมูลทั้งหมดในระบบ", time.Now().Format("2006-01-02 15:04:05"))
		w.WriteHeader(http.StatusOK)
	})

	http.HandleFunc("/api/system/backups/download", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "GET" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := r.URL.Query().Get("name")
		if name == "" {
			http.Error(w, "Missing name", http.StatusBadRequest)
			return
		}
		if !utils.IsSafeBackupName(name) {
			http.Error(w, "Invalid name", http.StatusBadRequest)
			return
		}
		filePath := filepath.Join("./backups_zip", name)
		if _, err := os.Stat(filePath); os.IsNotExist(err) {
			http.Error(w, "Backup not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename="+name)
		http.ServeFile(w, r, filePath)
	})

	http.HandleFunc("/api/system/restore/zip", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// The legacy JSON restore mutates one database and replaces uploads before
		// the database transaction starts. It cannot safely restore a server
		// archive containing master plus tenant databases while the process is
		// online, so fail closed until an atomic maintenance-mode restore exists.
		http.Error(w, `{"error":"Online server restore is disabled; validate the archive and restore during a maintenance window"}`, http.StatusNotImplemented)
	})

	http.HandleFunc("/api/system/backups/restore", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if !handlers.IsSystemOperator(r) {
			http.Error(w, `{"error":"System operator required"}`, http.StatusForbidden)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := r.URL.Query().Get("name")
		if !utils.IsSafeBackupName(name) {
			http.Error(w, "Invalid name", http.StatusBadRequest)
			return
		}
		if _, err := os.Stat(filepath.Join("./backups_zip", name)); err != nil {
			if os.IsNotExist(err) {
				http.Error(w, "Backup not found", http.StatusNotFound)
			} else {
				http.Error(w, "Cannot inspect backup", http.StatusInternalServerError)
			}
			return
		}
		http.Error(w, `{"error":"Online server restore is disabled; validate the archive and restore during a maintenance window"}`, http.StatusNotImplemented)
	})

	http.HandleFunc("/api/system/reset", systemResetHandler(db))

	setupLiffHandler()
	setupStaticHandler()

	// [เพิ่มใหม่] Reverse Proxy สำหรับส่งต่อคำสั่งเกี่ยวกับ WiFi ไปยัง backend-network (Port 8911) แบบซ่อนหลังบ้าน
	targetUrl, _ := url.Parse("http://127.0.0.1:8911")
	proxy := httputil.NewSingleHostReverseProxy(targetUrl)
	proxy.Transport = &http.Transport{
		ResponseHeaderTimeout: 10 * time.Second,
	}
	http.HandleFunc("/api/wifi/", func(w http.ResponseWriter, r *http.Request) {
		if !handlers.IsSuperadmin(r) {
			http.Error(w, `{"error": "Forbidden: Superadmin access required"}`, http.StatusForbidden)
			return
		}
		outReq := r.Clone(r.Context())
		outReq.Header.Del("Authorization")
		proxy.ServeHTTP(w, outReq)
	})

	listenHost := strings.TrimSpace(os.Getenv("LISTEN_HOST"))
	if listenHost == "" {
		listenHost = "127.0.0.1"
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "4282"
	}

	addr := listenHost + ":" + port
	fmt.Println("DormiNet Server Online: Core Module Ready (HTTP: " + addr + ")")

	handler := handlers.AuthMiddleware(db, http.DefaultServeMux)

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	stopCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		var listenErr error
		if os.Getenv("ENABLE_HTTPS") == "true" {
			fmt.Println("[SECURITY] HTTPS is ENABLED. Booting secure server...")
			if certErr := utils.EnsureTLSCerts("cert.pem", "key.pem"); certErr != nil {
				errCh <- fmt.Errorf("failed to initialize SSL certs: %w", certErr)
				return
			}
			listenErr = srv.ListenAndServeTLS("cert.pem", "key.pem")
		} else {
			listenErr = srv.ListenAndServe()
		}
		if listenErr != nil && listenErr != http.ErrServerClosed {
			errCh <- listenErr
		}
		close(errCh)
	}()

	select {
	case listenErr := <-errCh:
		if listenErr != nil {
			log.Fatal(listenErr)
		}
	case <-stopCtx.Done():
		log.Println("Shutdown signal received, gracefully stopping server...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
			log.Printf("Server shutdown error: %v", shutdownErr)
		}
		handlers.CloseAllTenantDBs()
	}
}

func systemResetHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Only the account owner can reset the entire system.
		if !handlers.IsSuperadmin(r) {
			http.Error(w, `{"error": "Unauthorized: Superadmin role required"}`, http.StatusForbidden)
			return
		}
		accountID, accErr := handlers.ResolveRequestAccountID(db, r)
		if accErr != nil || accountID <= 0 {
			http.Error(w, "Account unavailable", http.StatusForbidden)
			return
		}
		tenantDB, err := handlers.RequestTenantDB(r, db)
		if err != nil {
			http.Error(w, "Tenant database unavailable", http.StatusForbidden)
			return
		}
		tx, err := tenantDB.Begin()
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
		defer utils.RollbackOnErr(tx, &err)

		tables := []string{"payments", "users", "rooms", "room_types", "deposit_refunds", "room_conditions", "maintenances", "system_logs", "financial_audits"}
		for _, table := range tables {
			if _, err = tx.Exec("DELETE FROM " + table); err != nil {
				http.Error(w, "Reset failed", http.StatusInternalServerError)
				return
			}
		}
		_, _ = tx.Exec("DELETE FROM line_notification_outbox")
		_, _ = tx.Exec("DELETE FROM sqlite_sequence")
		if _, err = tx.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('System Reset', 'ล้างข้อมูลโครงสร้างระบบทั้งหมด', ?)", time.Now().Format("2006-01-02 15:04:05")); err != nil {
			http.Error(w, "Reset failed", http.StatusInternalServerError)
			return
		}
		if err = tx.Commit(); err != nil {
			http.Error(w, "Reset failed", http.StatusInternalServerError)
			return
		}

		// Clean tenant-scoped sync, LINE, and media ownership rows in master DB.
		masterTx, masterErr := db.Begin()
		if masterErr == nil {
			for _, masterTable := range []string{"sync_snapshots", "line_links", "line_delivery_logs", "line_notification_outbox", "media_objects"} {
				if _, execErr := masterTx.Exec("DELETE FROM "+masterTable+" WHERE account_id = ?", accountID); execErr != nil {
					if !strings.Contains(strings.ToLower(execErr.Error()), "no such table") {
						log.Printf("[System Reset] failed clearing %s for account %d: %v", masterTable, accountID, execErr)
					}
				}
			}
			if commitErr := masterTx.Commit(); commitErr != nil {
				_ = masterTx.Rollback()
				log.Printf("[System Reset] master cleanup commit failed for account %d: %v", accountID, commitErr)
			}
		}

		w.WriteHeader(http.StatusOK)
	}
}

func setupStaticHandler() {
	const distDir = "./dist"
	fileServer := http.FileServer(http.Dir(distDir))
	http.HandleFunc("/contact", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(".", "public", "contact.html"))
	})
	http.HandleFunc("/privacy", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(".", "public", "privacy.html"))
	})
	http.HandleFunc("/terms", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(".", "public", "terms.html"))
	})
	http.HandleFunc("/services", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(".", "public", "services.html"))
	})
	http.HandleFunc("/services.html", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(".", "public", "services.html"))
	})
	http.HandleFunc("/dorm-services", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(".", "public", "services.html"))
	})
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		cleanPath := filepath.Clean(r.URL.Path)
		if cleanPath == "/" || cleanPath == "." {
			http.ServeFile(w, r, filepath.Join(distDir, "index.html"))
			return
		}
		rel := strings.TrimPrefix(cleanPath, "/")
		fullPath := filepath.Join(distDir, rel)
		if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(distDir, "index.html"))
	})
}

func execMigration(db *sql.DB, stmt string) {
	if _, err := db.Exec(stmt); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			log.Printf("[Schema Migration] error executing %q: %v", stmt, err)
		}
	}
}

func InitializeDatabase(db *sql.DB) {
	// Master Database: Only stores Auth (admins, password_resets, etc.)

	execMigration(db, `CREATE TABLE IF NOT EXISTS admins (id INTEGER PRIMARY KEY AUTOINCREMENT, username TEXT UNIQUE, password TEXT, role TEXT DEFAULT 'services', profile_image TEXT DEFAULT '')`)
	// Migrate existing admins table
	execMigration(db, `ALTER TABLE admins ADD COLUMN profile_image TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN last_active DATETIME`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN role TEXT DEFAULT 'services'`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN email TEXT`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN must_change_password INTEGER DEFAULT 0`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN line_user_id TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN backup_email TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN promptpay_id TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN dorm_code TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN payment_type TEXT DEFAULT 'promptpay'`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN bank_account TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN account_name TEXT DEFAULT ''`)
	execMigration(db, `ALTER TABLE admins ADD COLUMN apns_token TEXT DEFAULT ''`)
	execMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_admins_superadmin_email ON admins(LOWER(TRIM(email))) WHERE role = 'superadmin'`)

	// Populate missing dorm_code for superadmins
	rows, err := db.Query("SELECT id FROM admins WHERE role = 'superadmin' AND dorm_code = ''")
	if err == nil {
		defer rows.Close()
		var ids []int
		for rows.Next() {
			var id int
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		for _, id := range ids {
			// Quick unique code generation in migration
			for i := 0; i < 100; i++ {
				var code string
				db.QueryRow("SELECT printf('%06d', abs(random() % 1000000))").Scan(&code)
				var exists bool
				db.QueryRow("SELECT EXISTS(SELECT 1 FROM admins WHERE dorm_code = ?)", code).Scan(&exists)
				if !exists {
					db.Exec("UPDATE admins SET dorm_code = ? WHERE id = ?", code, id)
					break
				}
			}
		}
	}
	execMigration(db, `CREATE TABLE IF NOT EXISTS password_resets (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		email TEXT,
		token TEXT,
		expires_at DATETIME
	)`)
	// One active OTP per normalized email. Remove legacy duplicates before
	// enforcing the invariant so concurrent requests cannot leave many valid
	// reset codes for one account.
	execMigration(db, `DELETE FROM password_resets
		WHERE id NOT IN (SELECT MAX(id) FROM password_resets GROUP BY LOWER(email))`)
	execMigration(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_password_resets_email
		ON password_resets(email COLLATE NOCASE)`)

	execMigration(db, `CREATE TABLE IF NOT EXISTS signup_verifications (
		email TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		password_hash TEXT NOT NULL,
		otp_hash TEXT NOT NULL,
		ref_code TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		expires_at TEXT NOT NULL
	)`)

	execMigration(db, `CREATE TABLE IF NOT EXISTS sessions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		admin_id INTEGER,
		token TEXT UNIQUE,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`)
	execMigration(db, `CREATE TABLE IF NOT EXISTS auth_rate_limits (
		scope TEXT NOT NULL,
		identifier TEXT NOT NULL,
		attempts INTEGER NOT NULL,
		expires_at TEXT NOT NULL,
		PRIMARY KEY (scope, identifier)
	)`)

	execMigration(db, `CREATE TABLE IF NOT EXISTS sync_snapshots (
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
	)`)
	execMigration(db, `CREATE INDEX IF NOT EXISTS idx_sync_snapshots_latest ON sync_snapshots (account_id, version DESC)`)
	execMigration(db, `CREATE TABLE IF NOT EXISTS one_time_tokens (
		jti TEXT PRIMARY KEY,
		purpose TEXT NOT NULL,
		admin_id INTEGER NOT NULL,
		expires_at TEXT NOT NULL,
		consumed_at TEXT
	)`)
	execMigration(db, `CREATE TABLE IF NOT EXISTS media_objects (
		filename TEXT PRIMARY KEY,
		account_id INTEGER NOT NULL,
		created_at TEXT NOT NULL
	)`)
}
