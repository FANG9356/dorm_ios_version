package handlers

import (
	"database/sql"
	"dorm_os/models"
	"dorm_os/utils"
	"encoding/json"
	"net/http"
	"time"
)

func SetupDashboardRoutes(db *sql.DB) {
	http.HandleFunc("/api/dashboard-stats", func(w http.ResponseWriter, r *http.Request) {
		utils.EnableCORS(w)
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method != "GET" {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if !IsOperationalRole(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		tenantDB, err := RequestTenantDB(r, db)
		if err != nil {
			http.Error(w, "Tenant unavailable", http.StatusForbidden)
			return
		}
		var stats models.DashboardStats
		currentMonth := time.Now().Format("2006-01")
		tenantDB.QueryRow("SELECT COUNT(*) FROM users WHERE status = 'กำลังพักอาศัย'").Scan(&stats.TotalResidents)
		tenantDB.QueryRow("SELECT COUNT(*) FROM rooms r LEFT JOIN users u ON r.room_number = u.room_number AND u.status = 'กำลังพักอาศัย' WHERE u.user_id IS NULL").Scan(&stats.EmptyRooms)
		tenantDB.QueryRow("SELECT COALESCE(SUM(amount), 0) FROM payments WHERE payment_date LIKE ? AND payment_status = 'paid'", currentMonth+"%").Scan(&stats.IncomeThisMonth)
		tenantDB.QueryRow("SELECT COALESCE(SUM(amount), 0) FROM payments WHERE month = ? AND payment_status = 'paid'", currentMonth).Scan(&stats.BillingCycleIncome)
		tenantDB.QueryRow("SELECT COUNT(*) FROM payments WHERE month = ? AND payment_status IN ('pending', 'checking')", currentMonth).Scan(&stats.PendingBills)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(stats)
	})
}
