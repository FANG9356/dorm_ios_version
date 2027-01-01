import Foundation

@MainActor
enum InvoiceGenerator {
    static func buildPayment(for user: DormUser, month: String, roomType: RoomType?) -> Payment {
        let payment = Payment(month: month)
        let rent = roomType?.price ?? 0
        let isBooking = user.status == "จอง"
        let waterFee = isBooking ? 0 : max(0, roomType?.waterFee ?? 0)
        let electricFee = isBooking ? 0 : max(0, roomType?.electricFee ?? 0)
        let commonFee = isBooking ? 0 : max(0, roomType?.commonFee ?? 0)
        let moveInMonth = BillingCycle.normalizedMonthKey(String(user.moveInDate.prefix(7))) ?? ""
        let isMoveInMonth = month == moveInMonth
        let amount = PaymentAmounts.sum(isBooking ? [user.deposit] : [rent, waterFee, electricFee, commonFee, isMoveInMonth ? user.deposit : 0])

        payment.userId = stableLocalUserID(for: user)
        payment.roomNumber = user.roomNumber
        payment.rentFee = isBooking ? 0 : rent
        payment.depositFee = (isBooking || isMoveInMonth) ? user.deposit : 0
        payment.waterFee = waterFee
        payment.electricFee = electricFee
        payment.commonFee = commonFee
        payment.lateFee = 0
        payment.applianceFee = 0
        payment.amount = amount
        payment.method = paymentMethodLabel(for: user)
        payment.slipPath = user.bookingSlips.first ?? ""
        payment.slipPathArray = user.bookingSlips
        payment.paymentPlan = isBooking ? "booking" : "monthly"
        payment.installmentPhase = user.installmentMonths
        payment.dueDate = BillingCycle.dueDateKey(month: month, moveInDate: user.moveInDate)
        payment.paymentStatus = "pending"
        payment.paidAmount = 0
        payment.paymentDate = ""
        payment.lastUpdated = Date()
        payment.isDirty = true
        return payment
    }

    static func paymentMethodLabel(for user: DormUser) -> String {
        let method = user.paymentMethod == "installment"
            ? String(localized: "ผ่อนชำระ")
            : (user.paymentMethod == "full_payment" ? String(localized: "ชำระเต็มจำนวน") : String(localized: "รอระบุ"))
        let channel = user.paymentChannel == "cash"
            ? String(localized: "เงินสด")
            : (user.paymentChannel == "bank_transfer" ? String(localized: "โอนผ่านธนาคาร") : String(localized: "ยังไม่ได้ระบุช่องทาง"))
        return "\(method) • \(channel)"
    }
}
