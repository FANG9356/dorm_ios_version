package handlers

import (
	"database/sql"
	"dorm_os/models"
	"dorm_os/utils"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func SetupMaintenanceRoutes(master, db *sql.DB) {
	http.HandleFunc("/api/maintenances", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodPost, http.MethodPut:
			if !IsOperationalRole(r) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		case http.MethodDelete:
			if !IsServicesRole(r) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		tenantDB, err := RequestTenantDB(r, master)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}
		accountID := resolveRequestAccountID(master, r)

		if r.Method == "GET" {
			rows, err := tenantDB.Query(`SELECT id, room_number, issue, status, cost, reported_at,
			COALESCE(resolved_at, ''), COALESCE(payment_method, ''), COALESCE(slip_path, ''), COALESCE(issue_image, ''),
			COALESCE(last_updated, ''), COALESCE(quote_approved_at, ''), COALESCE(external_id, '')
			FROM maintenances ORDER BY CASE status
				WHEN 'รอดำเนินการ' THEN 1 WHEN 'กำลังซ่อม' THEN 2 ELSE 3 END, id DESC`)
			if err != nil {
				http.Error(w, "Database error", http.StatusInternalServerError)
				return
			}
			defer rows.Close()
			var list []models.Maintenance
			for rows.Next() {
				var m models.Maintenance
				rows.Scan(&m.ID, &m.RoomNumber, &m.Issue, &m.Status, &m.Cost, &m.ReportedAt,
					&m.ResolvedAt, &m.PaymentMethod, &m.SlipPath, &m.IssueImage,
					&m.LastUpdated, &m.QuoteApprovedAt, &m.ExternalID)
				list = append(list, m)
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(list)
		}
		if r.Method == "POST" {
			var m models.Maintenance
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				http.Error(w, "Invalid input", http.StatusBadRequest)
				return
			}
			nowUTC := canonicalUTCTimestamp()
			extID := strings.TrimSpace(m.ExternalID)
			if extID == "" {
				extID = newLineSnapshotUUID()
			}
			if _, err := tenantDB.Exec("INSERT INTO maintenances (room_number, issue, reported_at, last_updated, external_id) VALUES (?, ?, ?, ?, ?)", m.RoomNumber, m.Issue, nowUTC, nowUTC, extID); err != nil {
				http.Error(w, "Database error", http.StatusInternalServerError)
				return
			}
			tenantDB.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Create', 'รับแจ้งซ่อมห้อง ' || ? || ' (' || ? || ')', ?)", m.RoomNumber, m.Issue, time.Now().Format("2006-01-02 15:04:05"))

			var ownerEmail string
			if accountID > 0 {
				_ = master.QueryRow("SELECT LOWER(TRIM(COALESCE(email, ''))) FROM admins WHERE id = ?", accountID).Scan(&ownerEmail)
			}
			var adminLineIDs []string
			if ownerEmail != "" {
				if adminRows, qErr := master.Query("SELECT line_user_id FROM admins WHERE LOWER(TRIM(email)) = ? AND COALESCE(line_user_id, '') != ''", ownerEmail); qErr == nil {
					for adminRows.Next() {
						var adminLineID string
						if scanErr := adminRows.Scan(&adminLineID); scanErr == nil && strings.TrimSpace(adminLineID) != "" {
							adminLineIDs = append(adminLineIDs, adminLineID)
						}
					}
					adminRows.Close()
				}
			}
			if len(adminLineIDs) > 0 {
				msg := fmt.Sprintf("แจ้งซ่อมใหม่!\nห้อง: %s\nปัญหา: %s", m.RoomNumber, m.Issue)
				go func(ids []string, text string) {
					for _, adminLineID := range ids {
						PushLineMessage(adminLineID, text)
					}
				}(adminLineIDs, msg)
			}

			if accountID > 0 {
				publishLineChanges(master, tenantDB, accountID)
			}
			w.WriteHeader(http.StatusCreated)
		}
		if r.Method == "PUT" {
			err := r.ParseMultipartForm(10 << 20)
			if err != nil {
				var m models.Maintenance
				if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
					http.Error(w, "Invalid input", http.StatusBadRequest)
					return
				}
				var prevCost float64
				var prevStatus, quoteApprovedAt, roomNumber, issue, reportedAt, resolvedAt, prevPaymentMethod string
				if err := tenantDB.QueryRow(`SELECT cost, status, COALESCE(quote_approved_at, ''),
					COALESCE(room_number, ''), COALESCE(issue, ''), COALESCE(reported_at, ''),
					COALESCE(resolved_at, ''), COALESCE(payment_method, '')
					FROM maintenances WHERE id=?`, m.ID).Scan(&prevCost, &prevStatus, &quoteApprovedAt, &roomNumber, &issue, &reportedAt, &resolvedAt, &prevPaymentMethod); err != nil {
					http.Error(w, "Maintenance not found", http.StatusNotFound)
					return
				}
				if err := validateMaintenanceAppTransition(prevStatus, m.Status, m.Cost, quoteApprovedAt != ""); err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				if err := validateMaintenanceCostChange(prevStatus, m.Status, prevCost, m.Cost, quoteApprovedAt != ""); err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				if m.Status == "รออนุมัติค่าใช้จ่าย" && !maintenanceHasLineRecipient(tenantDB, fmt.Sprintf("%v", m.ID)) {
					http.Error(w, "maintenance quote requires a linked LINE resident", http.StatusConflict)
					return
				}

				nowUTC := canonicalUTCTimestamp()
				newResolvedAt := resolvedAt
				if m.Status == "เสร็จสิ้น" {
					newResolvedAt = nowUTC
					if _, err := tenantDB.Exec("UPDATE maintenances SET status=?, cost=?, resolved_at=?, last_updated=? WHERE id=?", m.Status, m.Cost, newResolvedAt, nowUTC, m.ID); err != nil {
						http.Error(w, "Database error", http.StatusInternalServerError)
						return
					}
				} else {
					if _, err := tenantDB.Exec("UPDATE maintenances SET status=?, cost=?, last_updated=? WHERE id=?", m.Status, m.Cost, nowUTC, m.ID); err != nil {
						http.Error(w, "Database error", http.StatusInternalServerError)
						return
					}
				}
				if m.Status == "รออนุมัติค่าใช้จ่าย" && prevStatus != m.Status {
					tenantDB.Exec("UPDATE maintenances SET quote_approved_at = '' WHERE id = ?", m.ID)
				}
				if strings.TrimSpace(prevStatus) != strings.TrimSpace(m.Status) {
					paymentMethod := strings.TrimSpace(m.PaymentMethod)
					if paymentMethod == "" {
						paymentMethod = prevPaymentMethod
					}
					enqueueMaintenanceStatusChange(master, tenantDB, accountID, fmt.Sprintf("%v", m.ID), roomNumber, issue, m.Status, m.Cost, reportedAt, newResolvedAt, paymentMethod, nowUTC)
					go ProcessPendingLineNotifications(master)
				}
				if accountID > 0 {
					publishLineChanges(master, tenantDB, accountID)
				}
				w.WriteHeader(http.StatusOK)
			} else {
				id := r.FormValue("id")
				status := r.FormValue("status")
				costStr := r.FormValue("cost")
				paymentMethod := r.FormValue("payment_method")
				cost, _ := strconv.ParseFloat(costStr, 64)

				slipPath := ""
				file, header, err := r.FormFile("slip")
				if err == nil {
					defer file.Close()
					if utils.IsAllowedUploadExt(filepath.Base(header.Filename)) {
						ext := filepath.Ext(header.Filename)
						fileName := fmt.Sprintf("maint_%d_%d%s", time.Now().Unix(), time.Now().Nanosecond(), ext)
						if err := utils.SaveUploadedFile(file, filepath.Join("uploads", fileName)); err == nil {
							RecordMediaOwner(master, fileName, accountID)
							slipPath = fileName
						}
					}
				}

				var prevCost float64
				var prevStatus, quoteApprovedAt, roomNumber, issue, reportedAt, resolvedAt, prevPaymentMethod string
				if err := tenantDB.QueryRow(`SELECT cost, status, COALESCE(quote_approved_at, ''),
					COALESCE(room_number, ''), COALESCE(issue, ''), COALESCE(reported_at, ''),
					COALESCE(resolved_at, ''), COALESCE(payment_method, '')
					FROM maintenances WHERE id=?`, id).Scan(&prevCost, &prevStatus, &quoteApprovedAt, &roomNumber, &issue, &reportedAt, &resolvedAt, &prevPaymentMethod); err != nil {
					http.Error(w, "Maintenance not found", http.StatusNotFound)
					return
				}
				if err := validateMaintenanceAppTransition(prevStatus, status, cost, quoteApprovedAt != ""); err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				if err := validateMaintenanceCostChange(prevStatus, status, prevCost, cost, quoteApprovedAt != ""); err != nil {
					http.Error(w, err.Error(), http.StatusConflict)
					return
				}
				if status == "รออนุมัติค่าใช้จ่าย" && !maintenanceHasLineRecipient(tenantDB, id) {
					http.Error(w, "maintenance quote requires a linked LINE resident", http.StatusConflict)
					return
				}

				nowUTC := canonicalUTCTimestamp()
				newResolvedAt := resolvedAt
				if status == "เสร็จสิ้น" {
					newResolvedAt = nowUTC
					if slipPath != "" {
						_, err = tenantDB.Exec("UPDATE maintenances SET status=?, cost=?, resolved_at=?, payment_method=?, slip_path=?, last_updated=? WHERE id=?", status, cost, newResolvedAt, paymentMethod, slipPath, nowUTC, id)
					} else {
						_, err = tenantDB.Exec("UPDATE maintenances SET status=?, cost=?, resolved_at=?, payment_method=?, last_updated=? WHERE id=?", status, cost, newResolvedAt, paymentMethod, nowUTC, id)
					}
				} else {
					if slipPath != "" {
						_, err = tenantDB.Exec("UPDATE maintenances SET status=?, cost=?, slip_path=?, last_updated=? WHERE id=?", status, cost, slipPath, nowUTC, id)
					} else {
						_, err = tenantDB.Exec("UPDATE maintenances SET status=?, cost=?, last_updated=? WHERE id=?", status, cost, nowUTC, id)
					}
				}
				if err != nil {
					http.Error(w, "Database error", http.StatusInternalServerError)
					return
				}
				if status == "รออนุมัติค่าใช้จ่าย" && prevStatus != status {
					tenantDB.Exec("UPDATE maintenances SET quote_approved_at = '' WHERE id = ?", id)
				}

				// Push receipt flex message for bank-verified payment
				if prevStatus == "รอตรวจสอบชำระเงิน" && status == "เสร็จสิ้น" && paymentMethod == "โอนเงิน" {
					var recRoomNumber, lineUserID, dbSlipPath string
					_ = tenantDB.QueryRow(`SELECT m.room_number, COALESCE(u.line_user_id, ''), COALESCE(m.slip_path, '')
						FROM maintenances m
						LEFT JOIN users u ON m.room_number = u.room_number AND u.status IN ('กำลังพักอาศัย', 'จอง')
						WHERE m.id=?
						ORDER BY CASE u.status WHEN 'กำลังพักอาศัย' THEN 0 ELSE 1 END
						LIMIT 1`, id).Scan(&recRoomNumber, &lineUserID, &dbSlipPath)
					if lineUserID != "" {
						dateStr := time.Now().Format("02/01/2006 15:04")
						imageURL := ""
						if dbSlipPath != "" {
							baseURL := GetBaseURLFromWebhook()
							if baseURL == "" {
								baseURL = "https://" + r.Host
							}
							imageURL, _ = SignedLineMediaURL(baseURL, dbSlipPath, time.Now())
						}
						go PushReceiptFlexMessage(lineUserID, fmt.Sprintf("%v", id), recRoomNumber, dateStr, cost, imageURL)
					}
				}
				if strings.TrimSpace(prevStatus) != strings.TrimSpace(status) {
					effectiveMethod := strings.TrimSpace(paymentMethod)
					if effectiveMethod == "" {
						effectiveMethod = prevPaymentMethod
					}
					enqueueMaintenanceStatusChange(master, tenantDB, accountID, id, roomNumber, issue, status, cost, reportedAt, newResolvedAt, effectiveMethod, nowUTC)
					go ProcessPendingLineNotifications(master)
				}

				if accountID > 0 {
					publishLineChanges(master, tenantDB, accountID)
				}

				w.WriteHeader(http.StatusOK)
			}
		}
		if r.Method == "DELETE" {
			id := r.URL.Query().Get("id")
			filename := r.URL.Query().Get("filename")

			// ดึงชื่อไฟล์จาก DB เพื่อป้องกัน IDOR และ Path Traversal
			var expectedFilename string
			tenantDB.QueryRow("SELECT COALESCE(slip_path, '') FROM maintenances WHERE id = ?", id).Scan(&expectedFilename)

			if filename != "" {
				// ลบเฉพาะรูปภาพ
				if expectedFilename != "" && expectedFilename == filename {
					safeRemoveTenantUpload(master, expectedFilename, accountID)
					if _, err := tenantDB.Exec("UPDATE maintenances SET slip_path = '', last_updated = ? WHERE id = ?", canonicalUTCTimestamp(), id); err != nil {
						http.Error(w, "Database error", http.StatusInternalServerError)
						return
					}
				} else {
					http.Error(w, "Filename mismatch", http.StatusBadRequest)
					return
				}
			} else {
				// ลบรายการแจ้งซ่อมทั้งหมด (ต้องลบไฟล์ภาพทิ้งด้วยถ้ามี)
				if expectedFilename != "" {
					safeRemoveTenantUpload(master, expectedFilename, accountID)
				}
				var extID, roomNum, issueText, reportedAt, issueImage string
				tenantDB.QueryRow("SELECT COALESCE(external_id, ''), COALESCE(room_number, ''), COALESCE(issue, ''), COALESCE(reported_at, ''), COALESCE(issue_image, '') FROM maintenances WHERE id = ?", id).
					Scan(&extID, &roomNum, &issueText, &reportedAt, &issueImage)
				if issueImage != "" {
					images := strings.Split(issueImage, ",")
					for _, img := range images {
						safeRemoveTenantUpload(master, img, accountID)
					}
				}
				if _, err := tenantDB.Exec("DELETE FROM maintenances WHERE id = ?", id); err != nil {
					http.Error(w, "Database error", http.StatusInternalServerError)
					return
				}
				if accountID > 0 && strings.TrimSpace(roomNum) != "" && strings.TrimSpace(issueText) != "" {
					var lineUserID string
					_ = tenantDB.QueryRow(`SELECT COALESCE(line_user_id, '') FROM users
						WHERE room_number = ? AND line_user_id != '' AND status IN ('กำลังพักอาศัย', 'จอง')
						ORDER BY CASE status WHEN 'กำลังพักอาศัย' THEN 0 ELSE 1 END LIMIT 1`, roomNum).Scan(&lineUserID)
					if lineUserID != "" {
						maintKey := extID
						if maintKey == "" {
							maintKey = id
						}
						_ = EnqueueMaintenanceStatusNotification(master, accountID, maintenanceStatusNotification{
							EventKey:      fmt.Sprintf("maintenance-deleted:%d:%s", accountID, maintKey),
							MaintenanceID: maintKey,
							LineUserID:    lineUserID,
							RoomNumber:    roomNum,
							Issue:         issueText,
							Status:        "ยกเลิกรายการ",
							ReportedAt:    reportedAt,
							LastUpdated:   canonicalUTCTimestamp(),
						})
						go ProcessPendingLineNotifications(master)
					}
				}
			}
			if accountID > 0 {
				publishLineChanges(master, tenantDB, accountID)
			}

			w.WriteHeader(http.StatusOK)
		}
	})
}

func maintenanceHasLineRecipient(db *sql.DB, maintenanceID string) bool {
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM maintenances m JOIN users u ON u.room_number = m.room_number
		WHERE m.id = ? AND u.line_user_id IS NOT NULL AND u.line_user_id != ''
		AND u.status IN ('กำลังพักอาศัย','จอง')`, maintenanceID).Scan(&count)
	return err == nil && count > 0
}

func enqueueMaintenanceStatusChange(master, tenantDB *sql.DB, accountID int, maintID, roomNumber, issue, status string, cost float64, reportedAt, resolvedAt, paymentMethod, lastUpdated string) {
	if master == nil || tenantDB == nil || accountID <= 0 {
		return
	}
	var lineUserID string
	err := tenantDB.QueryRow(`SELECT COALESCE(line_user_id, '') FROM users
		WHERE room_number = ? AND line_user_id != ''
			AND status IN ('กำลังพักอาศัย', 'จอง')
		ORDER BY CASE status WHEN 'กำลังพักอาศัย' THEN 0 ELSE 1 END
		LIMIT 1`, roomNumber).Scan(&lineUserID)
	if err != nil || strings.TrimSpace(lineUserID) == "" {
		return
	}
	if err := EnqueueMaintenanceStatusNotification(master, accountID, maintenanceStatusNotification{
		EventKey:      fmt.Sprintf("maintenance:%d:%s:%s:%s", accountID, maintID, lastUpdated, status),
		MaintenanceID: maintID,
		LineUserID:    lineUserID,
		RoomNumber:    roomNumber,
		Issue:         issue,
		Status:        status,
		Cost:          cost,
		ReportedAt:    reportedAt,
		ResolvedAt:    resolvedAt,
		PaymentMethod: paymentMethod,
		LastUpdated:   lastUpdated,
	}); err != nil {
		fmt.Println("Error enqueuing maintenance status notification:", err)
	}
}
