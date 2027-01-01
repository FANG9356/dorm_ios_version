package handlers

import (
	"database/sql"
	"dorm_os/models"
	"dorm_os/utils"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func isNegative(s string) bool {
	if s == "" {
		return false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return false
	}
	return v < 0
}

func resolveRequestAccountID(master *sql.DB, r *http.Request) int {
	if _, accountID, _, err := resolveSyncAccount(master, r); err == nil && accountID > 0 {
		return accountID
	}
	if id, ok := r.Context().Value("admin_id").(int); ok && id > 0 {
		return id
	}
	return 0
}

func safeRemoveTenantUpload(masterDB *sql.DB, storedPath string, accountID int) {
	fileName := mediaFileName(storedPath)
	if fileName == "" || accountID <= 0 {
		return
	}
	ownedByOther, err := mediaOwnedByOtherTenant(masterDB, fileName, accountID)
	if err != nil || ownedByOther {
		return
	}
	_ = os.Remove(filepath.Join("./uploads", fileName))
}

func resolvePaymentForLedger(tx *sql.Tx, paymentID int, externalID string) (int, string, float64, float64, error) {
	var resolvedID int
	var currentStatus string
	var currentAmount, paidAmount float64
	if paymentID > 0 {
		err := tx.QueryRow("SELECT payment_id, COALESCE(payment_status, 'pending'), COALESCE(amount, 0), COALESCE(paid_amount, 0) FROM payments WHERE payment_id = ?", paymentID).
			Scan(&resolvedID, &currentStatus, &currentAmount, &paidAmount)
		return resolvedID, currentStatus, currentAmount, paidAmount, err
	}
	ext := strings.TrimSpace(externalID)
	if ext == "" {
		return 0, "", 0, 0, sql.ErrNoRows
	}
	err := tx.QueryRow("SELECT payment_id, COALESCE(payment_status, 'pending'), COALESCE(amount, 0), COALESCE(paid_amount, 0) FROM payments WHERE LOWER(external_id) = LOWER(?)", ext).
		Scan(&resolvedID, &currentStatus, &currentAmount, &paidAmount)
	return resolvedID, currentStatus, currentAmount, paidAmount, err
}

func lookupPaymentLineUserID(db *sql.DB, paymentID interface{}) (string, string, float64, string, string, error) {
	var roomNumber, monthStr, slipPathStr, lineUserID string
	var amount float64
	err := db.QueryRow(`
		SELECT COALESCE(p.room_number, ''), COALESCE(p.month, ''), COALESCE(p.amount, 0), COALESCE(p.slip_path, ''),
			COALESCE(
				NULLIF((SELECT u1.line_user_id FROM users u1
					WHERE u1.user_id = p.user_id
					  AND COALESCE(NULLIF(u1.status, ''), 'กำลังพักอาศัย') IN ('กำลังพักอาศัย', 'จอง')
					  AND COALESCE(u1.line_user_id, '') != ''
					LIMIT 1), ''),
				CASE WHEN NOT EXISTS (SELECT 1 FROM users u0 WHERE u0.user_id = p.user_id)
					THEN COALESCE((SELECT u2.line_user_id FROM users u2
						WHERE u2.room_number = p.room_number
						  AND u2.status IN ('กำลังพักอาศัย', 'จอง')
						  AND COALESCE(u2.line_user_id, '') != ''
						ORDER BY CASE u2.status WHEN 'กำลังพักอาศัย' THEN 0 ELSE 1 END
						LIMIT 1), '')
					ELSE ''
				END,
				''
			)
		FROM payments p
		WHERE p.payment_id = ?`, paymentID).Scan(&roomNumber, &monthStr, &amount, &slipPathStr, &lineUserID)
	return roomNumber, monthStr, amount, slipPathStr, lineUserID, err
}

func SetupPaymentRoutes(masterDB *sql.DB) {
	http.HandleFunc("/api/payments", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		switch r.Method {
		case http.MethodGet:
			if !IsOperationalRole(r) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !IsServicesRole(r) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		db, err := RequestTenantDB(r, masterDB)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}
		accountID := resolveRequestAccountID(masterDB, r)

		if r.Method == "POST" {
			err := r.ParseMultipartForm(10 << 20) // จำกัด 10MB
			if err != nil && err != http.ErrNotMultipart {
				http.Error(w, "ไฟล์ขนาดใหญ่เกินไป หรือข้อมูลไม่ถูกต้อง", http.StatusBadRequest)
				return
			}
			if isNegative(r.FormValue("amount")) || isNegative(r.FormValue("rent_fee")) || isNegative(r.FormValue("water_fee")) || isNegative(r.FormValue("electric_fee")) || isNegative(r.FormValue("common_fee")) || isNegative(r.FormValue("late_fee")) || isNegative(r.FormValue("appliance_fee")) || isNegative(r.FormValue("paid_amount")) {
				http.Error(w, "จำนวนเงินห้ามติดลบ", http.StatusBadRequest)
				return
			}
			userID := r.FormValue("user_id")
			safeUserID := filepath.Base(filepath.Clean(userID))
			if safeUserID == "." || safeUserID == "/" || safeUserID == "\\" {
				safeUserID = "unknown"
			}
			month := r.FormValue("month")
			installmentPhase := r.FormValue("installment_phase")

			var existingID int
			var existingSlipArrayStr, existingStatus string
			var existingAmount, existingPaidAmount float64
			var queryErr error
			if installmentPhase != "" && installmentPhase != "0" {
				queryErr = db.QueryRow("SELECT payment_id, COALESCE(slip_path_array,'[]'), COALESCE(payment_status,'pending'), COALESCE(amount,0), COALESCE(paid_amount,0) FROM payments WHERE user_id = ? AND month = ? AND installment_phase = ?", userID, month, installmentPhase).
					Scan(&existingID, &existingSlipArrayStr, &existingStatus, &existingAmount, &existingPaidAmount)
			} else {
				queryErr = db.QueryRow("SELECT payment_id, COALESCE(slip_path_array,'[]'), COALESCE(payment_status,'pending'), COALESCE(amount,0), COALESCE(paid_amount,0) FROM payments WHERE user_id = ? AND month = ? AND (installment_phase IS NULL OR installment_phase = 0 OR installment_phase = '')", userID, month).
					Scan(&existingID, &existingSlipArrayStr, &existingStatus, &existingAmount, &existingPaidAmount)
			}

			if queryErr == nil {
				if existingStatus == "paid" || existingStatus == "voided" || existingStatus == "refunded" {
					http.Error(w, "Cannot modify paid, voided, or refunded bill; use /api/payments/void, /refund, or /adjust", http.StatusBadRequest)
					return
				}
				amountVal := strings.TrimSpace(r.FormValue("amount"))
				if existingStatus == "partial" && amountVal != "" && amountVal != "0" {
					if parsedAmt, amtErr := strconv.ParseFloat(amountVal, 64); amtErr == nil && parsedAmt < existingPaidAmount {
						http.Error(w, "Cannot lower amount below paid_amount on partial bill", http.StatusBadRequest)
						return
					}
				}

				// Record exists! Let's append the slips to it and update.
				var savedFiles []string
				if existingSlipArrayStr != "" && existingSlipArrayStr != "[]" {
					json.Unmarshal([]byte(existingSlipArrayStr), &savedFiles)
				}

				var firstFileName string
				if len(savedFiles) > 0 {
					firstFileName = savedFiles[0]
				}

				var files []*multipart.FileHeader
				if r.MultipartForm != nil && r.MultipartForm.File != nil {
					files = r.MultipartForm.File["slips"]
					if len(files) == 0 {
						files = r.MultipartForm.File["slip"]
					}
				}

				uploadedCount := 0
				for i, fileHeader := range files {
					if !utils.IsAllowedUploadExt(filepath.Base(fileHeader.Filename)) {
						continue
					}
					file, err := fileHeader.Open()
					if err != nil {
						continue
					}
					fn := fmt.Sprintf("%d_%d_%s_%s", time.Now().UnixNano(), i, safeUserID, filepath.Base(fileHeader.Filename))
					if err := utils.SaveUploadedFile(file, filepath.Join("./uploads", fn)); err == nil {
						RecordMediaOwner(masterDB, fn, accountID)
						savedFiles = append(savedFiles, fn)
						uploadedCount++
						if firstFileName == "" {
							firstFileName = fn
						}
					}
					file.Close()
				}

				slipPathArrayBytes, _ := json.Marshal(savedFiles)
				slipPathArrayStr := string(slipPathArrayBytes)
				if len(savedFiles) == 0 {
					slipPathArrayStr = "[]"
				}

				reqStatus := strings.TrimSpace(r.FormValue("payment_status"))
				paidAmtStr := strings.TrimSpace(r.FormValue("paid_amount"))
				parsedPaidAmt, paidAmtErr := strconv.ParseFloat(paidAmtStr, 64)
				hasValidPaidAmount := paidAmtStr != "" && paidAmtErr == nil && parsedPaidAmt > 0

				newStatus := existingStatus
				if newStatus == "" {
					newStatus = "pending"
				}
				if reqStatus == "paid" && (uploadedCount > 0 || hasValidPaidAmount) {
					newStatus = "paid"
				} else if uploadedCount > 0 && existingStatus != "paid" {
					if reqStatus == "partial" {
						newStatus = "partial"
					} else {
						newStatus = "checking"
					}
				}

				newPaidAmount := existingPaidAmount
				if hasValidPaidAmount {
					newPaidAmount = parsedPaidAmt
				} else if newStatus == "paid" && existingPaidAmount <= 0 {
					newPaidAmount = existingAmount
				}

				nowUTC := canonicalUTCTimestamp()
				if amountVal == "" || amountVal == "0" {
					_, err = db.Exec("UPDATE payments SET slip_path=?, slip_path_array=?, payment_status=?, paid_amount=?, last_updated=? WHERE payment_id=?", firstFileName, slipPathArrayStr, newStatus, newPaidAmount, nowUTC, existingID)
				} else {
					if parsedAmt, amtErr := strconv.ParseFloat(amountVal, 64); amtErr == nil && newStatus == "paid" && !hasValidPaidAmount && existingPaidAmount <= 0 {
						newPaidAmount = parsedAmt
					}
					_, err = db.Exec("UPDATE payments SET amount=?, slip_path=?, slip_path_array=?, payment_status=?, paid_amount=?, last_updated=? WHERE payment_id=?", amountVal, firstFileName, slipPathArrayStr, newStatus, newPaidAmount, nowUTC, existingID)
				}

				if err != nil {
					http.Error(w, "เกิดข้อผิดพลาดในการอัปเดตข้อมูล", http.StatusInternalServerError)
					return
				}
				if accountID > 0 {
					publishLineChanges(masterDB, db, accountID)
				}
				w.WriteHeader(http.StatusOK)
				return
			}

			// รองรับการอัปโหลดไฟล์พร้อมกันหลายไฟล์จากคีย์ "slips" หรือ "slip"
			var savedFiles []string
			var firstFileName string

			var files []*multipart.FileHeader
			if r.MultipartForm != nil && r.MultipartForm.File != nil {
				files = r.MultipartForm.File["slips"]
				if len(files) == 0 {
					files = r.MultipartForm.File["slip"]
				}
			}

			for i, fileHeader := range files {
				if !utils.IsAllowedUploadExt(filepath.Base(fileHeader.Filename)) {
					continue
				}
				file, err := fileHeader.Open()
				if err != nil {
					continue
				}
				fn := fmt.Sprintf("%d_%d_%s_%s", time.Now().UnixNano(), i, safeUserID, filepath.Base(fileHeader.Filename))
				if err := utils.SaveUploadedFile(file, filepath.Join("./uploads", fn)); err == nil {
					RecordMediaOwner(masterDB, fn, accountID)
					savedFiles = append(savedFiles, fn)
					if firstFileName == "" {
						firstFileName = fn
					}
				}
				file.Close()
			}

			slipPathArrayBytes, _ := json.Marshal(savedFiles)
			slipPathArrayStr := string(slipPathArrayBytes)
			if len(savedFiles) == 0 {
				slipPathArrayStr = "[]"
			}

			paymentStatus := strings.TrimSpace(r.FormValue("payment_status"))
			if paymentStatus == "" {
				paymentStatus = "pending"
			}
			paidAmtStr := strings.TrimSpace(r.FormValue("paid_amount"))
			parsedPaidAmt, paidAmtErr := strconv.ParseFloat(paidAmtStr, 64)
			hasValidPaidAmount := paidAmtStr != "" && paidAmtErr == nil && parsedPaidAmt > 0
			if paymentStatus == "paid" && len(savedFiles) == 0 && !hasValidPaidAmount {
				http.Error(w, "Paid bill requires slip upload or valid paid_amount", http.StatusBadRequest)
				return
			}
			nowUTC := canonicalUTCTimestamp()

			// บันทึกข้อมูลและสลิปทั้งหมด
			_, err = db.Exec(`INSERT INTO payments 
				(user_id, room_number, rent_fee, water_fee, electric_fee, common_fee, late_fee, appliance_fee, amount, month, payment_date, method, slip_path, water_meter_prev, water_meter_curr, electric_meter_prev, electric_meter_curr, payment_plan, installment_phase, due_date, payment_status, slip_path_array, paid_amount, last_updated) 
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				userID, r.FormValue("room_number"), r.FormValue("rent_fee"), r.FormValue("water_fee"), r.FormValue("electric_fee"), r.FormValue("common_fee"), r.FormValue("late_fee"), r.FormValue("appliance_fee"), r.FormValue("amount"), month, r.FormValue("date"), r.FormValue("method"), firstFileName, r.FormValue("water_meter_prev"), r.FormValue("water_meter_curr"), r.FormValue("electric_meter_prev"), r.FormValue("electric_meter_curr"), r.FormValue("payment_plan"), r.FormValue("installment_phase"), r.FormValue("due_date"), paymentStatus, slipPathArrayStr, r.FormValue("paid_amount"), nowUTC)

			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE constraint failed") {
					http.Error(w, "มีบิลของเดือนนี้สำหรับผู้เช่าท่านนี้อยู่แล้ว ไม่สามารถสร้างซ้ำได้", http.StatusConflict)
				} else {
					http.Error(w, "เกิดข้อผิดพลาดในการสร้างบิล", http.StatusInternalServerError)
				}
				return
			}

			if accountID > 0 {
				publishLineChanges(masterDB, db, accountID)
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		if r.Method == "GET" {
			// ดึงเลขมิเตอร์กลับไปแสดงผล
			rows, err := db.Query("SELECT payment_id, user_id, room_number, COALESCE(CAST(NULLIF(rent_fee,'') AS REAL),0), COALESCE(CAST(NULLIF(water_fee,'') AS REAL),0), COALESCE(CAST(NULLIF(electric_fee,'') AS REAL),0), COALESCE(CAST(NULLIF(common_fee,'') AS REAL),0), COALESCE(CAST(NULLIF(late_fee,'') AS REAL),0), COALESCE(CAST(NULLIF(appliance_fee,'') AS REAL),0), COALESCE(CAST(NULLIF(amount,'') AS REAL),0), month, payment_date, method, slip_path, COALESCE(CAST(NULLIF(water_meter_prev,'') AS REAL),0), COALESCE(CAST(NULLIF(water_meter_curr,'') AS REAL),0), COALESCE(CAST(NULLIF(electric_meter_prev,'') AS REAL),0), COALESCE(CAST(NULLIF(electric_meter_curr,'') AS REAL),0), COALESCE(payment_plan,''), CAST(COALESCE(NULLIF(installment_phase,''),0) AS INTEGER), COALESCE(due_date,''), COALESCE(payment_status,'pending'), COALESCE(slip_path_array,''), COALESCE(CAST(NULLIF(paid_amount,'') AS REAL),0) FROM payments ORDER BY payment_id DESC")
			if err != nil {
				http.Error(w, "Database Error", http.StatusInternalServerError)
				return
			}
			defer rows.Close()
			payments := []models.Payment{}
			for rows.Next() {
				var p models.Payment
				var slipPathArray string
				err := rows.Scan(&p.ID, &p.UserID, &p.RoomNumber, &p.RentFee, &p.WaterFee, &p.ElectricFee, &p.CommonFee, &p.LateFee, &p.ApplianceFee, &p.Amount, &p.Month, &p.PaymentDate, &p.Method, &p.SlipPath, &p.WaterMeterPrev, &p.WaterMeterCurr, &p.ElectricMeterPrev, &p.ElectricMeterCurr, &p.PaymentPlan, &p.InstallmentPhase, &p.DueDate, &p.PaymentStatus, &slipPathArray, &p.PaidAmount)
				if err != nil {
					fmt.Println("Scan error:", err)
				}
				if slipPathArray != "" && slipPathArray != "[]" {
					err = json.Unmarshal([]byte(slipPathArray), &p.SlipPathArray)
					if err != nil {
						fmt.Println("Unmarshal error:", err)
					}
				}
				payments = append(payments, p)
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(payments)
		}
		if r.Method == "PUT" {
			err := r.ParseMultipartForm(10 << 20)
			if err != nil && err != http.ErrNotMultipart {
				http.Error(w, "ไฟล์ขนาดใหญ่เกินไป หรือข้อมูลไม่ถูกต้อง", http.StatusBadRequest)
				return
			}
			if isNegative(r.FormValue("amount")) || isNegative(r.FormValue("rent_fee")) || isNegative(r.FormValue("water_fee")) || isNegative(r.FormValue("electric_fee")) || isNegative(r.FormValue("common_fee")) || isNegative(r.FormValue("late_fee")) || isNegative(r.FormValue("appliance_fee")) || isNegative(r.FormValue("paid_amount")) {
				http.Error(w, "จำนวนเงินห้ามติดลบ", http.StatusBadRequest)
				return
			}
			paymentID := r.FormValue("payment_id")
			userID := r.FormValue("user_id")
			safeUserID := filepath.Base(filepath.Clean(userID))
			if safeUserID == "." || safeUserID == "/" || safeUserID == "\\" {
				safeUserID = "unknown"
			}

			if paymentID == "" {
				http.Error(w, "Missing payment_id", http.StatusBadRequest)
				return
			}

			// Get existing slips & status
			var existingSlipArrayStr, existingStatus string
			var existingPaidAmount float64
			err = db.QueryRow("SELECT COALESCE(slip_path_array,'[]'), COALESCE(payment_status,'pending'), COALESCE(paid_amount, 0) FROM payments WHERE payment_id = ?", paymentID).
				Scan(&existingSlipArrayStr, &existingStatus, &existingPaidAmount)
			if err != nil {
				http.Error(w, "models.Payment not found", http.StatusNotFound)
				return
			}
			if existingStatus == "paid" || existingStatus == "voided" || existingStatus == "refunded" {
				http.Error(w, "Cannot modify paid, voided, or refunded bill; use /api/payments/void, /refund, or /adjust", http.StatusBadRequest)
				return
			}
			if existingStatus == "partial" {
				if amtStr := strings.TrimSpace(r.FormValue("amount")); amtStr != "" {
					if parsedAmt, amtErr := strconv.ParseFloat(amtStr, 64); amtErr == nil && parsedAmt < existingPaidAmount {
						http.Error(w, "Cannot lower amount below paid_amount on partial bill", http.StatusBadRequest)
						return
					}
				}
			}

			var savedFiles []string
			if existingSlipArrayStr != "" && existingSlipArrayStr != "[]" {
				json.Unmarshal([]byte(existingSlipArrayStr), &savedFiles)
			}

			var firstFileName string
			if len(savedFiles) > 0 {
				firstFileName = savedFiles[0]
			}

			var files []*multipart.FileHeader
			if r.MultipartForm != nil && r.MultipartForm.File != nil {
				files = r.MultipartForm.File["slips"]
				if len(files) == 0 {
					files = r.MultipartForm.File["slip"]
				}
			}

			for i, fileHeader := range files {
				if !utils.IsAllowedUploadExt(filepath.Base(fileHeader.Filename)) {
					continue
				}
				file, err := fileHeader.Open()
				if err != nil {
					continue
				}
				fn := fmt.Sprintf("%d_%d_%s_%s", time.Now().UnixNano(), i, safeUserID, filepath.Base(fileHeader.Filename))
				if err := utils.SaveUploadedFile(file, filepath.Join("./uploads", fn)); err == nil {
					RecordMediaOwner(masterDB, fn, accountID)
					savedFiles = append(savedFiles, fn)
					if firstFileName == "" {
						firstFileName = fn
					}
				}
				file.Close()
			}

			slipPathArrayBytes, _ := json.Marshal(savedFiles)
			slipPathArrayStr := string(slipPathArrayBytes)
			if len(savedFiles) == 0 {
				slipPathArrayStr = "[]"
			}

			nowUTC := canonicalUTCTimestamp()
			// Update data
			_, err = db.Exec(`UPDATE payments SET
				rent_fee=?, water_fee=?, electric_fee=?, common_fee=?, late_fee=?, appliance_fee=?, amount=?, payment_date=?, method=?, slip_path=?, water_meter_prev=?, water_meter_curr=?, electric_meter_prev=?, electric_meter_curr=?, slip_path_array=?, payment_status=?, paid_amount=?, last_updated=?
				WHERE payment_id=?`,
				r.FormValue("rent_fee"), r.FormValue("water_fee"), r.FormValue("electric_fee"), r.FormValue("common_fee"), r.FormValue("late_fee"), r.FormValue("appliance_fee"), r.FormValue("amount"), r.FormValue("date"), r.FormValue("method"), firstFileName, r.FormValue("water_meter_prev"), r.FormValue("water_meter_curr"), r.FormValue("electric_meter_prev"), r.FormValue("electric_meter_curr"), slipPathArrayStr, r.FormValue("payment_status"), r.FormValue("paid_amount"), nowUTC, paymentID)

			if err != nil {
				http.Error(w, "Database error: ", http.StatusInternalServerError)
				return
			}

			if accountID > 0 {
				publishLineChanges(masterDB, db, accountID)
			}

			if r.FormValue("payment_status") == "paid" {
				roomNumber, _, amount, slipPathStr, lineUserID, errScan := lookupPaymentLineUserID(db, paymentID)
				if errScan == nil && lineUserID != "" {
					dateStr := time.Now().Format("02/01/2006 15:04")
					imageURL := ""
					if slipPathStr != "" {
						baseURL := GetBaseURLFromWebhook()
						if baseURL == "" {
							baseURL = "https://" + r.Host // Fallback
						}
						imageURL, _ = SignedLineMediaURL(baseURL, slipPathStr, time.Now())
					}
					go PushReceiptFlexMessage(lineUserID, paymentID, roomNumber, dateStr, amount, imageURL)
				}
			}

			w.WriteHeader(http.StatusOK)
		}
		if r.Method == "DELETE" {
			paymentID := r.URL.Query().Get("payment_id")
			filename := r.URL.Query().Get("filename")
			if paymentID == "" {
				http.Error(w, "Missing payment_id", http.StatusBadRequest)
				return
			}

			// ถ้ามี filename คือลบไฟล์รูปภาพสลิปอย่างเดียว
			if filename != "" {
				var slipPathArrayStr, currentStatus string
				err := db.QueryRow("SELECT COALESCE(slip_path_array,'[]'), COALESCE(payment_status,'pending') FROM payments WHERE payment_id = ?", paymentID).Scan(&slipPathArrayStr, &currentStatus)
				if err != nil {
					http.Error(w, "models.Payment not found", http.StatusNotFound)
					return
				}
				if currentStatus == "paid" || currentStatus == "voided" || currentStatus == "refunded" {
					http.Error(w, "Cannot remove slip from paid, voided, or refunded bill", http.StatusBadRequest)
					return
				}
				var savedFiles []string
				if slipPathArrayStr != "" && slipPathArrayStr != "[]" {
					json.Unmarshal([]byte(slipPathArrayStr), &savedFiles)
				}
				var updatedFiles []string
				for _, fn := range savedFiles {
					if fn != filename {
						updatedFiles = append(updatedFiles, fn)
					} else {
						safeRemoveTenantUpload(masterDB, fn, accountID)
					}
				}
				var firstFileName string
				if len(updatedFiles) > 0 {
					firstFileName = updatedFiles[0]
				}
				slipPathArrayBytes, _ := json.Marshal(updatedFiles)
				newSlipPathArrayStr := string(slipPathArrayBytes)
				if len(updatedFiles) == 0 {
					newSlipPathArrayStr = "[]"
				}
				_, err = db.Exec("UPDATE payments SET slip_path = ?, slip_path_array = ?, last_updated = ? WHERE payment_id = ?", firstFileName, newSlipPathArrayStr, canonicalUTCTimestamp(), paymentID)
				if err != nil {
					http.Error(w, "Delete slip failed", http.StatusInternalServerError)
					return
				}
				if accountID > 0 {
					publishLineChanges(masterDB, db, accountID)
				}
				w.WriteHeader(http.StatusOK)
				return
			}

			// ถ้าไม่มี filename คือลบบิลการเงินทั้งหมด
			var roomNumber, status, slipPath, slipPathArrayStr string
			var amount float64
			err := db.QueryRow("SELECT COALESCE(room_number, ''), COALESCE(amount, 0), COALESCE(payment_status, 'pending'), COALESCE(slip_path, ''), COALESCE(slip_path_array, '[]') FROM payments WHERE payment_id = ?", paymentID).
				Scan(&roomNumber, &amount, &status, &slipPath, &slipPathArrayStr)
			if err != nil {
				http.Error(w, "Payment not found", http.StatusNotFound)
				return
			}
			if status == "paid" || status == "partial" {
				http.Error(w, "Cannot delete paid or partial bill; use /api/payments/void or /api/payments/refund", http.StatusBadRequest)
				return
			}

			var slipFiles []string
			if slipPathArrayStr != "" && slipPathArrayStr != "[]" {
				_ = json.Unmarshal([]byte(slipPathArrayStr), &slipFiles)
			}
			if slipPath != "" {
				slipFiles = append(slipFiles, slipPath)
			}

			_, err = db.Exec("DELETE FROM payments WHERE payment_id = ?", paymentID)
			if err != nil {
				http.Error(w, "Delete failed", http.StatusInternalServerError)
				return
			}
			for _, fn := range slipFiles {
				safeRemoveTenantUpload(masterDB, fn, accountID)
			}
			db.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Delete Payment', 'ลบบิลห้อง ' || ? || ' ยอด ' || ? || ' บาท', ?)", roomNumber, amount, time.Now().Format("2006-01-02 15:04:05"))
			if accountID > 0 {
				publishLineChanges(masterDB, db, accountID)
			}
			w.WriteHeader(http.StatusOK)
		}
		if r.Method == "PATCH" {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			var payload struct {
				PaymentID     int     `json:"payment_id"`
				Amount        float64 `json:"amount"`
				PaymentStatus string  `json:"payment_status"`
				Reason        string  `json:"reason"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, "Invalid data", http.StatusBadRequest)
				return
			}

			var currentStatus string
			var currentAmount, currentPaidAmount float64
			if err := db.QueryRow("SELECT COALESCE(payment_status, 'pending'), COALESCE(amount, 0), COALESCE(paid_amount, 0) FROM payments WHERE payment_id = ?", payload.PaymentID).Scan(&currentStatus, &currentAmount, &currentPaidAmount); err != nil {
				http.Error(w, "Payment not found", http.StatusNotFound)
				return
			}
			if currentStatus == "voided" || currentStatus == "refunded" {
				http.Error(w, "Cannot modify voided or refunded payment", http.StatusBadRequest)
				return
			}

			actorName := "unknown"
			if adminID, ok := r.Context().Value("admin_id").(int); ok && adminID > 0 {
				_ = masterDB.QueryRow("SELECT COALESCE(username, 'unknown') FROM admins WHERE id = ?", adminID).Scan(&actorName)
			}

			nowUTC := canonicalUTCTimestamp()
			if payload.PaymentStatus == "paid" {
				currentDate := time.Now().Format("2006-01-02")
				_, err := db.Exec("UPDATE payments SET payment_status = 'paid', paid_amount = amount, payment_date = ?, last_updated = ? WHERE payment_id = ?", currentDate, nowUTC, payload.PaymentID)
				if err != nil {
					http.Error(w, "Update failed", http.StatusInternalServerError)
					return
				}
				_, _ = db.Exec("INSERT INTO financial_audits (payment_id, action_type, actor, reason, previous_amount, new_amount, previous_status, new_status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
					payload.PaymentID, "CONFIRM", actorName, payload.Reason, currentAmount, currentAmount, currentStatus, "paid", time.Now().Format("2006-01-02 15:04:05"))

				roomNumber, _, amount, slipPathStr, lineUserID, errScan := lookupPaymentLineUserID(db, payload.PaymentID)
				if errScan == nil && lineUserID != "" {
					dateStr := time.Now().Format("02/01/2006 15:04")
					imageURL := ""
					if slipPathStr != "" {
						baseURL := GetBaseURLFromWebhook()
						if baseURL == "" {
							baseURL = "https://" + r.Host // Fallback
						}
						imageURL, _ = SignedLineMediaURL(baseURL, slipPathStr, time.Now())
					}
					go PushReceiptFlexMessage(lineUserID, fmt.Sprintf("%d", payload.PaymentID), roomNumber, dateStr, amount, imageURL)
				} else {
					fmt.Println("Error scanning user or empty lineUserID:", errScan, "lineUserID:", lineUserID)
				}
				db.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Confirm Payment', 'ยืนยันรับชำระเงินบิล ' || ?, ?)", payload.PaymentID, time.Now().Format("2006-01-02 15:04:05"))
			} else if payload.PaymentStatus == "rejected" {
				// Change status back to pending, clear slip fields and replay payload so resident can re-upload
				_, err := db.Exec("UPDATE payments SET payment_status = 'pending', slip_path = '', slip_path_array = '[]', slip_payload = '', last_updated = ? WHERE payment_id = ?", nowUTC, payload.PaymentID)
				if err != nil {
					http.Error(w, "Update failed", http.StatusInternalServerError)
					return
				}
				_, _ = db.Exec("INSERT INTO financial_audits (payment_id, action_type, actor, reason, previous_amount, new_amount, previous_status, new_status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
					payload.PaymentID, "REJECT_SLIP", actorName, payload.Reason, currentAmount, currentAmount, currentStatus, "pending", time.Now().Format("2006-01-02 15:04:05"))

				roomNumber, _, _, _, lineUserID, errScan := lookupPaymentLineUserID(db, payload.PaymentID)
				if errScan == nil && lineUserID != "" {
					msg := fmt.Sprintf("สลิปโอนเงินสำหรับบิลห้อง %s ไม่ถูกต้องค่ะ\nกรุณากดเมนู 'การเงิน' เพื่อตรวจสอบบิล และอัปโหลดรูปสลิปที่ถูกต้องเข้ามาใหม่อีกครั้งนะคะ", roomNumber)
					go PushLineMessage(lineUserID, msg)
				}

				db.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Reject Slip', 'ปฏิเสธสลิปบิล ' || ?, ?)", payload.PaymentID, time.Now().Format("2006-01-02 15:04:05"))
			} else {
				if currentStatus == "paid" || currentStatus == "partial" {
					http.Error(w, "Cannot edit paid or partial bill amount directly; use /api/payments/adjust", http.StatusBadRequest)
					return
				}
				if payload.Amount < 0 || payload.Amount < currentPaidAmount {
					http.Error(w, "จำนวนเงินห้ามติดลบหรือน้อยกว่ายอดที่ชำระแล้ว", http.StatusBadRequest)
					return
				}
				_, err := db.Exec("UPDATE payments SET amount = ?, last_updated = ? WHERE payment_id = ?", payload.Amount, nowUTC, payload.PaymentID)
				if err != nil {
					http.Error(w, "Update failed", http.StatusInternalServerError)
					return
				}
				db.Exec("INSERT INTO system_logs (action_type, details, timestamp) VALUES ('Update Payment', 'แก้ไขยอดบิลเป็น ' || ? || ' บาท', ?)", payload.Amount, time.Now().Format("2006-01-02 15:04:05"))
			}
			if accountID > 0 {
				publishLineChanges(masterDB, db, accountID)
			}
			w.WriteHeader(http.StatusOK)
		}
	})

	http.HandleFunc("/api/payments/void", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !IsServicesRole(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		if !ok || adminID <= 0 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		db, err := RequestTenantDB(r, masterDB)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}

		var payload struct {
			PaymentID  int    `json:"payment_id"`
			ExternalID string `json:"external_id"`
			Reason     string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}
		if payload.PaymentID <= 0 && strings.TrimSpace(payload.ExternalID) == "" {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}

		tx, err := db.Begin()
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		resolvedPaymentID, currentStatus, currentAmount, currentPaidAmount, err := resolvePaymentForLedger(tx, payload.PaymentID, payload.ExternalID)
		if err != nil {
			tx.Rollback()
			http.Error(w, "Payment not found", http.StatusNotFound)
			return
		}

		if currentStatus == "voided" {
			tx.Rollback()
			http.Error(w, "Payment already voided", http.StatusBadRequest)
			return
		}
		if currentStatus == "paid" || (currentStatus == "partial" && currentPaidAmount > 0) {
			tx.Rollback()
			http.Error(w, "Cannot void paid or partial bill with collected payments; use /api/payments/refund", http.StatusBadRequest)
			return
		}

		_, err = tx.Exec("UPDATE payments SET payment_status = 'voided', last_updated = ? WHERE payment_id = ?", canonicalUTCTimestamp(), resolvedPaymentID)
		if err != nil {
			tx.Rollback()
			http.Error(w, "Update failed", http.StatusInternalServerError)
			return
		}

		// Audit Log (look up actor from masterDB where admins table lives)
		adminName := "unknown"
		_ = masterDB.QueryRow("SELECT COALESCE(username, 'unknown') FROM admins WHERE id = ?", adminID).Scan(&adminName)

		_, err = tx.Exec("INSERT INTO financial_audits (payment_id, action_type, actor, reason, previous_amount, new_amount, previous_status, new_status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", resolvedPaymentID, "VOID", adminName, payload.Reason, currentAmount, currentAmount, currentStatus, "voided", time.Now().Format("2006-01-02 15:04:05"))
		if err != nil {
			tx.Rollback()
			http.Error(w, "Audit log failed", http.StatusInternalServerError)
			return
		}

		if err := tx.Commit(); err != nil {
			http.Error(w, "Commit failed", http.StatusInternalServerError)
			return
		}
		if accountID := resolveRequestAccountID(masterDB, r); accountID > 0 {
			publishLineChanges(masterDB, db, accountID)
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"message": "Void successful"})
	})

	http.HandleFunc("/api/payments/refund", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !IsServicesRole(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		if !ok || adminID <= 0 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		db, err := RequestTenantDB(r, masterDB)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}

		var payload struct {
			PaymentID  int    `json:"payment_id"`
			ExternalID string `json:"external_id"`
			Reason     string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}
		if payload.PaymentID <= 0 && strings.TrimSpace(payload.ExternalID) == "" {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}

		tx, err := db.Begin()
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		resolvedPaymentID, currentStatus, currentAmount, _, err := resolvePaymentForLedger(tx, payload.PaymentID, payload.ExternalID)
		if err != nil {
			tx.Rollback()
			http.Error(w, "Payment not found", http.StatusNotFound)
			return
		}

		if currentStatus != "paid" && currentStatus != "partial" {
			tx.Rollback()
			http.Error(w, "Only paid or partial bills can be refunded", http.StatusBadRequest)
			return
		}

		_, err = tx.Exec("UPDATE payments SET payment_status = 'refunded', paid_amount = 0, last_updated = ? WHERE payment_id = ?", canonicalUTCTimestamp(), resolvedPaymentID)
		if err != nil {
			tx.Rollback()
			http.Error(w, "Update failed", http.StatusInternalServerError)
			return
		}

		// Audit Log (look up actor from masterDB where admins table lives)
		adminName := "unknown"
		_ = masterDB.QueryRow("SELECT COALESCE(username, 'unknown') FROM admins WHERE id = ?", adminID).Scan(&adminName)

		_, err = tx.Exec("INSERT INTO financial_audits (payment_id, action_type, actor, reason, previous_amount, new_amount, previous_status, new_status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", resolvedPaymentID, "REFUND", adminName, payload.Reason, currentAmount, currentAmount, currentStatus, "refunded", time.Now().Format("2006-01-02 15:04:05"))
		if err != nil {
			tx.Rollback()
			http.Error(w, "Audit log failed", http.StatusInternalServerError)
			return
		}

		if err := tx.Commit(); err != nil {
			http.Error(w, "Commit failed", http.StatusInternalServerError)
			return
		}
		if accountID := resolveRequestAccountID(masterDB, r); accountID > 0 {
			publishLineChanges(masterDB, db, accountID)
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"message": "Refund successful"})
	})
	http.HandleFunc("/api/payments/adjust", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !IsServicesRole(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		adminID, ok := r.Context().Value("admin_id").(int)
		if !ok || adminID <= 0 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		db, err := RequestTenantDB(r, masterDB)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}

		var payload struct {
			PaymentID  int     `json:"payment_id"`
			ExternalID string  `json:"external_id"`
			NewAmount  float64 `json:"new_amount"`
			Reason     string  `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}
		if payload.PaymentID <= 0 && strings.TrimSpace(payload.ExternalID) == "" {
			http.Error(w, "Invalid payload", http.StatusBadRequest)
			return
		}
		if payload.NewAmount < 0 {
			http.Error(w, "Amount cannot be negative", http.StatusBadRequest)
			return
		}

		tx, err := db.Begin()
		if err != nil {
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		resolvedPaymentID, currentStatus, currentAmount, paidAmount, err := resolvePaymentForLedger(tx, payload.PaymentID, payload.ExternalID)
		if err != nil {
			tx.Rollback()
			http.Error(w, "Payment not found", http.StatusNotFound)
			return
		}

		if currentStatus == "paid" || currentStatus == "voided" || currentStatus == "refunded" {
			tx.Rollback()
			http.Error(w, "Cannot adjust paid, voided, or refunded bills", http.StatusBadRequest)
			return
		}
		if payload.NewAmount < paidAmount {
			tx.Rollback()
			http.Error(w, "New amount cannot be less than paid amount", http.StatusBadRequest)
			return
		}

		_, err = tx.Exec("UPDATE payments SET amount = ?, last_updated = ? WHERE payment_id = ?", payload.NewAmount, canonicalUTCTimestamp(), resolvedPaymentID)
		if err != nil {
			tx.Rollback()
			http.Error(w, "Update failed", http.StatusInternalServerError)
			return
		}

		// Audit Log (look up actor from masterDB where admins table lives)
		adminName := "unknown"
		_ = masterDB.QueryRow("SELECT COALESCE(username, 'unknown') FROM admins WHERE id = ?", adminID).Scan(&adminName)

		_, err = tx.Exec("INSERT INTO financial_audits (payment_id, action_type, actor, reason, previous_amount, new_amount, previous_status, new_status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)", resolvedPaymentID, "ADJUST", adminName, payload.Reason, currentAmount, payload.NewAmount, currentStatus, currentStatus, time.Now().Format("2006-01-02 15:04:05"))
		if err != nil {
			tx.Rollback()
			http.Error(w, "Audit log failed", http.StatusInternalServerError)
			return
		}

		if err := tx.Commit(); err != nil {
			http.Error(w, "Commit failed", http.StatusInternalServerError)
			return
		}
		if accountID := resolveRequestAccountID(masterDB, r); accountID > 0 {
			publishLineChanges(masterDB, db, accountID)
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"message": "Adjustment successful"})
	})
}
