package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func setupMessageTestEnv(t *testing.T, ownerID int) (*sql.DB, *sql.DB) {
	t.Helper()
	tmpDir := t.TempDir()
	origDataDir := os.Getenv("DORM_DATA_DIR")
	t.Cleanup(func() {
		if origDataDir == "" {
			_ = os.Unsetenv("DORM_DATA_DIR")
		} else {
			_ = os.Setenv("DORM_DATA_DIR", origDataDir)
		}
	})
	_ = os.Setenv("DORM_DATA_DIR", tmpDir)

	master := newPhase1MasterDB(t)
	_, err := master.Exec(`INSERT INTO admins (id, username, password, role, email) VALUES (?, 'owner', 'hash', 'superadmin', 'owner@dorm.test')`, ownerID)
	if err != nil {
		t.Fatal(err)
	}

	tenantDB, err := GetTenantDB(ownerID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dbMutex.Lock()
		if entry, ok := tenantDBs[ownerID]; ok {
			_ = entry.db.Close()
			delete(tenantDBs, ownerID)
		}
		dbMutex.Unlock()
		_ = os.RemoveAll("./dorm_data/tenant_" + string(rune('0'+ownerID))) // no-op if DORM_DATA_DIR used
	})

	_, _ = tenantDB.Exec("DELETE FROM resident_messages")
	_, _ = tenantDB.Exec("DELETE FROM users WHERE user_id = 10 OR line_user_id = 'U_RESIDENT_104'")
	_, err = tenantDB.Exec(`INSERT INTO users (user_id, external_id, room_number, full_name, status, line_user_id, bot_state) VALUES
		(10, 'ext-104', '104', 'นายภคพล สุขมี', 'กำลังพักอาศัย', 'U_RESIDENT_104', 'none')`)
	if err != nil {
		t.Fatal(err)
	}

	return master, tenantDB
}

func withAdminContext(req *http.Request, ownerID int) *http.Request {
	ctx := context.WithValue(req.Context(), "admin_id", ownerID)
	ctx = context.WithValue(ctx, "admin_role", "superadmin")
	return req.WithContext(ctx)
}

func TestLineContactAdminFlowPersistsMessagesAndResetsOnMenu(t *testing.T) {
	master, tenantDB := setupMessageTestEnv(t, 9901)

	// 1. User clicks "ฝากข้อความถึงแอดมิน"
	handleTextMessage(master, tenantDB, 1, "reply-1", "U_RESIDENT_104", "ฝากข้อความถึงแอดมิน", "https://dorminet.studio")

	var botState string
	if err := tenantDB.QueryRow("SELECT bot_state FROM users WHERE line_user_id = 'U_RESIDENT_104'").Scan(&botState); err != nil {
		t.Fatal(err)
	}
	if botState != "contact_admin" {
		t.Fatalf("expected bot_state 'contact_admin', got %q", botState)
	}

	// 2. User types an inquiry while in contact_admin state
	handleTextMessage(master, tenantDB, 1, "reply-2", "U_RESIDENT_104", "อยากทราบว่าจ่ายเงินตามเงื่อนไขเดิมหลังสิ้นปีได้ไหมคะ", "https://dorminet.studio")

	var count int
	var savedMsg, senderRole string
	if err := tenantDB.QueryRow("SELECT COUNT(*), message, sender_role FROM resident_messages WHERE line_user_id = 'U_RESIDENT_104'").Scan(&count, &savedMsg, &senderRole); err != nil {
		t.Fatal(err)
	}
	if count != 1 || senderRole != "resident" || savedMsg != "อยากทราบว่าจ่ายเงินตามเงื่อนไขเดิมหลังสิ้นปีได้ไหมคะ" {
		t.Fatalf("unexpected saved message: count=%d role=%q msg=%q", count, senderRole, savedMsg)
	}

	// Bot stays in contact_admin so resident can send follow-up messages
	_ = tenantDB.QueryRow("SELECT bot_state FROM users WHERE line_user_id = 'U_RESIDENT_104'").Scan(&botState)
	if botState != "contact_admin" {
		t.Fatalf("expected bot_state to remain 'contact_admin', got %q", botState)
	}

	// 3. User clicks "เมนู" to exit contact_admin mode
	handleTextMessage(master, tenantDB, 1, "reply-3", "U_RESIDENT_104", "เมนู", "https://dorminet.studio")
	_ = tenantDB.QueryRow("SELECT bot_state FROM users WHERE line_user_id = 'U_RESIDENT_104'").Scan(&botState)
	if botState != "none" {
		t.Fatalf("expected bot_state 'none' after เมนู, got %q", botState)
	}
}

func TestMessagesAPIThreadsReplyAndRead(t *testing.T) {
	master, tenantDB := setupMessageTestEnv(t, 9902)

	_, err := tenantDB.Exec(`INSERT INTO resident_messages (user_id, room_number, line_user_id, sender_role, sender_name, message, is_read, created_at) VALUES
		(10, '104', 'U_RESIDENT_104', 'resident', 'นายภคพล สุขมี', 'ขอเลื่อนชำระค่าเช่าเป็นวันที่ 5 ได้ไหมครับ', 0, '2027-01-01T12:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}

	// Mock LINE push
	origPush := linePushTextFn
	var pushedTo, pushedText string
	linePushTextFn = func(lineUserID, text string) error {
		pushedTo = lineUserID
		pushedText = text
		return nil
	}
	t.Cleanup(func() { linePushTextFn = origPush })

	// 1. GET /api/messages (threads list)
	req := withAdminContext(httptest.NewRequest(http.MethodGet, "/api/messages", nil), 9902)
	rec := httptest.NewRecorder()
	messagesGetHandler(master)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/messages status=%d body=%s", rec.Code, rec.Body.String())
	}

	var listResp struct {
		Threads     []ResidentMessageThread `json:"threads"`
		UnreadTotal int                     `json:"unread_total"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.UnreadTotal != 1 || len(listResp.Threads) != 1 || listResp.Threads[0].RoomNumber != "104" {
		t.Fatalf("unexpected threads response: %+v", listResp)
	}

	// 2. POST /api/messages/reply
	replyBody, _ := json.Marshal(map[string]string{
		"line_user_id": "U_RESIDENT_104",
		"message":      "ได้เลยครับ ห้อง 104 ชำระวันที่ 5 ได้ตามปกติครับ",
	})
	replyReq := withAdminContext(httptest.NewRequest(http.MethodPost, "/api/messages/reply", bytes.NewReader(replyBody)), 9902)
	replyRec := httptest.NewRecorder()
	messagesReplyHandler(master)(replyRec, replyReq)
	if replyRec.Code != http.StatusOK {
		t.Fatalf("POST /api/messages/reply status=%d body=%s", replyRec.Code, replyRec.Body.String())
	}
	if pushedTo != "U_RESIDENT_104" || pushedText == "" {
		t.Fatalf("expected LINE push to U_RESIDENT_104, got to=%q text=%q", pushedTo, pushedText)
	}

	// 3. GET /api/messages?line_user_id=U_RESIDENT_104
	threadReq := withAdminContext(httptest.NewRequest(http.MethodGet, "/api/messages?line_user_id=U_RESIDENT_104", nil), 9902)
	threadRec := httptest.NewRecorder()
	messagesGetHandler(master)(threadRec, threadReq)
	if threadRec.Code != http.StatusOK {
		t.Fatalf("GET thread status=%d body=%s", threadRec.Code, threadRec.Body.String())
	}
	var threadResp struct {
		Messages []ResidentMessage `json:"messages"`
	}
	if err := json.NewDecoder(threadRec.Body).Decode(&threadResp); err != nil {
		t.Fatal(err)
	}
	if len(threadResp.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(threadResp.Messages))
	}
	if !threadResp.Messages[0].IsRead {
		t.Fatal("expected resident message to be marked read after admin reply")
	}
}
