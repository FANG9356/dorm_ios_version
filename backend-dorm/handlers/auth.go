package handlers

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"dorm_os/utils"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/resend/resend-go/v3"
	"golang.org/x/crypto/bcrypt"
)

type Admin struct {
	ID           int    `json:"id"`
	Username     string `json:"username"`
	Password     string `json:"-"`
	Role         string `json:"role"`
	Email        string `json:"email"`
	ProfileImage string `json:"profile_image"`
	PromptPayID  string `json:"promptpay_id"`
	DormCode     string `json:"dorm_code"`
}

var jwtSecretKey []byte

type sessionTokenClaims struct {
	AdminID   int    `json:"admin_id"`
	AccountID int    `json:"account_id,omitempty"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	jwt.RegisteredClaims
}

func issueSessionToken(db *sql.DB, adminID int, username, role string, lifetime time.Duration) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	accountID, _, _ := resolveAdminAccount(db, adminID)
	if accountID <= 0 {
		accountID = adminID
	}
	now := time.Now()
	claims := sessionTokenClaims{
		AdminID:   adminID,
		AccountID: accountID,
		Username:  username,
		Role:      role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(lifetime)),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        hex.EncodeToString(nonce),
		},
	}
	tokenString, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(getJWTSecret())
	if err != nil {
		return "", err
	}
	if _, err = db.Exec("INSERT INTO sessions (admin_id, token) VALUES (?, ?)", adminID, tokenString); err != nil {
		return "", err
	}
	return tokenString, nil
}

func parseSessionToken(tokenString string) (*sessionTokenClaims, error) {
	claims := &sessionTokenClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %s", token.Method.Alg())
		}
		return getJWTSecret(), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !token.Valid || claims.AdminID <= 0 || claims.Username == "" {
		return nil, fmt.Errorf("invalid session token")
	}
	return claims, nil
}

func parsePurposeToken(tokenString, purpose string) (jwt.MapClaims, error) {
	claims := jwt.MapClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %s", token.Method.Alg())
		}
		return getJWTSecret(), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	role, _ := claims["role"].(string)
	if err != nil || !token.Valid || role != purpose {
		return nil, fmt.Errorf("invalid %s token", purpose)
	}
	return claims, nil
}

func authenticateSession(db *sql.DB, tokenString string) (*sessionTokenClaims, string, error) {
	claims, err := parseSessionToken(tokenString)
	if err != nil {
		return nil, "", err
	}
	var currentRole string
	if err = db.QueryRow("SELECT COALESCE(NULLIF(role, ''), 'services') FROM admins WHERE id = ?", claims.AdminID).Scan(&currentRole); err != nil {
		return nil, "", err
	}
	var exists int
	if err = db.QueryRow("SELECT 1 FROM sessions WHERE admin_id = ? AND token = ?", claims.AdminID, tokenString).Scan(&exists); err != nil || exists != 1 {
		return nil, "", fmt.Errorf("session revoked")
	}
	return claims, currentRole, nil
}

func getJWTSecret() []byte {
	if len(jwtSecretKey) > 0 {
		return jwtSecretKey
	}
	secret := strings.TrimSpace(os.Getenv("JWT_SECRET"))
	if len(secret) < 32 {
		panic("JWT_SECRET must be set and contain at least 32 characters")
	}
	jwtSecretKey = []byte(secret)
	return jwtSecretKey
}

// InitializeJWTSecret validates configuration before the HTTP listener starts.
// Authentication must fail closed instead of silently replacing the signing
// key and invalidating every existing session.
func InitializeJWTSecret() error {
	secret := strings.TrimSpace(os.Getenv("JWT_SECRET"))
	if len(secret) < 32 {
		return fmt.Errorf("JWT_SECRET must be set and contain at least 32 characters")
	}
	jwtSecretKey = []byte(secret)
	return nil
}

func InitAdminTable(db *sql.DB) {
	db.Exec(`ALTER TABLE admins ADD COLUMN line_user_id TEXT DEFAULT ''`)
	db.Exec(`ALTER TABLE admins ADD COLUMN backup_email TEXT DEFAULT ''`)
}

// isLocalIP checks if an IP string is a loopback or private network IP.
func isLocalIP(ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	return false
}

func CheckSetupStatus(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}

		var count int
		err := db.QueryRow("SELECT COUNT(*) FROM admins").Scan(&count)
		if err != nil {
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{"needsSetup": count == 0})
	}
}

func PerformSetup(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !allowRequestAttempt(r, "initial-setup", 3, time.Hour) {
			http.Error(w, `{"error":"Too many setup attempts"}`, http.StatusTooManyRequests)
			return
		}

		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Email    string `json:"email"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request body"}`, http.StatusBadRequest)
			return
		}

		req.Username = strings.TrimSpace(req.Username)
		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
		if len(req.Username) < 4 || !isValidPassword(req.Password) || !isValidEmail(req.Email) {
			http.Error(w, `{"error":"Username, email, and a password of 8-72 characters containing letters and numbers are required"}`, http.StatusBadRequest)
			return
		}

		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, `{"error": "Failed to hash password"}`, http.StatusInternalServerError)
			return
		}

		result, err := db.Exec(`
			INSERT INTO admins (username, password, role, email, profile_image)
			SELECT ?, ?, 'superadmin', ?, ''
			WHERE NOT EXISTS (SELECT 1 FROM admins)
		`, req.Username, string(hashedPassword), req.Email)
		if err != nil {
			http.Error(w, `{"error": "Failed to create admin account"}`, http.StatusInternalServerError)
			return
		}
		inserted, err := result.RowsAffected()
		if err != nil || inserted != 1 {
			http.Error(w, `{"error":"Setup already completed"}`, http.StatusForbidden)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"message": "Setup completed successfully"})
	}
}

func isValidPassword(p string) bool {
	if len(p) < 8 || len(p) > 72 {
		return false
	}
	hasLetter := regexp.MustCompile(`[a-zA-Z]`).MatchString(p)
	hasNumber := regexp.MustCompile(`[0-9]`).MatchString(p)
	return hasLetter && hasNumber
}

func isValidEmail(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	address, err := mail.ParseAddress(value)
	return err == nil && strings.EqualFold(address.Address, value) && strings.Contains(value, "@")
}

func LoginHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var creds struct {
			Username string `json:"username"`
			Email    string `json:"email"`
			Password string `json:"password"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}

		var admin struct {
			ID                 int
			Username           string
			Password           string
			Role               string
			Email              string
			ProfileImage       string
			MustChangePassword int
		}

		loginIdentifier := creds.Username
		if loginIdentifier == "" {
			loginIdentifier = creds.Email
		}
		loginIdentifier = strings.TrimSpace(loginIdentifier)
		loginLower := strings.ToLower(loginIdentifier)
		if !allowRequestAttempt(r, "login-ip", 30, 15*time.Minute) ||
			!allowRequestAttempt(r, "login-account:"+loginLower, 10, 15*time.Minute) {
			http.Error(w, `{"error": "เข้าสู่ระบบบ่อยเกินไป กรุณารอ 15 นาที"}`, http.StatusTooManyRequests)
			return
		}

		var query string
		if strings.Contains(loginLower, "@") {
			query = `
				SELECT id, username, password, COALESCE(role, 'services'), COALESCE(email, ''), COALESCE(profile_image, ''), COALESCE(must_change_password, 0)
				FROM admins
				WHERE LOWER(TRIM(backup_email)) = ? OR LOWER(TRIM(email)) = ? OR LOWER(TRIM(username)) = ?
				ORDER BY CASE
					WHEN LOWER(TRIM(backup_email)) = ? THEN 0
					WHEN LOWER(TRIM(email)) = ? AND role = 'superadmin' THEN 1
					WHEN LOWER(TRIM(username)) = ? THEN 2
					ELSE 3
				END, id ASC
				LIMIT 1
			`
		} else {
			query = `
				SELECT id, username, password, COALESCE(role, 'services'), COALESCE(email, ''), COALESCE(profile_image, ''), COALESCE(must_change_password, 0)
				FROM admins
				WHERE LOWER(TRIM(username)) = ? OR LOWER(TRIM(backup_email)) = ? OR LOWER(TRIM(email)) = ?
				ORDER BY CASE
					WHEN LOWER(TRIM(username)) = ? THEN 0
					WHEN LOWER(TRIM(backup_email)) = ? THEN 1
					WHEN role = 'superadmin' THEN 2
					ELSE 3
				END, id ASC
				LIMIT 1
			`
		}
		err := db.QueryRow(query, loginLower, loginLower, loginLower, loginLower, loginLower, loginLower).Scan(&admin.ID, &admin.Username, &admin.Password, &admin.Role, &admin.Email, &admin.ProfileImage, &admin.MustChangePassword)
		if err != nil || bcrypt.CompareHashAndPassword([]byte(admin.Password), []byte(creds.Password)) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error": "ชื่อผู้ใช้หรือรหัสผ่านไม่ถูกต้อง"}`))
			return
		}

		if admin.MustChangePassword == 1 || creds.Password == "admin" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"id":                      admin.ID,
				"require_password_change": true,
				"username":                admin.Username,
				"role":                    admin.Role,
				"email":                   admin.Email,
				"profile_image":           admin.ProfileImage,
			})
			return
		}

		tokenString, err := issueSessionToken(db, admin.ID, admin.Username, admin.Role, 24*time.Hour)
		if err != nil {
			http.Error(w, `{"error": "Could not generate token"}`, http.StatusInternalServerError)
			return
		}

		accountID, _, _ := resolveAdminAccount(db, admin.ID)
		if accountID <= 0 {
			accountID = admin.ID
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":        "success",
			"id":            admin.ID,
			"account_id":    accountID,
			"token":         tokenString,
			"username":      admin.Username,
			"role":          admin.Role,
			"email":         admin.Email,
			"profile_image": admin.ProfileImage,
		})
	}
}

func AuthMiddleware(db *sql.DB, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		utils.ApplyCORS(w, r)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		if !strings.HasPrefix(r.URL.Path, "/liff") {
			w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		}
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		path := r.URL.Path
		if strings.HasPrefix(path, "/api/") {
			utils.EnableCORS(w)
		}

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		if !strings.HasPrefix(path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		// ป้องกันเซิร์ฟเวอร์ล่มจากการยิงไฟล์ขนาดใหญ่ (DoS Disk Exhaustion)
		r.Body = http.MaxBytesReader(w, r.Body, 50<<20) // จำกัดขนาดที่ 50MB ต่อ 1 Request

		if path == "/api/login" || path == "/api/login/qr" || path == "/api/register" || path == "/api/register/request-otp" || path == "/api/admins/invite/register" || path == "/api/change-password" || path == "/api/forgot-password" || path == "/api/verify-otp" || path == "/api/reset-password" || path == "/api/webhook/line" || path == "/api/liff/link" || path == "/api/liff/rooms" || path == "/api/liff/status" || path == "/api/liff/verify-tenant" || path == "/api/setup/status" || path == "/api/setup" || path == "/api/system/ping" || path == "/api/auth/register" || path == "/api/auth/register/request-otp" || path == "/api/auth/login" {
			next.ServeHTTP(w, r)
			return
		}

		authHeader := r.Header.Get("Authorization")
		tokenStr := ""

		if authHeader != "" {
			parts := strings.Split(authHeader, " ")
			if len(parts) == 2 && parts[0] == "Bearer" {
				tokenStr = parts[1]
			}
		}

		if tokenStr == "" {
			http.Error(w, `{"error": "Unauthorized: Missing Token"}`, http.StatusUnauthorized)
			return
		}
		claims, currentRole, err := authenticateSession(db, tokenStr)
		if err != nil {
			http.Error(w, `{"error": "Unauthorized: Invalid or Expired Token"}`, http.StatusUnauthorized)
			return
		}

		ctx := context.WithValue(r.Context(), "admin_id", claims.AdminID)
		ctx = context.WithValue(ctx, "admin_role", currentRole)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func IsServicesRole(r *http.Request) bool {
	role, _ := r.Context().Value("admin_role").(string)
	return role == "superadmin" || role == "admin" || role == "services"
}

func IsOperationalRole(r *http.Request) bool {
	role, _ := r.Context().Value("admin_role").(string)
	return role == "superadmin" || role == "admin" || role == "services" || role == "dorm"
}

func IsSuperadmin(r *http.Request) bool {
	role, _ := r.Context().Value("admin_role").(string)
	return role == "superadmin"
}

func IsSystemOperator(r *http.Request) bool {
	if !IsSuperadmin(r) {
		return false
	}
	configuredID, err := strconv.Atoi(strings.TrimSpace(os.Getenv("SYSTEM_OPERATOR_ADMIN_ID")))
	adminID, ok := r.Context().Value("admin_id").(int)
	return err == nil && configuredID > 0 && ok && adminID == configuredID
}

func currentAdminScope(db *sql.DB, r *http.Request) (int, string, string, error) {
	adminID, ok := r.Context().Value("admin_id").(int)
	if !ok || adminID <= 0 {
		return 0, "", "", fmt.Errorf("missing admin scope")
	}
	var role, email string
	if err := db.QueryRow(`SELECT COALESCE(NULLIF(role, ''), 'dorm'), LOWER(TRIM(COALESCE(email, '')))
		FROM admins WHERE id = ?`, adminID).Scan(&role, &email); err != nil || email == "" {
		return 0, "", "", fmt.Errorf("invalid admin scope")
	}
	return adminID, role, email, nil
}

func targetAdminScope(db *sql.DB, targetID int) (string, string, error) {
	var role, email string
	if err := db.QueryRow(`SELECT COALESCE(NULLIF(role, ''), 'dorm'), LOWER(TRIM(COALESCE(email, '')))
		FROM admins WHERE id = ?`, targetID).Scan(&role, &email); err != nil || email == "" {
		return "", "", fmt.Errorf("target account unavailable")
	}
	return role, email, nil
}

func validStaffRole(role string) bool {
	switch role {
	case "admin", "services", "dorm":
		return true
	default:
		return false
	}
}

func ChangePasswordHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			Username    string `json:"username"`
			OldPassword string `json:"old_password"`
			NewUsername string `json:"new_username"`
			NewPassword string `json:"new_password"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}
		req.Username = strings.TrimSpace(req.Username)
		req.NewUsername = strings.TrimSpace(req.NewUsername)
		if !allowRequestAttempt(r, "change-password-ip", 30, 15*time.Minute) ||
			!allowRequestAttempt(r, "change-password:"+strings.ToLower(req.Username), 10, 15*time.Minute) {
			http.Error(w, `{"error": "ลองเปลี่ยนรหัสผ่านบ่อยเกินไป กรุณารอ 15 นาที"}`, http.StatusTooManyRequests)
			return
		}

		var admin Admin
		err := db.QueryRow("SELECT id, username, password FROM admins WHERE LOWER(username) = LOWER(?)", req.Username).Scan(&admin.ID, &admin.Username, &admin.Password)
		if err != nil || req.OldPassword == "" || bcrypt.CompareHashAndPassword([]byte(admin.Password), []byte(req.OldPassword)) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error": "ชื่อผู้ใช้หรือรหัสผ่านเดิมไม่ถูกต้อง"}`))
			return
		}

		if !isValidPassword(req.NewPassword) {
			http.Error(w, `{"error": "รหัสผ่านต้องมีความยาวอย่างน้อย 8 ตัวอักษร และประกอบด้วยตัวอักษรและตัวเลข"}`, http.StatusBadRequest)
			return
		}

		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, `{"error": "เกิดข้อผิดพลาดในการสร้างรหัสผ่านใหม่"}`, http.StatusInternalServerError)
			return
		}

		newUsername := req.NewUsername
		if newUsername == "" {
			newUsername = admin.Username
		} else if !strings.EqualFold(newUsername, admin.Username) {
			var collision bool
			if err := db.QueryRow(`SELECT EXISTS(
				SELECT 1 FROM admins
				WHERE (LOWER(TRIM(username)) = LOWER(TRIM(?)) AND id != ?)
				   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
				   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
			)`, newUsername, admin.ID, newUsername, newUsername).Scan(&collision); err != nil {
				http.Error(w, `{"error": "เกิดข้อผิดพลาดกับฐานข้อมูล"}`, http.StatusInternalServerError)
				return
			}
			if collision {
				http.Error(w, `{"error": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
				return
			}
		}

		tx, err := db.Begin()
		if err != nil {
			http.Error(w, `{"error": "ไม่สามารถอัปเดตข้อมูลได้"}`, http.StatusInternalServerError)
			return
		}
		defer tx.Rollback()
		_, err = tx.Exec("UPDATE admins SET username = ?, password = ?, must_change_password = 0 WHERE id = ?", newUsername, string(hashedPassword), admin.ID)
		if err != nil {
			http.Error(w, `{"error": "ไม่สามารถอัปเดตข้อมูลได้ ชื่อผู้ใช้นี้อาจมีคนใช้แล้ว"}`, http.StatusInternalServerError)
			return
		}
		if _, err = tx.Exec("DELETE FROM sessions WHERE admin_id = ?", admin.ID); err != nil {
			http.Error(w, `{"error": "ไม่สามารถยกเลิกเซสชันเดิมได้"}`, http.StatusInternalServerError)
			return
		}
		if err = tx.Commit(); err != nil {
			http.Error(w, `{"error": "ไม่สามารถอัปเดตข้อมูลได้"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message": "เปลี่ยนข้อมูลผู้ใช้สำเร็จ",
		})
	}
}

func GetAdminsHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "GET" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		if !ok || adminID <= 0 {
			http.Error(w, `{"error": "Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var filterEmail string
		if err := db.QueryRow("SELECT COALESCE(email, '') FROM admins WHERE id = ?", adminID).Scan(&filterEmail); err != nil || strings.TrimSpace(filterEmail) == "" {
			http.Error(w, `{"error": "Account scope unavailable"}`, http.StatusForbidden)
			return
		}

		rows, err := db.Query("SELECT id, username, last_active, COALESCE(role, 'admin'), COALESCE(email, ''), COALESCE(profile_image, ''), COALESCE(backup_email, ''), COALESCE(promptpay_id, ''), COALESCE(dorm_code, ''), COALESCE(payment_type, 'promptpay'), COALESCE(bank_account, ''), COALESCE(account_name, '') FROM admins WHERE email = ? ORDER BY id ASC", strings.ToLower(strings.TrimSpace(filterEmail)))
		if err != nil {
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		var admins []map[string]interface{}
		for rows.Next() {
			var id int
			var username string
			var lastActive sql.NullString
			var role string
			var email string
			var profileImage string
			var backupEmail string
			var promptPayID string
			var dormCode string
			var paymentType string
			var bankAccount string
			var accountName string
			if err := rows.Scan(&id, &username, &lastActive, &role, &email, &profileImage, &backupEmail, &promptPayID, &dormCode, &paymentType, &bankAccount, &accountName); err != nil {
				continue
			}
			admins = append(admins, map[string]interface{}{
				"id":            id,
				"username":      username,
				"last_active":   lastActive.String,
				"role":          role,
				"email":         email,
				"profile_image": profileImage,
				"backup_email":  backupEmail,
				"promptpay_id":  promptPayID,
				"dorm_code":     dormCode,
				"payment_type":  paymentType,
				"bank_account":  bankAccount,
				"account_name":  accountName,
			})
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(admins)
	}
}

func RegisterDeviceTokenHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		if !ok || adminID <= 0 {
			http.Error(w, `{"error": "Unauthorized"}`, http.StatusUnauthorized)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		var req struct {
			DeviceToken string `json:"device_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request payload"}`, http.StatusBadRequest)
			return
		}

		if req.DeviceToken == "" {
			http.Error(w, `{"error": "Token is required"}`, http.StatusBadRequest)
			return
		}

		_, err := db.Exec("UPDATE admins SET apns_token = ? WHERE id = ?", req.DeviceToken, adminID)
		if err != nil {
			log.Printf("Error saving device token for admin %d: %v", adminID, err)
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status": "ok"}`))
	}
}

func CreateAdminHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		_, requesterRole, requesterEmail, err := currentAdminScope(db, r)
		if err != nil || requesterRole != "superadmin" {
			http.Error(w, `{"error": "Unauthorized: Superadmin role required"}`, http.StatusForbidden)
			return
		}

		var req struct {
			Username string `json:"username"`
			Role     string `json:"role"`
			Email    string `json:"email"`
			Password string `json:"password"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Username) == "" {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}

		req.Username = strings.TrimSpace(req.Username)
		req.Email = strings.TrimSpace(req.Email)

		// Check if username collides with any existing username, email, or backup_email
		var userExists bool
		err = db.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM admins
			WHERE LOWER(TRIM(username)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
		)`, req.Username, req.Username, req.Username).Scan(&userExists)
		if err != nil {
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}
		if userExists {
			http.Error(w, `{"error": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
			return
		}

		role := strings.ToLower(strings.TrimSpace(req.Role))
		if role == "" {
			role = "admin"
		}
		if !validStaffRole(role) {
			http.Error(w, `{"error": "Invalid staff role"}`, http.StatusBadRequest)
			return
		}
		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
		if !isValidEmail(req.Email) || strings.EqualFold(req.Email, requesterEmail) {
			http.Error(w, `{"error": "Staff recovery email is required and must differ from the owner email"}`, http.StatusBadRequest)
			return
		}
		var emailCollision bool
		err = db.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM admins
			WHERE LOWER(TRIM(username)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
		)`, req.Email, req.Email, req.Email).Scan(&emailCollision)
		if err != nil {
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}
		if emailCollision {
			http.Error(w, `{"error": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
			return
		}
		if !isValidPassword(req.Password) {
			http.Error(w, `{"error":"Temporary password must contain 8-72 characters with letters and numbers"}`, http.StatusBadRequest)
			return
		}
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, `{"error":"Failed to generate password"}`, http.StatusInternalServerError)
			return
		}

		_, err = db.Exec("INSERT INTO admins (username, password, role, email, backup_email, must_change_password) VALUES (?, ?, ?, ?, ?, 1)", req.Username, string(hashedPassword), role, requesterEmail, strings.ToLower(req.Email))
		if err != nil {
			http.Error(w, `{"error": "ไม่สามารถสร้างบัญชีผู้ใช้ได้ ชื่อผู้ใช้หรืออีเมลอาจซ้ำกัน"}`, http.StatusConflict)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message": "สร้างผู้ใช้สำเร็จ",
		})
	}
}

func DeleteAdminHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "DELETE" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		requesterID, requesterRole, requesterEmail, err := currentAdminScope(db, r)
		if err != nil || requesterRole != "superadmin" {
			http.Error(w, `{"error": "Unauthorized: Superadmin role required"}`, http.StatusForbidden)
			return
		}

		// Extract ID from URL
		parts := strings.Split(r.URL.Path, "/")
		if len(parts) < 4 {
			http.Error(w, `{"error": "Invalid URL"}`, http.StatusBadRequest)
			return
		}
		id, err := strconv.Atoi(parts[3])
		if err != nil || id <= 0 {
			http.Error(w, `{"error": "Invalid admin ID"}`, http.StatusBadRequest)
			return
		}
		if id == requesterID {
			http.Error(w, `{"error": "ไม่สามารถลบบัญชีที่กำลังใช้งานได้"}`, http.StatusForbidden)
			return
		}

		targetRole, targetEmail, err := targetAdminScope(db, id)
		if err != nil {
			http.Error(w, `{"error": "ไม่พบบัญชีผู้ใช้"}`, http.StatusNotFound)
			return
		}
		if targetEmail != requesterEmail {
			http.Error(w, `{"error": "ไม่สามารถจัดการบัญชีต่างหอพักได้"}`, http.StatusForbidden)
			return
		}
		if targetRole == "superadmin" {
			http.Error(w, `{"error": "ไม่สามารถลบบัญชี Super Admin ได้"}`, http.StatusForbidden)
			return
		}

		tx, err := db.Begin()
		if err != nil {
			http.Error(w, `{"error": "ไม่สามารถลบข้อมูลได้"}`, http.StatusInternalServerError)
			return
		}
		defer tx.Rollback()
		if _, err = tx.Exec("DELETE FROM sessions WHERE admin_id = ?", id); err == nil {
			_, err = tx.Exec("DELETE FROM admins WHERE id = ? AND LOWER(TRIM(email)) = ? AND role != 'superadmin'", id, requesterEmail)
		}
		if err != nil || tx.Commit() != nil {
			http.Error(w, `{"error": "ไม่สามารถลบข้อมูลได้"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message": "ลบผู้ใช้สำเร็จ",
		})
	}
}

func UpdateAdminHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "PUT" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		parts := strings.Split(r.URL.Path, "/")
		if len(parts) < 4 {
			http.Error(w, `{"error": "Invalid URL"}`, http.StatusBadRequest)
			return
		}

		id, err := strconv.Atoi(parts[3])
		if err != nil {
			http.Error(w, `{"error": "Invalid ID"}`, http.StatusBadRequest)
			return
		}
		requesterID, requesterRole, requesterEmail, err := currentAdminScope(db, r)
		if err != nil {
			http.Error(w, `{"error": "Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		targetRole, targetEmail, err := targetAdminScope(db, id)
		if err != nil {
			http.Error(w, `{"error": "ไม่พบบัญชีผู้ใช้"}`, http.StatusNotFound)
			return
		}
		if targetEmail != requesterEmail || (id != requesterID && requesterRole != "superadmin") {
			http.Error(w, `{"error": "ไม่สามารถจัดการบัญชีนี้ได้"}`, http.StatusForbidden)
			return
		}

		var req struct {
			Username    string  `json:"username"`
			OldPassword string  `json:"old_password"`
			NewPassword string  `json:"new_password"`
			Role        string  `json:"role"`
			Email       string  `json:"email"`
			BackupEmail *string `json:"backup_email"`
			PromptPayID *string `json:"promptpay_id"`
			PaymentType *string `json:"payment_type"`
			BankAccount *string `json:"bank_account"`
			AccountName *string `json:"account_name"`
		}

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}
		req.Username = strings.TrimSpace(req.Username)
		if req.Username != "" {
			var nameCollision bool
			err := db.QueryRow(`SELECT EXISTS(
				SELECT 1 FROM admins
				WHERE (LOWER(TRIM(username)) = LOWER(TRIM(?)) AND id != ?)
				   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
				   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
			)`, req.Username, id, req.Username, req.Username).Scan(&nameCollision)
			if err != nil {
				http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
				return
			}
			if nameCollision {
				http.Error(w, `{"error": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
				return
			}
		}
		if req.Email != "" && !strings.EqualFold(strings.TrimSpace(req.Email), targetEmail) {
			http.Error(w, `{"error": "การเปลี่ยนอีเมลหลักต้องใช้ขั้นตอนย้าย account โดยเฉพาะ"}`, http.StatusBadRequest)
			return
		}
		var normalizedBackupEmail *string
		if req.BackupEmail != nil {
			be := strings.ToLower(strings.TrimSpace(*req.BackupEmail))
			if be != "" {
				if !isValidEmail(be) {
					http.Error(w, `{"error": "รูปแบบอีเมลสำรองไม่ถูกต้อง"}`, http.StatusBadRequest)
					return
				}
				if strings.EqualFold(be, targetEmail) {
					http.Error(w, `{"error": "อีเมลสำรองต้องไม่ตรงกับอีเมลหลัก"}`, http.StatusBadRequest)
					return
				}
				var count int
				err := db.QueryRow(`SELECT COUNT(*) FROM admins
					WHERE ((LOWER(TRIM(backup_email)) = LOWER(?) OR LOWER(TRIM(email)) = LOWER(?)) AND id != ?)
					   OR LOWER(TRIM(username)) = LOWER(?)`, be, be, id, be).Scan(&count)
				if err == nil && count > 0 {
					http.Error(w, `{"error": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
					return
				}
			}
			normalizedBackupEmail = &be
		}
		if req.Role != "" {
			req.Role = strings.ToLower(strings.TrimSpace(req.Role))
			if requesterRole != "superadmin" || targetRole == "superadmin" || !validStaffRole(req.Role) {
				http.Error(w, `{"error": "ไม่อนุญาตให้เปลี่ยนสิทธิ์นี้"}`, http.StatusForbidden)
				return
			}
		}

		// Dynamically build the UPDATE query
		query := "UPDATE admins SET "
		var args []interface{}

		if req.Username != "" {
			query += "username = ?, "
			args = append(args, req.Username)
		}
		if req.NewPassword != "" {
			// A superadmin may reset staff passwords. Everyone changing their own
			// password must prove knowledge of the current password.
			if id == requesterID {
				if req.OldPassword == "" {
					http.Error(w, `{"error": "ต้องระบุรหัสผ่านเดิมเพื่อเปลี่ยนรหัสผ่านใหม่"}`, http.StatusBadRequest)
					return
				}
				var currentHashedPassword string
				if err := db.QueryRow("SELECT password FROM admins WHERE id = ?", id).Scan(&currentHashedPassword); err != nil {
					http.Error(w, `{"error": "ไม่พบผู้ใช้นี้"}`, http.StatusNotFound)
					return
				}
				if err := bcrypt.CompareHashAndPassword([]byte(currentHashedPassword), []byte(req.OldPassword)); err != nil {
					http.Error(w, `{"error": "รหัสผ่านเดิมไม่ถูกต้อง"}`, http.StatusUnauthorized)
					return
				}
			}

			if !isValidPassword(req.NewPassword) {
				http.Error(w, `{"error": "รหัสผ่านต้องมีความยาวอย่างน้อย 8 ตัวอักษร และประกอบด้วยตัวอักษรและตัวเลข"}`, http.StatusBadRequest)
				return
			}
			hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
			if err != nil {
				http.Error(w, `{"error": "Failed to generate password"}`, http.StatusInternalServerError)
				return
			}
			query += "password = ?, "
			args = append(args, string(hashedPassword))
		}
		if req.Role != "" {
			query += "role = ?, "
			args = append(args, req.Role)
		}

		// Never overwrite primary email in UpdateAdminHandler; only update backup_email when explicitly provided.
		if normalizedBackupEmail != nil {
			query += "backup_email = ?, "
			args = append(args, *normalizedBackupEmail)
		}
		if req.PromptPayID != nil {
			query += "promptpay_id = ?, "
			args = append(args, strings.TrimSpace(*req.PromptPayID))
		}
		if req.PaymentType != nil {
			query += "payment_type = ?, "
			args = append(args, strings.TrimSpace(*req.PaymentType))
		}
		if req.BankAccount != nil {
			query += "bank_account = ?, "
			args = append(args, strings.TrimSpace(*req.BankAccount))
		}
		if req.AccountName != nil {
			query += "account_name = ?, "
			args = append(args, strings.TrimSpace(*req.AccountName))
		}

		// If nothing to update, return success
		if len(args) == 0 {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{
				"message": "อัปเดตข้อมูลสำเร็จ",
			})
			return
		}

		// Remove trailing comma and space
		query = strings.TrimSuffix(query, ", ")
		query += " WHERE id = ?"
		args = append(args, id)

		tx, err := db.Begin()
		if err != nil {
			http.Error(w, `{"error": "ไม่สามารถอัปเดตข้อมูลได้"}`, http.StatusInternalServerError)
			return
		}
		defer tx.Rollback()
		if _, err = tx.Exec(query, args...); err == nil && (req.NewPassword != "" || req.Role != "") {
			_, err = tx.Exec("DELETE FROM sessions WHERE admin_id = ?", id)
		}
		if err != nil || tx.Commit() != nil {
			http.Error(w, `{"error": "ไม่สามารถอัปเดตข้อมูลได้ ชื่อผู้ใช้หรืออีเมลอาจซ้ำกัน"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message": "อัปเดตข้อมูลสำเร็จ",
		})
	}
}

func PingAdminHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		if !ok || adminID <= 0 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if _, err := db.Exec("UPDATE admins SET last_active = CURRENT_TIMESTAMP WHERE id = ?", adminID); err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"message": "pong"})
	}
}

func LogoutAdminHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		authHeader := r.Header.Get("Authorization")
		parts := strings.Fields(authHeader)
		if !ok || adminID <= 0 || len(parts) != 2 || parts[0] != "Bearer" {
			http.Error(w, "Missing Authorization header", http.StatusUnauthorized)
			return
		}
		tokenString := parts[1]
		// Set last_active to an old date to instantly show as Offline
		if _, err := db.Exec("UPDATE admins SET last_active = '2000-01-01 00:00:00' WHERE id = ?", adminID); err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		// Remove session to force remote kick
		if _, err := db.Exec("DELETE FROM sessions WHERE admin_id = ? AND token = ?", adminID, tokenString); err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"message": "logged out"})
	}
}

func UpdateProfileImageHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		targetID, err := strconv.Atoi(r.URL.Query().Get("id"))
		if err != nil || targetID <= 0 {
			http.Error(w, `{"error": "Missing admin ID"}`, http.StatusBadRequest)
			return
		}
		requesterID, requesterRole, requesterEmail, err := currentAdminScope(db, r)
		if err != nil {
			http.Error(w, `{"error": "Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		_, targetEmail, err := targetAdminScope(db, targetID)
		if err != nil {
			http.Error(w, `{"error": "Admin not found"}`, http.StatusNotFound)
			return
		}
		if targetEmail != requesterEmail || (targetID != requesterID && requesterRole != "superadmin") {
			http.Error(w, `{"error": "ไม่สามารถจัดการบัญชีนี้ได้"}`, http.StatusForbidden)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
		err = r.ParseMultipartForm(10 << 20)
		if err != nil {
			http.Error(w, `{"error": "Unable to parse form"}`, http.StatusBadRequest)
			return
		}

		file, _, err := r.FormFile("profile_image")
		if err != nil {
			http.Error(w, `{"error": "Error retrieving the file"}`, http.StatusBadRequest)
			return
		}
		defer file.Close()

		buffer := make([]byte, 512)
		read, readErr := file.Read(buffer)
		if readErr != nil && readErr != io.EOF {
			http.Error(w, `{"error": "Error reading image"}`, http.StatusBadRequest)
			return
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			http.Error(w, `{"error": "Error reading image"}`, http.StatusBadRequest)
			return
		}
		contentType := http.DetectContentType(buffer[:read])
		extensions := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}
		ext, allowed := extensions[contentType]
		if !allowed {
			http.Error(w, `{"error": "Only JPEG, PNG or WebP images are allowed"}`, http.StatusBadRequest)
			return
		}

		// Save profile images directly under ./uploads so HandleTenantMedia serves them cleanly
		uploadDir := "./uploads"
		if err := os.MkdirAll(uploadDir, 0700); err != nil {
			http.Error(w, `{"error": "Error preparing upload directory"}`, http.StatusInternalServerError)
			return
		}

		// Create unique filename
		fileName := fmt.Sprintf("admin_%d_%d%s", targetID, time.Now().UnixNano(), ext)
		filePath := filepath.Join(uploadDir, fileName)

		dst, err := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			http.Error(w, `{"error": "Error saving the file"}`, http.StatusInternalServerError)
			return
		}
		if _, err := io.Copy(dst, file); err != nil {
			dst.Close()
			os.Remove(filePath)
			http.Error(w, `{"error": "Error writing the file"}`, http.StatusInternalServerError)
			return
		}
		if err := dst.Close(); err != nil {
			os.Remove(filePath)
			http.Error(w, `{"error": "Error writing the file"}`, http.StatusInternalServerError)
			return
		}

		// Update database
		imageURL := "/uploads/" + fileName
		_, err = db.Exec("UPDATE admins SET profile_image = ? WHERE id = ? AND LOWER(TRIM(email)) = ?", imageURL, targetID, requesterEmail)
		if err != nil {
			os.Remove(filePath)
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}

		accountID, _, _ := resolveAdminAccount(db, targetID)
		if accountID <= 0 {
			accountID = targetID
		}
		RecordMediaOwner(db, fileName, accountID)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message":       "Profile image updated successfully",
			"profile_image": imageURL,
		})
	}
}

func generateUniqueDormCode(db *sql.DB) string {
	max := big.NewInt(1000000)
	for attempts := 0; attempts < 100; attempts++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			continue
		}
		code := fmt.Sprintf("%06d", n.Int64())
		var exists bool
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM admins WHERE dorm_code = ?)", code).Scan(&exists); err == nil && !exists {
			return code
		}
	}
	return fmt.Sprintf("%06d", time.Now().UnixNano()%1000000)
}

type publicSignupRequest struct {
	Name       string `json:"name"`
	Email      string `json:"email"`
	Password   string `json:"password"`
	OTP        string `json:"otp"`
	InviteCode string `json:"invite_code,omitempty"`
}

const (
	defaultMaxTenants        = 1000
	maxSignupOTPAttempts     = 5
	signupOTPExpiry          = 15 * time.Minute
	signupOTPIPRateLimit     = 5
	signupOTPEmailRateLimit  = 3
	signupCompleteIPRate     = 5
	signupCompleteEmailRate  = 5
)

var signupTxMu sync.Mutex

func ensureSignupVerificationsTable(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS signup_verifications (
		email TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		password_hash TEXT NOT NULL,
		otp_hash TEXT NOT NULL,
		ref_code TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		expires_at TEXT NOT NULL
	)`); err != nil {
		return err
	}
	_, _ = db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_admins_superadmin_email ON admins(LOWER(TRIM(email))) WHERE role = 'superadmin'`)
	return nil
}

func signupOTPSecret() []byte {
	if len(jwtSecretKey) > 0 {
		return jwtSecretKey
	}
	if secret := strings.TrimSpace(os.Getenv("JWT_SECRET")); secret != "" {
		return []byte(secret)
	}
	return []byte("dorminet-signup-otp-fallback-key")
}

func hashSignupOTP(email, otp string) string {
	mac := hmac.New(sha256.New, signupOTPSecret())
	_, _ = fmt.Fprintf(mac, "dorminet-signup-otp-v1\n%s\n%s", strings.ToLower(strings.TrimSpace(email)), strings.TrimSpace(otp))
	return "sha256:" + hex.EncodeToString(mac.Sum(nil))
}

func matchesSignupOTP(email, providedOTP, storedHash string) bool {
	expected := hashSignupOTP(email, providedOTP)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(storedHash)) == 1
}

func publicSignupEnabled() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("PUBLIC_SIGNUP_ENABLED")), "false")
}

func verifySignupInviteCode(provided string) bool {
	expected := strings.TrimSpace(os.Getenv("SIGNUP_INVITE_CODE"))
	if expected == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(provided)), []byte(expected)) == 1
}

func maxTenantsLimit() int {
	if raw := strings.TrimSpace(os.Getenv("MAX_TENANTS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			return parsed
		}
	}
	return defaultMaxTenants
}

func isSixDigitOTP(otp string) bool {
	if len(otp) != 6 {
		return false
	}
	for i := 0; i < len(otp); i++ {
		if otp[i] < '0' || otp[i] > '9' {
			return false
		}
	}
	return true
}

func sendSignupVerificationOTP(toEmail, otp, refCode string) error {
	apiKey := os.Getenv("RESEND_API_KEY")
	if apiKey == "" {
		if os.Getenv("GO_ENV") == "test" || strings.HasSuffix(os.Args[0], ".test") {
			return nil
		}
		return fmt.Errorf("RESEND_API_KEY is not set in .env")
	}
	client := resend.NewClient(apiKey)

	now := time.Now().In(time.FixedZone("ICT", 7*3600))
	monthsTh := []string{"มกราคม", "กุมภาพันธ์", "มีนาคม", "เมษายน", "พฤษภาคม", "มิถุนายน", "กรกฎาคม", "สิงหาคม", "กันยายน", "ตุลาคม", "พฤศจิกายน", "ธันวาคม"}
	timeStr := fmt.Sprintf("%d %s %d, %02d:%02d น.", now.Day(), monthsTh[now.Month()-1], now.Year(), now.Hour(), now.Minute())

	htmlContent := fmt.Sprintf(`<!DOCTYPE html>
<html lang="th">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>รหัสยืนยันการสมัครใช้งาน DormiNet</title>
<style>
body { margin: 0; padding: 0; background-color: #f4f5f7; font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif; color: #111827; }
.wrapper { padding: 40px 20px; }
.card { max-width: 560px; margin: 0 auto; background-color: #ffffff; border: 1px solid #e5e7eb; border-radius: 8px; }
.header { padding: 28px 36px; border-bottom: 1px solid #e5e7eb; text-align: center; }
.brand { font-size: 24px; font-weight: 700; color: #111827; }
.brand span { color: #4f46e5; }
.content { padding: 36px; }
.message { font-size: 15px; color: #4b5563; line-height: 1.6; margin-bottom: 24px; }
.otp-container { background-color: #f9fafb; border: 1px solid #e5e7eb; border-radius: 8px; padding: 24px; text-align: center; margin-bottom: 24px; }
.otp-label { font-size: 12px; font-weight: 600; color: #6b7280; text-transform: uppercase; letter-spacing: 1px; margin-bottom: 8px; }
.otp-number { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 38px; font-weight: 700; color: #4f46e5; letter-spacing: 10px; }
.otp-warning { margin-top: 12px; font-size: 13px; color: #4b5563; }
.details-table { width: 100%%; border-collapse: collapse; border: 1px solid #e5e7eb; border-radius: 6px; margin-bottom: 24px; }
.details-table td { padding: 12px 14px; border-bottom: 1px solid #e5e7eb; font-size: 14px; }
.details-table tr:last-child td { border-bottom: none; }
.key { color: #6b7280; }
.value { color: #111827; font-weight: 600; text-align: right; }
.footer { padding: 24px 36px; text-align: center; border-top: 1px solid #e5e7eb; font-size: 12px; color: #9ca3af; }
</style>
</head>
<body>
<div class="wrapper">
<div class="card">
<div class="header"><div class="brand">Dormi<span>Net</span></div></div>
<div class="content">
<p class="message">ขอบคุณที่สมัครใช้งาน DormiNet สำหรับบัญชี <b>%s</b> โปรดกรอกรหัสยืนยันตัวตน (OTP) ด้านล่างนี้เพื่อยืนยันอีเมลและเปิดใช้งานบัญชีเจ้าของหอพัก</p>
<div class="otp-container">
<div class="otp-label">รหัสยืนยันการสมัครสมาชิก (OTP)</div>
<div class="otp-number">%s</div>
<div class="otp-warning">รหัสนี้มีอายุ 15 นาที ห้ามเปิดเผยรหัสนี้แก่บุคคลอื่น</div>
</div>
<table class="details-table">
<tr><td class="key">รหัสอ้างอิง</td><td class="value">%s</td></tr>
<tr><td class="key">อีเมลที่สมัคร</td><td class="value">%s</td></tr>
<tr><td class="key">เวลาที่ร้องขอ</td><td class="value">%s</td></tr>
</table>
</div>
<div class="footer">อีเมลนี้ส่งโดยระบบอัตโนมัติของ DormiNet กรุณาอย่าตอบกลับ</div>
</div>
</div>
</body>
</html>`, html.EscapeString(toEmail), html.EscapeString(otp), html.EscapeString(refCode), html.EscapeString(toEmail), html.EscapeString(timeStr))

	params := &resend.SendEmailRequest{
		From:    "DormiNet <noreply@dorminet.studio>",
		To:      []string{toEmail},
		Subject: "รหัสยืนยันการสมัครใช้งาน DormiNet",
		Html:    htmlContent,
	}
	if _, err := client.Emails.Send(params); err != nil {
		return err
	}
	return nil
}

func RequestSignupOTPHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var req publicSignupRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			utils.WriteJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "ข้อมูลไม่ถูกต้อง"})
			return
		}

		req.Name = strings.TrimSpace(req.Name)
		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
		if len(req.Name) < 3 || !isValidEmail(req.Email) || !isValidPassword(req.Password) {
			utils.WriteJSON(w, http.StatusBadRequest, map[string]string{
				"status":  "error",
				"message": "กรุณาระบุชื่อ อีเมล และรหัสผ่าน 8-72 ตัวที่มีตัวอักษรกับตัวเลข",
			})
			return
		}

		if !publicSignupEnabled() {
			utils.WriteJSON(w, http.StatusForbidden, map[string]string{"status": "error", "message": "ปิดรับสมัครสมาชิกสาธารณะชั่วคราว"})
			return
		}
		if !verifySignupInviteCode(req.InviteCode) {
			utils.WriteJSON(w, http.StatusForbidden, map[string]string{"status": "error", "message": "รหัสเชิญสมัครสมาชิกไม่ถูกต้อง"})
			return
		}

		ipAttempts, err := recordAuthRateLimit(db, "signup-otp-ip", requestClientIP(r), time.Hour)
		if err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับระบบจำกัดอัตรา"})
			return
		}
		if ipAttempts > signupOTPIPRateLimit {
			utils.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"status": "error", "message": "ขอรหัส OTP บ่อยเกินไป กรุณาลองใหม่ภายหลัง"})
			return
		}
		emailAttempts, err := recordAuthRateLimit(db, "signup-otp-email", req.Email, time.Hour)
		if err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับระบบจำกัดอัตรา"})
			return
		}
		if emailAttempts > signupOTPEmailRateLimit {
			utils.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"status": "error", "message": "อีเมลนี้ขอรหัส OTP บ่อยเกินไป กรุณาลองใหม่ภายหลัง"})
			return
		}

		var exists bool
		if err := db.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM admins
			WHERE LOWER(TRIM(username)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
		)`, req.Name, req.Name, req.Name).Scan(&exists); err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
			return
		}
		if exists {
			utils.WriteJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"})
			return
		}

		if err := db.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM admins
			WHERE LOWER(TRIM(email)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(username)) = LOWER(TRIM(?))
		)`, req.Email, req.Email, req.Email).Scan(&exists); err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
			return
		}
		if exists {
			utils.WriteJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"})
			return
		}

		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถเข้ารหัสรหัสผ่านได้"})
			return
		}

		otp, err := generateOTP()
		if err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถสร้างรหัส OTP ได้"})
			return
		}
		refBytes := make([]byte, 2)
		_, _ = rand.Read(refBytes)
		refCode := fmt.Sprintf("SIGNUP-%s-%X", time.Now().In(time.FixedZone("ICT", 7*3600)).Format("20060102"), refBytes)

		if err := ensureSignupVerificationsTable(db); err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
			return
		}

		expiresAt := time.Now().UTC().Add(signupOTPExpiry).Format(rateLimitTimeFormat)
		if _, err := db.Exec(`
			INSERT INTO signup_verifications (email, name, password_hash, otp_hash, ref_code, attempts, expires_at)
			VALUES (?, ?, ?, ?, ?, 0, ?)
			ON CONFLICT(email) DO UPDATE SET
				name = excluded.name,
				password_hash = excluded.password_hash,
				otp_hash = excluded.otp_hash,
				ref_code = excluded.ref_code,
				attempts = 0,
				expires_at = excluded.expires_at
		`, req.Email, req.Name, string(hashedPassword), hashSignupOTP(req.Email, otp), refCode, expiresAt); err != nil {
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถบันทึกรหัสยืนยันได้"})
			return
		}

		if err := sendSignupVerificationOTP(req.Email, otp, refCode); err != nil {
			log.Printf("Failed to send signup verification OTP to %s: %v", req.Email, err)
			utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถส่งอีเมลยืนยันได้ กรุณาลองใหม่"})
			return
		}

		utils.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"status":   "verification_required",
			"ref_code": refCode,
			"email":    req.Email,
		})
	}
}

func completePublicSignup(db *sql.DB, w http.ResponseWriter, r *http.Request, req publicSignupRequest, tokenLifetime time.Duration) {
	req.Name = strings.TrimSpace(req.Name)
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.OTP = strings.TrimSpace(req.OTP)

	if len(req.Name) < 3 || !isValidPassword(req.Password) || !isValidEmail(req.Email) {
		utils.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"status":  "error",
			"message": "กรุณาระบุชื่อ อีเมล และรหัสผ่าน 8-72 ตัวที่มีตัวอักษรกับตัวเลข",
		})
		return
	}

	if !publicSignupEnabled() {
		utils.WriteJSON(w, http.StatusForbidden, map[string]string{"status": "error", "message": "ปิดรับสมัครสมาชิกสาธารณะชั่วคราว"})
		return
	}
	if !verifySignupInviteCode(req.InviteCode) {
		utils.WriteJSON(w, http.StatusForbidden, map[string]string{"status": "error", "message": "รหัสเชิญสมัครสมาชิกไม่ถูกต้อง"})
		return
	}

	ipAttempts, err := recordAuthRateLimit(db, "register-ip", requestClientIP(r), time.Hour)
	if err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับระบบจำกัดอัตรา"})
		return
	}
	if ipAttempts > signupCompleteIPRate {
		utils.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"status": "error", "message": "สมัครบัญชีบ่อยเกินไป กรุณาลองใหม่ภายหลัง"})
		return
	}
	emailAttempts, err := recordAuthRateLimit(db, "register-email", req.Email, time.Hour)
	if err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับระบบจำกัดอัตรา"})
		return
	}
	if emailAttempts > signupCompleteEmailRate {
		utils.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"status": "error", "message": "อีเมลนี้ทำรายการสมัครสมาชิกบ่อยเกินไป กรุณาลองใหม่ภายหลัง"})
		return
	}

	if req.OTP == "" {
		utils.WriteJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "กรุณากรอกรหัส OTP ยืนยันอีเมล"})
		return
	}
	if !isSixDigitOTP(req.OTP) {
		utils.WriteJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "รหัส OTP ต้องเป็นตัวเลข 6 หลัก"})
		return
	}

	if err := ensureSignupVerificationsTable(db); err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
		return
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถเข้ารหัสรหัสผ่านได้"})
		return
	}

	signupTxMu.Lock()
	defer signupTxMu.Unlock()

	var storedOTPHash, expiresAtStr string
	var otpAttempts int
	err = db.QueryRow(`SELECT otp_hash, attempts, expires_at FROM signup_verifications WHERE email = ?`, req.Email).Scan(&storedOTPHash, &otpAttempts, &expiresAtStr)
	if err == sql.ErrNoRows {
		utils.WriteJSON(w, http.StatusUnauthorized, map[string]string{"status": "error", "message": "กรุณาขอรหัส OTP ยืนยันอีเมลก่อนสมัครสมาชิก"})
		return
	}
	if err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
		return
	}
	if otpAttempts >= maxSignupOTPAttempts {
		utils.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"status": "error", "message": "กรอกรหัส OTP ผิดเกินจำนวนครั้งที่กำหนด กรุณาขอรหัสใหม่"})
		return
	}
	expiresAt, parseErr := time.Parse(rateLimitTimeFormat, expiresAtStr)
	if parseErr != nil {
		expiresAt, parseErr = time.Parse(time.RFC3339, expiresAtStr)
	}
	if parseErr != nil || time.Now().UTC().After(expiresAt) {
		_, _ = db.Exec("DELETE FROM signup_verifications WHERE email = ?", req.Email)
		utils.WriteJSON(w, http.StatusUnauthorized, map[string]string{"status": "error", "message": "รหัส OTP หมดอายุแล้ว กรุณาขอรหัสใหม่"})
		return
	}
	if !matchesSignupOTP(req.Email, req.OTP, storedOTPHash) {
		_, _ = db.Exec("UPDATE signup_verifications SET attempts = attempts + 1 WHERE email = ?", req.Email)
		if otpAttempts+1 >= maxSignupOTPAttempts {
			utils.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"status": "error", "message": "กรอกรหัส OTP ผิดเกินจำนวนครั้งที่กำหนด กรุณาขอรหัสใหม่"})
			return
		}
		utils.WriteJSON(w, http.StatusUnauthorized, map[string]string{"status": "error", "message": "รหัส OTP ไม่ถูกต้อง"})
		return
	}

	dormCode := generateUniqueDormCode(db)
	tx, err := db.Begin()
	if err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถสร้างบัญชีได้"})
		return
	}
	defer tx.Rollback()

	// Check email and username uniqueness inside the serialized write transaction.
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM admins
		WHERE LOWER(TRIM(email)) = LOWER(TRIM(?))
		   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
		   OR LOWER(TRIM(username)) = LOWER(TRIM(?))
	)`, req.Email, req.Email, req.Email).Scan(&exists); err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
		return
	}
	if exists {
		utils.WriteJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"})
		return
	}

	if err := tx.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM admins
		WHERE LOWER(TRIM(username)) = LOWER(TRIM(?))
		   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
		   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
	)`, req.Name, req.Name, req.Name).Scan(&exists); err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
		return
	}
	if exists {
		utils.WriteJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"})
		return
	}

	var tenantCount int
	if err := tx.QueryRow("SELECT COUNT(*) FROM admins WHERE role = 'superadmin'").Scan(&tenantCount); err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "เกิดข้อผิดพลาดกับฐานข้อมูล"})
		return
	}
	if tenantCount >= maxTenantsLimit() {
		utils.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error", "message": "ขณะนี้ระบบรองรับจำนวนหอพักเต็มขีดจำกัดแล้ว"})
		return
	}

	delRes, err := tx.Exec("DELETE FROM signup_verifications WHERE email = ? AND otp_hash = ?", req.Email, storedOTPHash)
	if err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถยืนยันรายการสมัครได้"})
		return
	}
	if deleted, _ := delRes.RowsAffected(); deleted != 1 {
		utils.WriteJSON(w, http.StatusUnauthorized, map[string]string{"status": "error", "message": "รหัส OTP ถูกใช้งานไปแล้วหรือหมดอายุ"})
		return
	}

	result, err := tx.Exec(
		"INSERT INTO admins (username, password, role, email, backup_email, dorm_code) VALUES (?, ?, 'superadmin', ?, '', ?)",
		req.Name, string(hashedPassword), req.Email, dormCode,
	)
	if err != nil {
		utils.WriteJSON(w, http.StatusConflict, map[string]string{"status": "error", "message": "ไม่สามารถสร้างบัญชีได้ หรือข้อมูลซ้ำซ้อน"})
		return
	}
	if err := tx.Commit(); err != nil {
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถสร้างบัญชีได้"})
		return
	}

	adminID, _ := result.LastInsertId()
	if _, err := GetTenantDB(int(adminID)); err != nil {
		_, _ = db.Exec("DELETE FROM admins WHERE id = ?", adminID)
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "ไม่สามารถสร้างฐานข้อมูลหอพักได้"})
		return
	}

	tokenString, err := issueSessionToken(db, int(adminID), req.Name, "superadmin", tokenLifetime)
	if err != nil {
		_, _ = db.Exec("DELETE FROM admins WHERE id = ?", adminID)
		utils.WriteJSON(w, http.StatusInternalServerError, map[string]string{"status": "error", "message": "สร้าง Token ล้มเหลว"})
		return
	}

	utils.WriteJSON(w, http.StatusOK, map[string]interface{}{
		"status":     "success",
		"message":    "สมัครสมาชิกสำเร็จ",
		"token":      tokenString,
		"name":       req.Name,
		"email":      req.Email,
		"admin_id":   int(adminID),
		"account_id": int(adminID),
		"role":       "superadmin",
	})
}

func RegisterHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var req publicSignupRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			utils.WriteJSON(w, http.StatusBadRequest, map[string]string{"status": "error", "message": "ข้อมูลไม่ถูกต้อง"})
			return
		}
		completePublicSignup(db, w, r, req, 24*time.Hour)
	}
}

func ensureOneTimeTokensTable(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS one_time_tokens (
		jti TEXT PRIMARY KEY,
		purpose TEXT NOT NULL,
		admin_id INTEGER NOT NULL,
		expires_at TEXT NOT NULL,
		consumed_at TEXT
	)`)
	return err
}

func storeOneTimeToken(db *sql.DB, jti, purpose string, adminID int, expiresAt time.Time) error {
	if err := ensureOneTimeTokensTable(db); err != nil {
		return err
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	_, _ = db.Exec("DELETE FROM one_time_tokens WHERE expires_at <= ?", now)
	_, err := db.Exec(
		"INSERT INTO one_time_tokens (jti, purpose, admin_id, expires_at) VALUES (?, ?, ?, ?)",
		jti, purpose, adminID, expiresAt.UTC().Format("2006-01-02T15:04:05.000000000Z"),
	)
	return err
}

func consumeOneTimeToken(db *sql.DB, jti, purpose string) bool {
	if jti == "" {
		return false
	}
	if err := ensureOneTimeTokensTable(db); err != nil {
		return false
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	res, err := db.Exec(
		"UPDATE one_time_tokens SET consumed_at = ? WHERE jti = ? AND purpose = ? AND consumed_at IS NULL AND expires_at > ?",
		now, jti, purpose, now,
	)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

func GenerateInviteTokenHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Only superadmin can invite new staff into their own dormitory tenant
		requesterID, requesterRole, requesterEmail, err := currentAdminScope(db, r)
		if err != nil || requesterRole != "superadmin" {
			http.Error(w, `{"error": "Unauthorized"}`, http.StatusForbidden)
			return
		}

		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			http.Error(w, `{"error": "Could not generate token"}`, http.StatusInternalServerError)
			return
		}
		jti := hex.EncodeToString(nonce)
		expirationTime := time.Now().Add(5 * time.Minute)
		if err := storeOneTimeToken(db, jti, "invite", requesterID, expirationTime); err != nil {
			http.Error(w, `{"error": "Could not store invite token"}`, http.StatusInternalServerError)
			return
		}

		claims := jwt.MapClaims{
			"username":    "invite",
			"role":        "invite",
			"jti":         jti,
			"owner_id":    requesterID,
			"owner_email": requesterEmail,
			"exp":         expirationTime.Unix(),
		}

		token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		tokenString, err := token.SignedString(getJWTSecret())
		if err != nil {
			http.Error(w, `{"error": "Could not generate token"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"invite_token": tokenString,
			"expires_in":   "300",
		})
	}
}

// RegisterOpenLocalHandler allows registration ONLY if the client is on the local subnet.
func RegisterOpenLocalHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Security Check: Ensure client is on local subnet
		ipStr, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ipStr = r.RemoteAddr
		}
		if !isLocalIP(ipStr) {
			http.Error(w, `{"error": "ไม่อนุญาตให้สมัครสมาชิกจากภายนอกเครือข่าย"}`, http.StatusForbidden)
			return
		}

		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}

		if len(req.Username) < 4 || len(req.Password) < 4 {
			http.Error(w, `{"error": "Username and password must be at least 4 characters"}`, http.StatusBadRequest)
			return
		}

		// Check if username exists
		var exists bool
		err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM admins WHERE username = ?)", req.Username).Scan(&exists)
		if err != nil {
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}
		if exists {
			http.Error(w, `{"error": "ชื่อผู้ใช้นี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
			return
		}

		// Hash password and insert
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, `{"error": "Failed to hash password"}`, http.StatusInternalServerError)
			return
		}

		_, err = db.Exec("INSERT INTO admins (username, password, role) VALUES (?, ?, 'services')", req.Username, hashedPassword)
		if err != nil {
			http.Error(w, `{"error": "Failed to create user"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message": "สมัครสมาชิกสำเร็จ สามารถเข้าสู่ระบบได้ทันที",
		})
	}
}

func RegisterWithInviteHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			InviteToken string `json:"invite_token"`
			Username    string `json:"username"`
			Password    string `json:"password"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}
		if !allowRequestAttempt(r, "invite-register-ip", 10, 15*time.Minute) {
			http.Error(w, `{"error": "ทำรายการบ่อยเกินไป กรุณารอ 15 นาที"}`, http.StatusTooManyRequests)
			return
		}

		claims, err := parsePurposeToken(req.InviteToken, "invite")
		if err != nil {
			http.Error(w, `{"error": "QR Code หมดอายุหรือไม่ถูกต้อง กรุณาให้เครื่องแม่สร้างใหม่"}`, http.StatusUnauthorized)
			return
		}
		jti, _ := claims["jti"].(string)
		ownerEmail, _ := claims["owner_email"].(string)
		ownerEmail = strings.ToLower(strings.TrimSpace(ownerEmail))
		if ownerEmail == "" {
			http.Error(w, `{"error": "QR Code ไม่ระบุขอบเขตหอพัก กรุณาสร้างใหม่"}`, http.StatusUnauthorized)
			return
		}

		// Basic Validation
		req.Username = strings.TrimSpace(req.Username)
		if req.Username == "" || req.Password == "" {
			http.Error(w, `{"error": "กรุณากรอกข้อมูลให้ครบถ้วน"}`, http.StatusBadRequest)
			return
		}
		if !isValidPassword(req.Password) {
			http.Error(w, `{"error": "รหัสผ่านต้องมีความยาวอย่างน้อย 8 ตัวอักษร และประกอบด้วยตัวอักษรและตัวเลข"}`, http.StatusBadRequest)
			return
		}

		var nameCollision bool
		if err := db.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM admins
			WHERE LOWER(TRIM(username)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(email)) = LOWER(TRIM(?))
			   OR LOWER(TRIM(backup_email)) = LOWER(TRIM(?))
		)`, req.Username, req.Username, req.Username).Scan(&nameCollision); err != nil {
			http.Error(w, `{"error": "Database error"}`, http.StatusInternalServerError)
			return
		}
		if nameCollision {
			http.Error(w, `{"error": "ชื่อผู้ใช้หรืออีเมลนี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
			return
		}

		if !consumeOneTimeToken(db, jti, "invite") {
			http.Error(w, `{"error": "QR Code ถูกใช้งานไปแล้วหรือหมดอายุ กรุณาสร้างใหม่"}`, http.StatusUnauthorized)
			return
		}

		// Hash password
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, `{"error": "Failed to hash password"}`, http.StatusInternalServerError)
			return
		}

		// Insert into DB scoped to the inviting superadmin's email with default role 'dorm'
		_, err = db.Exec("INSERT INTO admins (username, email, password, role) VALUES (?, ?, ?, ?)", req.Username, ownerEmail, string(hashedPassword), "dorm")
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				http.Error(w, `{"error": "ชื่อผู้ใช้นี้ถูกใช้งานแล้ว"}`, http.StatusConflict)
				return
			}
			http.Error(w, `{"error": "Failed to create user"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"message": "สมัครสมาชิกสำเร็จ",
		})
	}
}

// GenerateLoginTokenHandler generates a short-lived token for an existing user to login via QR code
func GenerateLoginTokenHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Only superadmin can generate one-time QR login tokens for staff within the SAME tenant
		requesterID, requesterRole, requesterEmail, err := currentAdminScope(db, r)
		if err != nil || requesterRole != "superadmin" {
			http.Error(w, `{"error": "Unauthorized"}`, http.StatusForbidden)
			return
		}

		var req struct {
			TargetUsername string `json:"target_username"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}

		req.TargetUsername = strings.TrimSpace(req.TargetUsername)
		if req.TargetUsername == "" {
			http.Error(w, `{"error": "Target username is required"}`, http.StatusBadRequest)
			return
		}

		// Verify target user exists and belongs to the same tenant (and is not another superadmin)
		var targetID int
		var targetRole, targetEmail string
		err = db.QueryRow("SELECT id, COALESCE(role, 'services'), COALESCE(email, '') FROM admins WHERE username = ?", req.TargetUsername).Scan(&targetID, &targetRole, &targetEmail)
		if err != nil {
			http.Error(w, `{"error": "User not found"}`, http.StatusNotFound)
			return
		}
		targetEmail = strings.ToLower(strings.TrimSpace(targetEmail))
		if targetEmail == "" || targetEmail != requesterEmail || (targetRole == "superadmin" && targetID != requesterID) {
			http.Error(w, `{"error": "Forbidden: Cannot generate login token outside your dormitory scope"}`, http.StatusForbidden)
			return
		}

		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			http.Error(w, `{"error": "Could not generate token"}`, http.StatusInternalServerError)
			return
		}
		jti := hex.EncodeToString(nonce)
		expirationTime := time.Now().Add(1 * time.Minute)
		if err := storeOneTimeToken(db, jti, "login_qr", targetID, expirationTime); err != nil {
			http.Error(w, `{"error": "Could not store login token"}`, http.StatusInternalServerError)
			return
		}

		claims := jwt.MapClaims{
			"username": req.TargetUsername,
			"role":     "login_qr", // specific role for QR login
			"jti":      jti,
			"exp":      expirationTime.Unix(),
		}

		token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		tokenString, err := token.SignedString(getJWTSecret())
		if err != nil {
			http.Error(w, `{"error": "Could not generate token"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"login_token": tokenString,
			"expires_in":  "60",
		})
	}
}

// LoginWithQRHandler logs a user in using a valid single-use login_token
func LoginWithQRHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			LoginToken string `json:"login_token"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error": "Invalid request"}`, http.StatusBadRequest)
			return
		}
		if !allowRequestAttempt(r, "qr-login", 10, 15*time.Minute) {
			http.Error(w, `{"error": "ลองเข้าสู่ระบบบ่อยเกินไป กรุณารอ 15 นาที"}`, http.StatusTooManyRequests)
			return
		}

		claims, err := parsePurposeToken(req.LoginToken, "login_qr")
		if err != nil {
			http.Error(w, `{"error": "QR Code หมดอายุหรือไม่ถูกต้อง กรุณาสร้างใหม่"}`, http.StatusUnauthorized)
			return
		}

		username, _ := claims["username"].(string)
		jti, _ := claims["jti"].(string)
		if username == "" || jti == "" {
			http.Error(w, `{"error": "QR Code ไม่สมบูรณ์"}`, http.StatusBadRequest)
			return
		}
		if !consumeOneTimeToken(db, jti, "login_qr") {
			http.Error(w, `{"error": "QR Code ถูกใช้งานไปแล้วหรือหมดอายุ กรุณาสร้างใหม่"}`, http.StatusUnauthorized)
			return
		}

		// Check if user still exists and get their info
		var id int
		var userRole, profileImage string
		var mustChangePassword int
		err = db.QueryRow("SELECT id, role, COALESCE(profile_image, ''), COALESCE(must_change_password, 0) FROM admins WHERE username = ?", username).Scan(&id, &userRole, &profileImage, &mustChangePassword)
		if err != nil {
			http.Error(w, `{"error": "ไม่พบบัญชีผู้ใช้นี้ในระบบ"}`, http.StatusUnauthorized)
			return
		}
		accountID, _, _ := resolveAdminAccount(db, id)
		if accountID <= 0 {
			accountID = id
		}
		if mustChangePassword == 1 {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"id":                      id,
				"account_id":              accountID,
				"require_password_change": true,
				"username":                username,
				"role":                    userRole,
				"profile_image":           profileImage,
				"must_change_password":    true,
			})
			return
		}

		// Generate the real revocable session token.
		tokenString, err := issueSessionToken(db, id, username, userRole, 24*time.Hour)
		if err != nil {
			http.Error(w, `{"error": "Could not generate session token"}`, http.StatusInternalServerError)
			return
		}

		// Update last_active
		_, _ = db.Exec("UPDATE admins SET last_active = ? WHERE id = ?", time.Now().Format("2006-01-02 15:04:05"), id)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"id":                   id,
			"account_id":           accountID,
			"token":                tokenString,
			"username":             username,
			"role":                 userRole,
			"profile_image":        profileImage,
			"must_change_password": false,
		})
	}
}
