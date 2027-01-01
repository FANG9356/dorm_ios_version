package handlers

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"dorm_os/utils"
)

// ResidentMessage represents a single 1-on-1 message between a resident (LINE) and an admin.
type ResidentMessage struct {
	ID         int    `json:"id"`
	UserID     int    `json:"user_id"`
	RoomNumber string `json:"room_number"`
	LineUserID string `json:"line_user_id"`
	SenderRole string `json:"sender_role"`
	SenderName string `json:"sender_name"`
	Message    string `json:"message"`
	IsRead     bool   `json:"is_read"`
	CreatedAt  string `json:"created_at"`
}

// ResidentMessageThread summarizes a resident conversation for the admin inbox.
type ResidentMessageThread struct {
	LineUserID     string `json:"line_user_id"`
	UserID         int    `json:"user_id"`
	RoomNumber     string `json:"room_number"`
	ResidentName   string `json:"resident_name"`
	LastMessage    string `json:"last_message"`
	LastSenderRole string `json:"last_sender_role"`
	LastMessageAt  string `json:"last_message_at"`
	UnreadCount    int    `json:"unread_count"`
}

// SetupMessageRoutes registers 1-on-1 resident messaging endpoints.
func SetupMessageRoutes(master, db *sql.DB) {
	http.HandleFunc("/api/messages", messagesGetHandler(master))
	http.HandleFunc("/api/messages/reply", messagesReplyHandler(master))
	http.HandleFunc("/api/messages/read", messagesReadHandler(master))
	http.HandleFunc("/api/messages/clear", messagesClearHandler(master))
}

func messagesGetHandler(master *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		if !IsOperationalRole(r) {
			http.Error(w, `{"error":"Forbidden: insufficient permissions"}`, http.StatusForbidden)
			return
		}
		tenantDB, err := RequestTenantDB(r, master)
		if err != nil {
			http.Error(w, `{"error":"Tenant scope unavailable"}`, http.StatusForbidden)
			return
		}

		lineUserID := strings.TrimSpace(r.URL.Query().Get("line_user_id"))
		if lineUserID != "" {
			messages, err := queryResidentMessages(tenantDB, lineUserID)
			if err != nil {
				http.Error(w, `{"error":"Failed to load messages"}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"messages": messages,
			})
			return
		}

		threads, unreadTotal, err := queryResidentThreads(tenantDB)
		if err != nil {
			http.Error(w, `{"error":"Failed to load message threads"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"threads":      threads,
			"unread_total": unreadTotal,
		})
	}
}

func messagesReplyHandler(master *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		if !IsOperationalRole(r) {
			http.Error(w, `{"error":"Forbidden: insufficient permissions"}`, http.StatusForbidden)
			return
		}
		tenantDB, err := RequestTenantDB(r, master)
		if err != nil {
			http.Error(w, `{"error":"Tenant scope unavailable"}`, http.StatusForbidden)
			return
		}

		var payload struct {
			LineUserID string `json:"line_user_id"`
			Message    string `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
			return
		}
		lineUserID := strings.TrimSpace(payload.LineUserID)
		msgText := strings.TrimSpace(payload.Message)
		if lineUserID == "" || msgText == "" {
			http.Error(w, `{"error":"line_user_id and message are required"}`, http.StatusBadRequest)
			return
		}
		if len([]rune(msgText)) > 2000 {
			http.Error(w, `{"error":"Message is too long (max 2000 characters)"}`, http.StatusBadRequest)
			return
		}

		var userID int
		var roomNumber string
		if err := tenantDB.QueryRow("SELECT user_id, COALESCE(room_number, '') FROM users WHERE line_user_id = ?", lineUserID).
			Scan(&userID, &roomNumber); err != nil {
			if err == sql.ErrNoRows {
				http.Error(w, `{"error":"Resident LINE account not found"}`, http.StatusNotFound)
				return
			}
			http.Error(w, `{"error":"Failed to look up resident"}`, http.StatusInternalServerError)
			return
		}

		adminName := resolveAdminDisplayName(master, r)
		lineText := fmt.Sprintf("[ข้อความจากนิติบุคคล]\n%s", msgText)
		if err := PushLineMessageWithError(lineUserID, lineText); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"Failed to deliver LINE message: %s"}`, err.Error()), http.StatusBadGateway)
			return
		}

		now := canonicalUTCTimestamp()
		res, err := tenantDB.Exec(
			"INSERT INTO resident_messages (user_id, room_number, line_user_id, sender_role, sender_name, message, is_read, is_submitted, created_at) VALUES (?, ?, ?, 'admin', ?, ?, 1, 1, ?)",
			userID, roomNumber, lineUserID, adminName, msgText, now,
		)
		if err != nil {
			http.Error(w, `{"error":"Failed to store message"}`, http.StatusInternalServerError)
			return
		}
		lastID, _ := res.LastInsertId()
		_, _ = tenantDB.Exec(
			"UPDATE resident_messages SET is_read = 1 WHERE line_user_id = ? AND sender_role = 'resident' AND is_read = 0",
			lineUserID,
		)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status": "ok",
			"message": ResidentMessage{
				ID:         int(lastID),
				UserID:     userID,
				RoomNumber: roomNumber,
				LineUserID: lineUserID,
				SenderRole: "admin",
				SenderName: adminName,
				Message:    msgText,
				IsRead:     true,
				CreatedAt:  now,
			},
		})
	}
}

func messagesReadHandler(master *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		if !IsOperationalRole(r) {
			http.Error(w, `{"error":"Forbidden: insufficient permissions"}`, http.StatusForbidden)
			return
		}
		tenantDB, err := RequestTenantDB(r, master)
		if err != nil {
			http.Error(w, `{"error":"Tenant scope unavailable"}`, http.StatusForbidden)
			return
		}

		var payload struct {
			LineUserID string `json:"line_user_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
			return
		}
		lineUserID := strings.TrimSpace(payload.LineUserID)
		if lineUserID == "" {
			http.Error(w, `{"error":"line_user_id is required"}`, http.StatusBadRequest)
			return
		}

		if _, err := tenantDB.Exec(
			"UPDATE resident_messages SET is_read = 1 WHERE line_user_id = ? AND sender_role = 'resident' AND is_read = 0",
			lineUserID,
		); err != nil {
			http.Error(w, `{"error":"Failed to mark messages read"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
}

func messagesClearHandler(master *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		if !IsOperationalRole(r) {
			http.Error(w, `{"error":"Forbidden: insufficient permissions"}`, http.StatusForbidden)
			return
		}
		tenantDB, err := RequestTenantDB(r, master)
		if err != nil {
			http.Error(w, `{"error":"Tenant scope unavailable"}`, http.StatusForbidden)
			return
		}

		lineUserID := strings.TrimSpace(r.URL.Query().Get("line_user_id"))
		if lineUserID == "" && r.Body != nil {
			var payload struct {
				LineUserID string `json:"line_user_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				lineUserID = strings.TrimSpace(payload.LineUserID)
			}
		}
		if lineUserID == "" {
			http.Error(w, `{"error":"line_user_id is required"}`, http.StatusBadRequest)
			return
		}

		if _, err := tenantDB.Exec("DELETE FROM resident_messages WHERE line_user_id = ?", lineUserID); err != nil {
			http.Error(w, `{"error":"Failed to clear messages"}`, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
}

func resolveAdminDisplayName(master *sql.DB, r *http.Request) string {
	if master != nil {
		if adminID, ok := r.Context().Value("admin_id").(int); ok && adminID > 0 {
			var username string
			if err := master.QueryRow("SELECT COALESCE(username, '') FROM admins WHERE id = ?", adminID).Scan(&username); err == nil {
				if trimmed := strings.TrimSpace(username); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return "Admin"
}

func queryResidentMessages(db *sql.DB, lineUserID string) ([]ResidentMessage, error) {
	rows, err := db.Query(`
		SELECT id, COALESCE(user_id, 0), COALESCE(room_number, ''), line_user_id, sender_role, COALESCE(sender_name, ''), message, COALESCE(is_read, 0), created_at
		FROM resident_messages
		WHERE line_user_id = ? AND COALESCE(is_submitted, 1) = 1
		ORDER BY id ASC
	`, lineUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	messages := make([]ResidentMessage, 0)
	for rows.Next() {
		var m ResidentMessage
		var isReadInt int
		if err := rows.Scan(&m.ID, &m.UserID, &m.RoomNumber, &m.LineUserID, &m.SenderRole, &m.SenderName, &m.Message, &isReadInt, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.IsRead = isReadInt != 0
		messages = append(messages, m)
	}
	return messages, rows.Err()
}

func queryResidentThreads(db *sql.DB) ([]ResidentMessageThread, int, error) {
	rows, err := db.Query(`
		SELECT
			m.line_user_id,
			COALESCE(u.user_id, m.user_id, 0) AS user_id,
			COALESCE(NULLIF(u.room_number, ''), m.room_number, '') AS room_number,
			COALESCE(NULLIF(u.full_name, ''), NULLIF(m.sender_name, ''), 'ลูกบ้าน') AS resident_name,
			m.message,
			m.sender_role,
			m.created_at,
			COALESCE((
				SELECT COUNT(*)
				FROM resident_messages rm2
				WHERE rm2.line_user_id = m.line_user_id
				  AND rm2.sender_role = 'resident'
				  AND rm2.is_read = 0
				  AND COALESCE(rm2.is_submitted, 1) = 1
			), 0) AS unread_count
		FROM resident_messages m
		INNER JOIN (
			SELECT line_user_id, MAX(id) AS max_id
			FROM resident_messages
			WHERE COALESCE(is_submitted, 1) = 1
			GROUP BY line_user_id
		) latest ON latest.max_id = m.id
		INNER JOIN users u ON u.line_user_id = m.line_user_id AND COALESCE(u.status, '') != 'ย้ายออกแล้ว'
		ORDER BY m.id DESC
	`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	threads := make([]ResidentMessageThread, 0)
	unreadTotal := 0
	for rows.Next() {
		var t ResidentMessageThread
		if err := rows.Scan(
			&t.LineUserID,
			&t.UserID,
			&t.RoomNumber,
			&t.ResidentName,
			&t.LastMessage,
			&t.LastSenderRole,
			&t.LastMessageAt,
			&t.UnreadCount,
		); err != nil {
			return nil, 0, err
		}
		unreadTotal += t.UnreadCount
		threads = append(threads, t)
	}
	return threads, unreadTotal, rows.Err()
}
