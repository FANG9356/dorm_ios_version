package utils

import (
	"encoding/json"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
	"github.com/sigurn/crc16"
)

func createTestQRSlipPNG(t *testing.T, qrPayload string) string {
	t.Helper()
	writer := qrcode.NewQRCodeWriter()
	matrix, err := writer.Encode(qrPayload, gozxing.BarcodeFormat_QR_CODE, 240, 240, nil)
	if err != nil {
		t.Fatalf("encode test QR: %v", err)
	}
	path := filepath.Join(t.TempDir(), "slip.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create slip PNG: %v", err)
	}
	if err := png.Encode(f, matrix); err != nil {
		f.Close()
		t.Fatalf("write slip PNG: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close slip PNG: %v", err)
	}
	return path
}

func TestVerifySlipFailsClosedWhenExpectedReceiverEmpty(t *testing.T) {
	slipPath := createTestQRSlipPNG(t, "000201010211004100060000010120TESTSLIPPAYLOAD123456304ABCD")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"success": true,
			"code":    200,
			"message": "ok",
			"data": map[string]interface{}{
				"success": true,
				"amount":  3500.00,
				"receiver": map[string]interface{}{
					"proxy":   map[string]interface{}{"value": "0812345678"},
					"account": map[string]interface{}{"value": "1234567890"},
				},
			},
		})
	}))
	defer server.Close()

	t.Setenv("EASYSLIP_API_KEY", "test-api-key")
	t.Setenv("EASYSLIP_API", server.URL)

	for _, emptyReceiver := range []string{"", "   ", "\t\n"} {
		ok, reason, payload := VerifySlip(slipPath, 3500.00, emptyReceiver)
		if ok {
			t.Fatalf("VerifySlip(%q) unexpectedly succeeded when expectedReceiver is empty", emptyReceiver)
		}
		if payload == "" {
			t.Fatalf("expected non-empty QR payload")
		}
		if !strings.Contains(reason, "บัญชีรับโอน") {
			t.Fatalf("unexpected reason for empty receiver: %q", reason)
		}

		f, err := os.Open(slipPath)
		if err != nil {
			t.Fatal(err)
		}
		directOK, directReason := verifyWithSlipOK(f, server.URL, "test-api-key", 3500.00, emptyReceiver)
		_ = f.Close()
		if directOK {
			t.Fatalf("verifyWithSlipOK(%q) unexpectedly succeeded when expectedReceiver is empty", emptyReceiver)
		}
		if !strings.Contains(directReason, "บัญชีรับโอน") {
			t.Fatalf("unexpected direct reason for empty receiver: %q", directReason)
		}
	}

	ok, reason, _ := VerifySlip(slipPath, 3500.00, "0812345678")
	if !ok {
		t.Fatalf("VerifySlip failed with matching receiver and amount: %s", reason)
	}

	mismatchOK, _, _ := VerifySlip(slipPath, 3500.00, "0999999999")
	if mismatchOK {
		t.Fatalf("VerifySlip succeeded with mismatched receiver")
	}
}

func TestGeneratePromptPayPayloadValidation(t *testing.T) {
	cases := []struct {
		name      string
		targetID  string
		amount    float64
		wantEmpty bool
		wantSub   string
		wantMode  string
	}{
		{
			name:     "valid 10-digit mobile with amount",
			targetID: "0812345678",
			amount:   3500.50,
			wantSub:  "01130066812345678",
			wantMode: "010212",
		},
		{
			name:     "valid formatted 10-digit mobile static",
			targetID: "081-234-5678",
			amount:   0,
			wantSub:  "01130066812345678",
			wantMode: "010211",
		},
		{
			name:     "valid 13-digit national/tax ID",
			targetID: "1-2345-67890-12-3",
			amount:   1200,
			wantSub:  "02131234567890123",
			wantMode: "010212",
		},
		{
			name:     "valid 15-digit e-wallet ID",
			targetID: "123456789012345",
			amount:   50,
			wantSub:  "0315123456789012345",
			wantMode: "010212",
		},
		{name: "empty target", targetID: "", amount: 100, wantEmpty: true},
		{name: "non-numeric target", targetID: "08123abc78", amount: 100, wantEmpty: true},
		{name: "10-digit not starting with zero", targetID: "1812345678", amount: 100, wantEmpty: true},
		{name: "wrong length 9", targetID: "081234567", amount: 100, wantEmpty: true},
		{name: "wrong length 12", targetID: "123456789012", amount: 100, wantEmpty: true},
		{name: "wrong length 14", targetID: "12345678901234", amount: 100, wantEmpty: true},
		{name: "wrong length 16", targetID: "1234567890123456", amount: 100, wantEmpty: true},
		{name: "negative amount", targetID: "0812345678", amount: -1, wantEmpty: true},
		{name: "NaN amount", targetID: "0812345678", amount: math.NaN(), wantEmpty: true},
		{name: "Inf amount", targetID: "0812345678", amount: math.Inf(1), wantEmpty: true},
	}

	table := crc16.MakeTable(crc16.CRC16_CCITT_FALSE)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := GeneratePromptPayPayload(tc.targetID, tc.amount)
			if tc.wantEmpty {
				if got != "" {
					t.Fatalf("got %q, want empty string", got)
				}
				return
			}
			if got == "" {
				t.Fatal("expected non-empty PromptPay payload")
			}
			if !strings.Contains(got, tc.wantSub) {
				t.Fatalf("payload %q missing expected subtag %q", got, tc.wantSub)
			}
			if !strings.Contains(got, tc.wantMode) {
				t.Fatalf("payload %q missing initiation mode %q", got, tc.wantMode)
			}
			if len(got) < 8 {
				t.Fatalf("payload too short: %q", got)
			}
			body, crcHex := got[:len(got)-4], got[len(got)-4:]
			expectedCRC := crc16.Checksum([]byte(body), table)
			if strings.ToUpper(crcHex) != strings.ToUpper(formatCRC4(expectedCRC)) {
				t.Fatalf("invalid CRC in %q (got %s)", got, crcHex)
			}
		})
	}
}

func formatCRC4(v uint16) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{
		digits[(v>>12)&0xF],
		digits[(v>>8)&0xF],
		digits[(v>>4)&0xF],
		digits[v&0xF],
	})
}

func TestApplyCORSDynamicAllowedOrigins(t *testing.T) {
	t.Run("default origins", func(t *testing.T) {
		t.Setenv("CORS_ALLOWED_ORIGINS", "")
		for _, allowed := range []string{"https://dorminet.studio", "https://liff.line.me"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
			req.Header.Set("Origin", allowed)
			ApplyCORS(rec, req)
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != allowed {
				t.Fatalf("origin %q: got ACAO=%q, want %q", allowed, got, allowed)
			}
			if got := rec.Header().Get("Vary"); got != "Origin" {
				t.Fatalf("got Vary=%q, want Origin", got)
			}
		}

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		req.Header.Set("Origin", "https://evil.example")
		ApplyCORS(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("untrusted origin allowed: %q", got)
		}
		if got := rec.Header().Get("Vary"); got != "Origin" {
			t.Fatalf("got Vary=%q, want Origin", got)
		}
	})

	t.Run("configured origins and no wildcard in EnableCORS", func(t *testing.T) {
		t.Setenv("CORS_ALLOWED_ORIGINS", "https://app.example.test/, https://admin.example.test")

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		req.Header.Set("Origin", "https://app.example.test")
		ApplyCORS(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.test" {
			t.Fatalf("got ACAO=%q, want https://app.example.test", got)
		}

		rejected := httptest.NewRecorder()
		rejectedReq := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		rejectedReq.Header.Set("Origin", "https://dorminet.studio")
		ApplyCORS(rejected, rejectedReq)
		if got := rejected.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("origin outside custom list allowed: %q", got)
		}

		legacyRec := httptest.NewRecorder()
		EnableCORS(legacyRec)
		if got := legacyRec.Header().Get("Access-Control-Allow-Origin"); got == "*" {
			t.Fatalf("EnableCORS unexpectedly emitted wildcard ACAO")
		}
	})
}
