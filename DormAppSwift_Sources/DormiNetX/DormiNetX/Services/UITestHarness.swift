import Foundation
import SwiftData
import CryptoKit

@MainActor
enum UITestHarness {
    private static var configured = false

    static var isUITesting: Bool {
        ProcessInfo.processInfo.arguments.contains("-UITesting")
    }

    static var isAuthenticatedLaunch: Bool {
        isUITesting && ProcessInfo.processInfo.arguments.contains("-UITestAuthenticated")
    }

    static var isRunningUnitTests: Bool {
        let info = ProcessInfo.processInfo
        return info.environment["XCTestConfigurationFilePath"] != nil && !isUITesting
    }

    static func configureIfNeeded() {
        guard isUITesting, !configured else { return }
        configured = true

        UITestMockURLProtocol.reset()
        try? SyncOutbox().removeAll()

        let defaults = UserDefaults.standard
        let keysToClear = [
            "isLoggedIn", "adminID", "userRole", "userName", "userEmail",
            "securityTokenEnabled", "credentialsMigrated",
            "sync.account.1.version", "sync.account.1.pending", "sync.account.1.revision"
        ]
        for key in keysToClear {
            defaults.removeObject(forKey: key)
        }
        defaults.set(true, forKey: "hasSeenNotificationOnboarding")

        try? CredentialStore.shared.setToken(nil)
        try? CredentialStore.shared.setSavedAccountsData(nil)

        if isAuthenticatedLaunch {
            let token = makeTestJWT(adminID: 1, accountID: 1, role: "superadmin")
            try? CredentialStore.shared.setToken(token)
            APIService.shared.currentEmail = "admin@dorm.test"
            APIService.shared.userRole = "superadmin"
            defaults.set(true, forKey: "isLoggedIn")
            defaults.set(1, forKey: "adminID")
            defaults.set("superadmin", forKey: "userRole")
            defaults.set("Test Admin", forKey: "userName")
            defaults.set("admin@dorm.test", forKey: "userEmail")
            defaults.set(0, forKey: "sync.account.1.version")
            defaults.set(false, forKey: "sync.account.1.pending")
        } else {
            APIService.shared.currentEmail = nil
            APIService.shared.userRole = nil
            defaults.set(false, forKey: "isLoggedIn")
        }
    }

    static func seedIfNeeded(in context: ModelContext) {
        guard isUITesting else { return }
        do {
            let existingRoomTypes = try context.fetchCount(FetchDescriptor<RoomType>())
            let existingRooms = try context.fetchCount(FetchDescriptor<Room>())
            guard existingRoomTypes == 0 && existingRooms == 0 else { return }

            let standard = RoomType(name: "Standard", price: 3500)
            standard.waterFee = 150
            standard.electricFee = 7
            standard.commonFee = 0
            standard.lateFee = 100
            standard.isDirty = false
            context.insert(standard)

            let room101 = Room(roomNumber: "101", roomType: "Standard", ownerAccountID: 1)
            room101.isDirty = false
            let room102 = Room(roomNumber: "102", roomType: "Standard", ownerAccountID: 1)
            room102.isDirty = false
            context.insert(room101)
            context.insert(room102)

            let moveInDate = AppDate.dateKey(from: Date())
            let currentMonth = AppDate.monthKey(from: Date())

            let tenant = DormUser(firstName: "สมหญิง", lastName: "ใจดี")
            tenant.roomNumber = "101"
            tenant.status = "กำลังพักอาศัย"
            tenant.moveInDate = moveInDate
            tenant.deposit = 3500
            tenant.paymentMethod = "full_payment"
            tenant.paymentChannel = "cash"
            tenant.indefiniteContract = 1
            tenant.isDirty = false
            context.insert(tenant)

            let payment = Payment(month: currentMonth, amount: 3500)
            payment.userId = stableLocalUserID(for: tenant)
            payment.roomNumber = "101"
            payment.rentFee = 3500
            payment.depositFee = 0
            payment.paymentPlan = "monthly"
            payment.paymentStatus = "pending"
            payment.paidAmount = 0
            payment.paymentDate = ""
            payment.dueDate = BillingCycle.dueDateKey(month: currentMonth, moveInDate: moveInDate)
            payment.method = "ชำระเต็มจำนวน • เงินสด"
            payment.isDirty = false
            context.insert(payment)

            let maintenance = Maintenance(roomNumber: "101", issue: "ก๊อกน้ำรั่ว")
            maintenance.status = "รอดำเนินการ"
            maintenance.reportedAt = AppDate.thaiDateTime(Date())
            maintenance.isDirty = false
            context.insert(maintenance)

            try context.save()
        } catch {
            print("UITestHarness seed failed: \(error)")
        }
    }

    nonisolated static func makeTestJWT(adminID: Int, accountID: Int, role: String) -> String {
        let headerData = (try? JSONSerialization.data(withJSONObject: ["alg": "HS256", "typ": "JWT"])) ?? Data()
        let payloadData = (try? JSONSerialization.data(withJSONObject: [
            "admin_id": adminID,
            "account_id": accountID,
            "role": role,
            "exp": 4_102_444_800.0
        ])) ?? Data()
        return "\(base64URL(headerData)).\(base64URL(payloadData)).uitest-signature"
    }

    nonisolated private static func base64URL(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }
}

final class UITestMockURLProtocol: URLProtocol, @unchecked Sendable {
    nonisolated private static let stateLock = NSLock()
    nonisolated(unsafe) private static var syncVersion = 0
    nonisolated(unsafe) private static var latestPayload: Data?
    nonisolated(unsafe) private static var staffResetPassword = "temp1234"
    nonisolated(unsafe) private static var staffMustChangePassword = true

    nonisolated static func reset() {
        stateLock.lock()
        defer { stateLock.unlock() }
        syncVersion = 0
        latestPayload = nil
        staffResetPassword = "temp1234"
        staffMustChangePassword = true
    }

    nonisolated override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    nonisolated override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    nonisolated override func startLoading() {
        let (statusCode, headers, bodyData) = Self.responseData(for: request)
        let url = request.url ?? URL(string: "https://dorminet.studio/api")!
        let response = HTTPURLResponse(
            url: url,
            statusCode: statusCode,
            httpVersion: "HTTP/1.1",
            headerFields: headers
        )!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: bodyData)
        client?.urlProtocolDidFinishLoading(self)
    }

    nonisolated override func stopLoading() {}

    nonisolated private static func responseData(for request: URLRequest) -> (Int, [String: String], Data) {
        let path = request.url?.path ?? ""
        let method = (request.httpMethod ?? "GET").uppercased()
        let jsonHeaders = ["Content-Type": "application/json"]

        if (path.hasSuffix("/auth/login") || path.hasSuffix("/login")), method == "POST" {
            let body = readBodyJSON(from: request)
            let email = (body?["email"] as? String ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let password = body?["password"] as? String ?? ""

            if (email == "admin" || email == "admin@dorm.test") && password == "password123" {
                let token = UITestHarness.makeTestJWT(adminID: 1, accountID: 1, role: "superadmin")
                return (200, jsonHeaders, jsonData([
                    "status": "success",
                    "token": token,
                    "admin_id": 1,
                    "account_id": 1,
                    "role": "superadmin",
                    "name": "Test Admin",
                    "email": "admin@dorm.test"
                ]))
            }
            if (email == "staff-reset" || email == "staff@dorm.test") {
                stateLock.lock()
                let expectedPassword = staffResetPassword
                let mustChange = staffMustChangePassword
                stateLock.unlock()

                if password == expectedPassword {
                    if mustChange {
                        return (200, jsonHeaders, jsonData([
                            "status": "require_password_change",
                            "require_password_change": true,
                            "admin_id": 2,
                            "name": "staff-reset",
                            "role": "dorm",
                            "email": "staff@dorm.test"
                        ]))
                    }
                    let token = UITestHarness.makeTestJWT(adminID: 2, accountID: 1, role: "dorm")
                    return (200, jsonHeaders, jsonData([
                        "status": "success",
                        "token": token,
                        "admin_id": 2,
                        "account_id": 1,
                        "role": "dorm",
                        "name": "staff-reset",
                        "email": "staff@dorm.test"
                    ]))
                }
            }
            return (401, jsonHeaders, jsonData(["error": "อีเมลหรือรหัสผ่านไม่ถูกต้อง"]))
        }

        if path.hasSuffix("/change-password") && method == "POST" {
            let body = readBodyJSON(from: request)
            let username = (body?["username"] as? String ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let oldPassword = body?["old_password"] as? String ?? ""
            let newPassword = body?["new_password"] as? String ?? ""

            if username == "staff-reset" || username == "staff@dorm.test" {
                stateLock.lock()
                let expectedOld = staffResetPassword
                let matches = (oldPassword == expectedOld && !newPassword.isEmpty)
                if matches {
                    staffResetPassword = newPassword
                    staffMustChangePassword = false
                }
                stateLock.unlock()
                if !matches {
                    return (401, jsonHeaders, jsonData(["error": "รหัสผ่านเดิมไม่ถูกต้อง"]))
                }
            }
            return (200, jsonHeaders, jsonData(["message": "เปลี่ยนรหัสผ่านสำเร็จ"]))
        }

        if path.hasSuffix("/register/request-otp") && method == "POST" {
            let body = readBodyJSON(from: request)
            let email = body?["email"] as? String ?? ""
            return (200, jsonHeaders, jsonData([
                "status": "verification_required",
                "ref_code": "UITEST",
                "email": email
            ]))
        }

        if path.hasSuffix("/register") && method == "POST" {
            let body = readBodyJSON(from: request)
            let name = body?["name"] as? String ?? "New Admin"
            let email = body?["email"] as? String ?? "new@dorm.test"
            let token = UITestHarness.makeTestJWT(adminID: 1, accountID: 1, role: "superadmin")
            return (200, jsonHeaders, jsonData([
                "status": "success",
                "token": token,
                "admin_id": 1,
                "account_id": 1,
                "role": "superadmin",
                "name": name,
                "email": email
            ]))
        }

        if path.hasSuffix("/logout") && method == "POST" {
            return (200, jsonHeaders, jsonData(["status": "success"]))
        }

        if path.hasSuffix("/sync/meta") {
            stateLock.lock()
            let version = syncVersion
            let hasSnapshot = latestPayload != nil
            stateLock.unlock()
            return (200, jsonHeaders, jsonData([
                "status": "success",
                "sync_protocol": 2,
                "has_snapshot": hasSnapshot,
                "account_id": 1,
                "version": version
            ]))
        }

        if path.hasSuffix("/sync/latest") {
            stateLock.lock()
            let version = syncVersion
            let payload = latestPayload
            stateLock.unlock()
            guard let payload,
                  let payloadObject = try? JSONSerialization.jsonObject(with: payload) else {
                return (200, jsonHeaders, jsonData(["status": "success", "has_snapshot": false]))
            }
            let checksum = SHA256.hash(data: payload).map { String(format: "%02x", $0) }.joined()
            return (200, jsonHeaders, jsonData([
                "status": "success",
                "has_snapshot": true,
                "version": version,
                "payload": payloadObject,
                "payload_base64": payload.base64EncodedString(),
                "checksum": checksum
            ]))
        }

        if path.hasSuffix("/sync/push") && method == "POST" {
            let body = readBodyJSON(from: request)
            guard let rawBase64 = body?["payload_base64"] as? String,
                  let decoded = Data(base64Encoded: rawBase64) else {
                return (400, jsonHeaders, jsonData(["error": "invalid payload"]))
            }
            let baseVersion = body?["base_version"] as? Int ?? 0
            stateLock.lock()
            let newVersion = max(syncVersion, baseVersion) + 1
            syncVersion = newVersion
            latestPayload = decoded
            stateLock.unlock()
            let checksum = SHA256.hash(data: decoded).map { String(format: "%02x", $0) }.joined()
            return (200, jsonHeaders, jsonData([
                "status": "success",
                "version": newVersion,
                "checksum": checksum
            ]))
        }

        if path.hasSuffix("/admins") && method == "GET" {
            return (200, jsonHeaders, jsonData([[
                "id": 1,
                "username": "Test Admin",
                "role": "superadmin",
                "email": "admin@dorm.test"
            ]]))
        }

        if path.hasSuffix("/logs") || path.hasSuffix("/payments") || path.hasSuffix("/maintenances")
            || path.hasSuffix("/rooms") || path.hasSuffix("/room-types") || path.hasSuffix("/users")
            || path.hasSuffix("/system/backups") {
            return (200, jsonHeaders, jsonData([]))
        }

        if path.hasSuffix("/payments/void") || path.hasSuffix("/payments/refund") || path.hasSuffix("/payments/adjust") {
            return (200, jsonHeaders, jsonData(["message": "success"]))
        }

        return (200, jsonHeaders, jsonData(["status": "success", "message": "ok"]))
    }

    nonisolated private static func readBodyJSON(from request: URLRequest) -> [String: Any]? {
        var data = request.httpBody
        if data == nil, let stream = request.httpBodyStream {
            stream.open()
            defer { stream.close() }
            var buffer = Data()
            let chunkSize = 4096
            let temp = UnsafeMutablePointer<UInt8>.allocate(capacity: chunkSize)
            defer { temp.deallocate() }
            while stream.hasBytesAvailable {
                let count = stream.read(temp, maxLength: chunkSize)
                if count > 0 {
                    buffer.append(temp, count: count)
                } else {
                    break
                }
            }
            data = buffer
        }
        guard let data,
              let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return nil
        }
        return object
    }

    nonisolated private static func jsonData(_ object: Any) -> Data {
        (try? JSONSerialization.data(withJSONObject: object)) ?? Data("{}".utf8)
    }
}
