package handlers

import (
	"os"
	"strings"
)

func buildContactMenuFlexMessage() map[string]interface{} {
	phone := strings.TrimSpace(os.Getenv("DORM_CONTACT_PHONE"))
	if phone == "" {
		phone = "081-234-5678"
	}
	hours := strings.TrimSpace(os.Getenv("DORM_CONTACT_HOURS"))
	if hours == "" {
		hours = "จ.-ส. 08:00-20:00 น."
	}
	telDigits := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || r == '+' {
			return r
		}
		return -1
	}, phone)
	if telDigits == "" {
		telDigits = "0812345678"
	}

	return map[string]interface{}{
		"type": "bubble",
		"size": "mega",
		"header": map[string]interface{}{
			"type":   "box",
			"layout": "vertical",
			"contents": []interface{}{
				map[string]interface{}{
					"type":   "text",
					"text":   "ช่องทางการติดต่อ",
					"weight": "bold",
					"size":   "xl",
					"color":  "#111111",
				},
				map[string]interface{}{
					"type":  "text",
					"text":  "CONTACT & EMERGENCY",
					"size":  "xs",
					"color": "#888888",
				},
			},
		},
		"body": map[string]interface{}{
			"type":   "box",
			"layout": "vertical",
			"contents": []interface{}{
				map[string]interface{}{
					"type":    "box",
					"layout":  "vertical",
					"margin":  "lg",
					"spacing": "sm",
					"contents": []interface{}{
						map[string]interface{}{
							"type":   "text",
							"text":   "ติดต่อนิติบุคคล",
							"weight": "bold",
							"size":   "sm",
							"color":  "#111111",
						},
						map[string]interface{}{
							"type":    "box",
							"layout":  "baseline",
							"spacing": "sm",
							"contents": []interface{}{
								map[string]interface{}{"type": "text", "text": "เวลาทำการ", "color": "#888888", "size": "xs", "flex": 3},
								map[string]interface{}{"type": "text", "text": hours, "color": "#111111", "size": "xs", "flex": 5, "wrap": true},
							},
						},
						map[string]interface{}{
							"type":   "button",
							"style":  "secondary",
							"height": "sm",
							"action": map[string]interface{}{
								"type":  "uri",
								"label": "โทรติดต่อ: " + phone,
								"uri":   "tel:" + telDigits,
							},
							"color": "#f1f5f9",
						},
						map[string]interface{}{
							"type":   "button",
							"style":  "secondary",
							"height": "sm",
							"action": map[string]interface{}{
								"type":  "message",
								"label": "ส่งข้อความถึงนิติบุคคล",
								"text":  "ส่งข้อความถึงนิติบุคคล",
							},
							"color": "#f1f5f9",
						},
					},
				},
				map[string]interface{}{
					"type":   "separator",
					"margin": "lg",
					"color":  "#eeeeee",
				},
				map[string]interface{}{
					"type":    "box",
					"layout":  "vertical",
					"margin":  "lg",
					"spacing": "sm",
					"contents": []interface{}{
						map[string]interface{}{
							"type":   "text",
							"text":   "หมายเลขโทรศัพท์ฉุกเฉิน",
							"weight": "bold",
							"size":   "sm",
							"color":  "#111111",
						},
						map[string]interface{}{
							"type":   "button",
							"style":  "secondary",
							"height": "sm",
							"action": map[string]interface{}{
								"type":  "uri",
								"label": "สถาบันการแพทย์ฉุกเฉิน (1669)",
								"uri":   "tel:1669",
							},
							"color": "#f1f5f9",
						},
						map[string]interface{}{
							"type":   "text",
							"text":   "ใช้เมื่อเจ็บป่วยหรือได้รับบาดเจ็บ",
							"size":   "xs",
							"color":  "#aaaaaa",
							"margin": "xs",
						},
						map[string]interface{}{
							"type":   "button",
							"style":  "secondary",
							"height": "sm",
							"action": map[string]interface{}{
								"type":  "uri",
								"label": "แจ้งเหตุเพลิงไหม้ (199)",
								"uri":   "tel:199",
							},
							"color": "#f1f5f9",
						},
						map[string]interface{}{
							"type":   "text",
							"text":   "ใช้เมื่อเกิดเพลิงไหม้หรือควันไฟ",
							"size":   "xs",
							"color":  "#aaaaaa",
							"margin": "xs",
						},
						map[string]interface{}{
							"type":   "button",
							"style":  "secondary",
							"height": "sm",
							"action": map[string]interface{}{
								"type":  "uri",
								"label": "เหตุด่วนเหตุร้าย (191)",
								"uri":   "tel:191",
							},
							"color": "#f1f5f9",
						},
						map[string]interface{}{
							"type":   "text",
							"text":   "ใช้เมื่อเกิดเหตุการณ์อาชญากรรมหรือเหตุด่วน",
							"size":   "xs",
							"color":  "#aaaaaa",
							"margin": "xs",
							"wrap":   true,
						},
					},
				},
			},
		},
	}
}
