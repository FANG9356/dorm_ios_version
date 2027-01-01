package utils

import (
	"fmt"
	"math"
	"strings"

	"github.com/sigurn/crc16"
)

// GeneratePromptPayPayload generates an EMVCo standard string for PromptPay.
// targetID can be a 10-digit mobile number starting with 0 (tag 01),
// a 13-digit National/Tax ID (tag 02), or a 15-digit e-Wallet ID (tag 03).
func GeneratePromptPayPayload(targetID string, amount float64) string {
	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
		return ""
	}

	// Remove any dashes or spaces
	targetID = strings.ReplaceAll(targetID, "-", "")
	targetID = strings.ReplaceAll(targetID, " ", "")
	if targetID == "" {
		return ""
	}
	for _, r := range targetID {
		if r < '0' || r > '9' {
			return ""
		}
	}

	var subTag string
	switch {
	case len(targetID) == 10 && strings.HasPrefix(targetID, "0"):
		// Phone Number format: 0066 + 9 digits
		formattedPhone := "0066" + targetID[1:]
		subTag = fmt.Sprintf("01%02d%s", len(formattedPhone), formattedPhone)
	case len(targetID) == 13:
		// National ID / Tax ID format
		subTag = fmt.Sprintf("02%02d%s", len(targetID), targetID)
	case len(targetID) == 15:
		// e-Wallet ID format
		subTag = fmt.Sprintf("03%02d%s", len(targetID), targetID)
	default:
		return ""
	}

	// Tag 29: Merchant Account Information
	subTag00 := "0016A000000677010111" // Application ID for PromptPay
	tag29Val := subTag00 + subTag
	tag29 := fmt.Sprintf("29%02d%s", len(tag29Val), tag29Val)

	// Build the payload string before CRC
	// 00 = Payload Format Indicator (01)
	// 01 = Point of Initiation Method (12 = dynamic/with amount, 11 = static)
	// 58 = Country Code (TH)
	// 53 = Currency Code (764 for THB)
	var payload string
	if amount > 0 {
		amountStr := fmt.Sprintf("%.2f", amount)
		tag54 := fmt.Sprintf("54%02d%s", len(amountStr), amountStr)
		payload = "000201010212" + tag29 + "5802TH5303764" + tag54 + "6304"
	} else {
		payload = "000201010211" + tag29 + "5802TH5303764" + "6304"
	}

	// Calculate CRC16-CCITT
	table := crc16.MakeTable(crc16.CRC16_CCITT_FALSE)
	crc := crc16.Checksum([]byte(payload), table)

	// Append CRC (4 hex characters)
	return fmt.Sprintf("%s%04X", payload, crc)
}
