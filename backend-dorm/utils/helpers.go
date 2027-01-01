package utils

import (
	"database/sql"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

var allowedUploadExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".pdf": true,
	".webp": true, ".mp4": true, ".mov": true,
}

func IsAllowedUploadExt(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	return allowedUploadExts[ext]
}

func IsSafeBackupName(name string) bool {
	if name == "" || filepath.Base(name) != name {
		return false
	}
	if strings.ToLower(filepath.Ext(name)) != ".zip" {
		return false
	}
	return strings.HasPrefix(name, "backup_") || strings.HasPrefix(name, "server_backup_")
}

func IsSafeZipEntry(name string) (string, bool) {
	clean := filepath.ToSlash(filepath.Clean(name))
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return "", false
	}
	if clean == "data.json" {
		return clean, true
	}
	if strings.HasPrefix(clean, "uploads/") {
		return clean, true
	}
	return "", false
}

const defaultCORSAllowedOrigins = "https://dorminet.studio,https://liff.line.me"

func allowedCORSOrigins() []string {
	raw := strings.TrimSpace(os.Getenv("CORS_ALLOWED_ORIGINS"))
	if raw == "" {
		raw = defaultCORSAllowedOrigins
	}
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimRight(strings.TrimSpace(part), "/")
		if trimmed != "" {
			origins = append(origins, trimmed)
		}
	}
	return origins
}

// ApplyCORS validates the request Origin against CORS_ALLOWED_ORIGINS
// (defaulting to https://dorminet.studio,https://liff.line.me) and sets
// Access-Control-Allow-Origin + Vary: Origin without wildcarding.
func ApplyCORS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	if r == nil {
		return
	}
	origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
	if origin == "" {
		return
	}
	for _, allowed := range allowedCORSOrigins() {
		if allowed == origin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			return
		}
	}
}

func EnableCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, post-check=0, pre-check=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
}

func WriteJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func RollbackOnErr(tx *sql.Tx, err *error) {
	if *err != nil {
		tx.Rollback()
	}
}

func SaveUploadedFile(file multipart.File, destPath string) error {
	dst, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer dst.Close()

	if _, err := io.Copy(dst, file); err != nil {
		// Attempt to remove the partially written file on error
		os.Remove(destPath)
		return err
	}
	return nil
}
