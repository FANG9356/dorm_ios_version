package handlers

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
	"github.com/makiuchi-d/gozxing/qrcode/decoder"
)

//go:embed assets/qr_brand_logo.png
var qrBrandLogoPNG []byte

const lineMediaURLLifetime = 24 * time.Hour

// SignedLineMediaURL creates a short-lived capability URL for LINE's servers.
// The raw uploads directory stays private; only a correctly signed filename can
// be fetched without an administrator session.
func SignedLineMediaURL(baseURL, storedPath string, now time.Time) (string, error) {
	fileName := mediaFileName(storedPath)
	if fileName == "" {
		return "", fmt.Errorf("invalid media path")
	}
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return "", fmt.Errorf("missing public base URL")
	}
	expires := now.Add(lineMediaURLLifetime).Unix()
	signature := signLineMedia(fileName, expires)
	return fmt.Sprintf("%s/line-media/%s?expires=%d&sig=%s", baseURL, url.PathEscape(fileName), expires, signature), nil
}

func signLineMedia(fileName string, expires int64) string {
	mac := hmac.New(sha256.New, getJWTSecret())
	_, _ = fmt.Fprintf(mac, "dorminet-line-media-v1\n%s\n%d", fileName, expires)
	return hex.EncodeToString(mac.Sum(nil))
}

func mediaFileName(storedPath string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(storedPath, "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "/uploads/")
	cleaned = strings.TrimPrefix(cleaned, "uploads/")
	if cleaned == "" || cleaned == "." || filepath.Base(cleaned) != cleaned {
		return ""
	}
	return cleaned
}

func qrSigningSecret() []byte {
	if len(jwtSecretKey) > 0 {
		return jwtSecretKey
	}
	if secret := strings.TrimSpace(os.Getenv("JWT_SECRET")); len(secret) >= 32 {
		return []byte(secret)
	}
	if os.Getenv("GO_ENV") == "test" || strings.HasSuffix(os.Args[0], ".test") {
		return []byte("dorminet-test-only-qr-signing-key-32b")
	}
	return getJWTSecret()
}

func signLineQR(payload string, expires int64) string {
	mac := hmac.New(sha256.New, qrSigningSecret())
	_, _ = fmt.Fprintf(mac, "dorminet-line-qr-v1\n%s\n%d", payload, expires)
	return hex.EncodeToString(mac.Sum(nil))
}

// SignedLineQRURL creates a short-lived HMAC-signed URL served locally via /line-qr
// instead of sending PromptPay QR payloads to third-party QR generators.
func SignedLineQRURL(payload string) string {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		return ""
	}
	baseURL := strings.TrimSpace(GetBaseURLFromWebhook())
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL"))
	}
	if baseURL == "" {
		baseURL = "https://dorminet.studio"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	expires := time.Now().Add(lineMediaURLLifetime).Unix()
	signature := signLineQR(payload, expires)
	return fmt.Sprintf("%s/line-qr?data=%s&expires=%d&sig=%s", baseURL, url.QueryEscape(payload), expires, signature)
}

// HandleSignedLineQR generates and serves PromptPay QR PNGs locally when the
// request carries a valid non-expired HMAC signature.
func HandleSignedLineQR() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		payload := r.URL.Query().Get("data")
		expires, err := strconv.ParseInt(r.URL.Query().Get("expires"), 10, 64)
		providedSignature, decodeErr := hex.DecodeString(r.URL.Query().Get("sig"))
		expectedSignature, expectedDecodeErr := hex.DecodeString(signLineQR(payload, expires))
		if strings.TrimSpace(payload) == "" || len(payload) > 1024 || err != nil || decodeErr != nil || expectedDecodeErr != nil ||
			time.Now().Unix() > expires || !hmac.Equal(providedSignature, expectedSignature) {
			http.Error(w, "QR not found", http.StatusNotFound)
			return
		}
		pngBytes, err := renderBrandedLineQRPNG(payload)
		if err != nil {
			http.Error(w, "QR generation failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(pngBytes)
		}
	}
}

func renderBrandedLineQRPNG(payload string) ([]byte, error) {
	const qrSize = 420
	hints := map[gozxing.EncodeHintType]interface{}{
		gozxing.EncodeHintType_ERROR_CORRECTION: decoder.ErrorCorrectionLevel_H,
		gozxing.EncodeHintType_MARGIN:           2,
	}
	writer := qrcode.NewQRCodeWriter()
	matrix, err := writer.Encode(payload, gozxing.BarcodeFormat_QR_CODE, qrSize, qrSize, hints)
	if err != nil {
		return nil, err
	}

	canvas := image.NewRGBA(image.Rect(0, 0, qrSize, qrSize))
	draw.Draw(canvas, canvas.Bounds(), matrix, image.Point{}, draw.Src)

	if len(qrBrandLogoPNG) > 0 {
		if logoImg, err := png.Decode(bytes.NewReader(qrBrandLogoPNG)); err == nil {
			lb := logoImg.Bounds()
			offset := image.Pt((qrSize-lb.Dx())/2, (qrSize-lb.Dy())/2)
			draw.Draw(canvas, image.Rect(offset.X, offset.Y, offset.X+lb.Dx(), offset.Y+lb.Dy()), logoImg, lb.Min, draw.Over)
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// HandleSignedLineMedia serves a private upload only while its HMAC URL is
// valid. This is intentionally outside /api because LINE cannot send the app's
// administrator JWT when it fetches an image for a chat message.
func HandleSignedLineMedia() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		fileName := mediaFileName(strings.TrimPrefix(r.URL.Path, "/line-media/"))
		expires, err := strconv.ParseInt(r.URL.Query().Get("expires"), 10, 64)
		providedSignature, decodeErr := hex.DecodeString(r.URL.Query().Get("sig"))
		expectedSignature, expectedDecodeErr := hex.DecodeString(signLineMedia(fileName, expires))
		if fileName == "" || err != nil || decodeErr != nil || expectedDecodeErr != nil ||
			time.Now().Unix() > expires || !hmac.Equal(providedSignature, expectedSignature) {
			http.Error(w, "Media not found", http.StatusNotFound)
			return
		}
		servePrivateUpload(w, r, fileName, "public, max-age=300", false)
	}
}

// HandleLegacyPublicUploadsDisabled prevents the SPA fallback from returning
// index.html for old /uploads URLs after public file serving is disabled.
func HandleLegacyPublicUploadsDisabled(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "Media not found", http.StatusNotFound)
}

// HandleTenantMedia serves payment, maintenance, and same-tenant admin profile
// images only when the authenticated account references the requested file.
func HandleTenantMedia(master *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		rawPath := strings.TrimPrefix(r.URL.Path, "/api/media/")
		rawPath = strings.TrimPrefix(strings.ReplaceAll(rawPath, "\\", "/"), "/")
		rawPath = strings.TrimPrefix(rawPath, "uploads/")
		rawPath = strings.TrimPrefix(rawPath, "profiles/")
		fileName := mediaFileName(rawPath)
		if fileName == "" {
			http.Error(w, "Invalid media path", http.StatusBadRequest)
			return
		}
		tenantDB, err := RequestTenantDB(r, master)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}
		_, accountID, _, accErr := resolveSyncAccount(master, r)
		if accErr == nil && accountID > 0 {
			ownedByOther, ownerErr := mediaOwnedByOtherTenant(master, fileName, accountID)
			if ownerErr != nil {
				http.Error(w, "Media lookup failed", http.StatusInternalServerError)
				return
			}
			if ownedByOther {
				http.Error(w, "Media not found", http.StatusNotFound)
				return
			}
		}
		allowed, err := tenantReferencesMedia(tenantDB, fileName)
		if err != nil {
			http.Error(w, "Media lookup failed", http.StatusInternalServerError)
			return
		}
		allowedByAdmin := false
		if !allowed && accErr == nil && accountID > 0 {
			allowedByAdmin, err = tenantAdminReferencesMedia(master, accountID, fileName)
			if err != nil {
				http.Error(w, "Media lookup failed", http.StatusInternalServerError)
				return
			}
		}
		if !allowed && !allowedByAdmin {
			http.Error(w, "Media not found", http.StatusNotFound)
			return
		}
		servePrivateUpload(w, r, fileName, "private, max-age=300", allowedByAdmin)
	}
}

func tenantAdminReferencesMedia(master *sql.DB, accountID int, fileName string) (bool, error) {
	if master == nil || accountID <= 0 || fileName == "" {
		return false, nil
	}
	withUploadPrefix := "/uploads/" + fileName
	withLegacyProfilePrefix := "/uploads/profiles/" + fileName
	var allowed bool
	err := master.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM admins a
		WHERE (
			a.id = ?
			OR (
				COALESCE(TRIM(a.email), '') != ''
				AND LOWER(TRIM(a.email)) = (
					SELECT LOWER(TRIM(email)) FROM admins WHERE id = ? AND COALESCE(TRIM(email), '') != ''
				)
			)
		)
		AND a.profile_image IN (?, ?, ?)
	)`, accountID, accountID, fileName, withUploadPrefix, withLegacyProfilePrefix).Scan(&allowed)
	return allowed, err
}

func servePrivateUpload(w http.ResponseWriter, r *http.Request, fileName, cacheControl string, allowLegacyProfileDir bool) {
	file, err := os.Open(filepath.Join("uploads", fileName))
	if err != nil && allowLegacyProfileDir && os.IsNotExist(err) {
		file, err = os.Open(filepath.Join("uploads", "profiles", fileName))
	}
	if err != nil {
		http.Error(w, "Media not found", http.StatusNotFound)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "Media not found", http.StatusNotFound)
		return
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		http.Error(w, "Media unavailable", http.StatusInternalServerError)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "Media unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("X-Content-SHA256", hex.EncodeToString(digest.Sum(nil)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, fileName, info.ModTime(), file)
}

func ensureMediaObjectsTable(master *sql.DB) error {
	if master == nil {
		return nil
	}
	_, err := master.Exec(`CREATE TABLE IF NOT EXISTS media_objects (
		filename TEXT PRIMARY KEY,
		account_id INTEGER NOT NULL,
		created_at TEXT NOT NULL
	)`)
	return err
}

// RecordMediaOwner binds an uploaded filename to its owning tenant account_id
// so another tenant cannot read or delete it by injecting the filename.
func RecordMediaOwner(master *sql.DB, storedPath string, accountID int) {
	if master == nil || accountID <= 0 {
		return
	}
	fileName := mediaFileName(storedPath)
	if fileName == "" {
		return
	}
	if ensureMediaObjectsTable(master) != nil {
		return
	}
	_, _ = master.Exec(
		`INSERT OR IGNORE INTO media_objects (filename, account_id, created_at) VALUES (?, ?, ?)`,
		fileName, accountID, time.Now().UTC().Format(time.RFC3339),
	)
}

func mediaOwnedByOtherTenant(master *sql.DB, fileName string, accountID int) (bool, error) {
	if master == nil || accountID <= 0 {
		return false, nil
	}
	var ownerID int
	err := master.QueryRow(`SELECT account_id FROM media_objects WHERE filename = ?`, fileName).Scan(&ownerID)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return false, nil
		}
		return false, err
	}
	return ownerID != accountID, nil
}

func tenantReferencesMedia(db *sql.DB, fileName string) (bool, error) {
	withUploadPrefix := "/uploads/" + fileName
	var allowed bool
	err := db.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM payments p
		WHERE p.slip_path IN (?, ?)
		   OR EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(p.slip_path_array) THEN p.slip_path_array ELSE '[]' END)
		              WHERE value IN (?, ?))
		UNION ALL
		SELECT 1 FROM maintenances m
		WHERE m.slip_path IN (?, ?)
		   OR instr(',' || REPLACE(COALESCE(m.issue_image, ''), '/uploads/', '') || ',', ',' || ? || ',') > 0
		UNION ALL
		SELECT 1 FROM users u
		WHERE EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(u.booking_slips) THEN u.booking_slips ELSE '[]' END)
		              WHERE value IN (?, ?))
		UNION ALL
		SELECT 1 FROM room_conditions c
		WHERE c.image_path IN (?, ?)
	)`, fileName, withUploadPrefix, fileName, withUploadPrefix,
		fileName, withUploadPrefix, fileName, fileName, withUploadPrefix,
		fileName, withUploadPrefix).Scan(&allowed)
	if err != nil || allowed {
		return allowed, err
	}
	// Also check deposit_refunds.slip_path if present in schema so refund slips are never orphaned/deleted.
	var refundRef bool
	refundErr := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM deposit_refunds d WHERE d.slip_path IN (?, ?))`, fileName, withUploadPrefix).Scan(&refundRef)
	if refundErr == nil && refundRef {
		return true, nil
	}
	return false, nil
}
