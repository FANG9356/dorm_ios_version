import Foundation
import CryptoKit

enum LoginResult: Equatable {
    case success(name: String?)
    case requirePasswordChange(username: String, role: String, email: String)
    case failure(message: String?)
}

class APIService {
    static let shared = APIService()
    // No actor-bound cleanup; avoid the Swift 6.2 isolated-deinit runtime crash (swiftlang/swift#85663).
    nonisolated deinit {}
    
    // โดเมนที่เจาะอุโมงค์ Cloudflare ไว้ ทะลุเข้าเซิร์ฟเวอร์เราโดยตรง
    var baseURL = "https://dorminet.studio/api"

    private let session: URLSession

    var urlSession: URLSession { session }

    init(session: URLSession? = nil) {
        if let session {
            self.session = session
        } else {
            let configuration = URLSessionConfiguration.default
            configuration.timeoutIntervalForRequest = 15
            configuration.timeoutIntervalForResource = 60
            if UITestHarness.isUITesting {
                configuration.protocolClasses = [UITestMockURLProtocol.self]
            }
            self.session = URLSession(configuration: configuration)
        }
    }
    
    // เก็บอีเมลล์ที่ใช้งานอยู่ปัจจุบัน
    var currentEmail: String?
    
    // เก็บ Token สำหรับยืนยันตัวตน
    var authToken: String? {
        get { CredentialStore.shared.token }
        set {
            do { try CredentialStore.shared.setToken(newValue) }
            catch { CredentialStore.shared.errorMessage = error.localizedDescription }
        }
    }
    var userRole: String? {
        get { UserDefaults.standard.string(forKey: "userRole") }
        set {
            if let newValue = newValue {
                UserDefaults.standard.set(newValue, forKey: "userRole")
            } else {
                UserDefaults.standard.removeObject(forKey: "userRole")
            }
        }
    }

    func restoreSession(token: String, email: String? = nil, fallbackRole: String? = nil, fallbackAccountID: Int? = nil) throws {
        guard let verifiedAccountID = localSessionAccountID(token: token, fallbackAccountID: fallbackAccountID) else {
            throw CredentialError.expiredSession
        }
        try CredentialStore.shared.setToken(token)
        currentEmail = email

        if let role = jwtStringClaim("role", from: token), !role.isEmpty {
            userRole = role
        } else if let fallbackRole, !fallbackRole.isEmpty {
            userRole = fallbackRole
        } else if userRole == nil {
            userRole = "admin"
        }

        UserDefaults.standard.set(verifiedAccountID, forKey: "adminID")
    }

    var currentSessionAdminID: Int? {
        guard let token = authToken else { return nil }
        return jwtIntClaim("admin_id", from: token)
    }

    private func jwtStringClaim(_ key: String, from token: String) -> String? {
        jwtPayload(from: token)?[key] as? String
    }

    private func jwtIntClaim(_ key: String, from token: String) -> Int? {
        guard let value = jwtPayload(from: token)?[key] else { return nil }
        if let numberValue = value as? NSNumber { return Int(exactly: numberValue.doubleValue) }
        return nil
    }

    // This is an expiry/scope check for local session restoration, not signature verification.
    func localSessionAccountID(token: String, now: Date = Date(), fallbackAccountID: Int? = nil) -> Int? {
        guard let payload = jwtPayload(from: token), let expiry = payload["exp"] as? Double,
              expiry.isFinite, expiry > now.timeIntervalSince1970 else { return nil }
        if let account = jwtIntClaim("account_id", from: token), account > 0 {
            return account
        }
        let role = jwtStringClaim("role", from: token) ?? ""
        let isStaff = (role == "admin" || role == "services" || role == "dorm")
        if isStaff {
            if let fallbackAccountID, fallbackAccountID > 0 {
                return fallbackAccountID
            }
            let persisted = UserDefaults.standard.integer(forKey: "adminID")
            if persisted > 0 && persisted != jwtIntClaim("admin_id", from: token) {
                return persisted
            }
            return nil
        }
        guard let account = jwtIntClaim("admin_id", from: token), account > 0 else { return nil }
        return account
    }

    func resolveServerAccountID() async -> Int? {
        guard let token = authToken, !token.isEmpty else { return nil }
        do {
            let data = try await fetchSyncMetadata()
            if let json = try JSONSerialization.jsonObject(with: data) as? [String: Any],
               let accountID = json["account_id"] as? Int, accountID > 0 {
                return accountID
            }
        } catch {
            print("Failed to resolve server account ID: \(error)")
        }
        return nil
    }

    private func jwtPayload(from token: String) -> [String: Any]? {
        let parts = token.split(separator: ".")
        guard parts.count == 3 else { return nil }

        var payload = String(parts[1])
            .replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")

        let padding = payload.count % 4
        if padding != 0 {
            payload += String(repeating: "=", count: 4 - padding)
        }

        guard let data = Data(base64Encoded: payload),
              let object = try? JSONSerialization.jsonObject(with: data),
              let dictionary = object as? [String: Any] else {
            return nil
        }
        return dictionary
    }
    
    func login(email: String, password: String) async throws -> (Bool, String?) {
        switch try await loginWithResult(email: email, password: password) {
        case .success(let name):
            return (true, name)
        case .requirePasswordChange, .failure:
            return (false, nil)
        }
    }

    func loginWithResult(email: String, password: String) async throws -> LoginResult {
        guard let url = URL(string: "\(baseURL)/auth/login") else {
            return .failure(message: "Invalid URL")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try JSONEncoder().encode(["email": email, "password": password])

        let (data, httpResponse) = try await performDataRequest(request)
        guard httpResponse.statusCode == 200 else {
            return .failure(message: Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode))
        }

        guard let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return .failure(message: Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode))
        }

        let requiresPasswordChange = (json["require_password_change"] as? Bool == true)
            || (json["status"] as? String == "require_password_change")
        if requiresPasswordChange {
            let username = (json["name"] as? String) ?? (json["username"] as? String) ?? email
            let role = (json["role"] as? String) ?? "admin"
            let resolvedEmail = (json["email"] as? String) ?? email
            return .requirePasswordChange(username: username, role: role, email: resolvedEmail)
        }

        if json["status"] as? String == "success" || json["token"] != nil {
            self.currentEmail = email
            if let role = json["role"] as? String {
                self.userRole = role
            } else {
                self.userRole = "admin"
            }

            var resolvedAccountID: Int? = nil
            if let accountId = json["account_id"] as? Int, accountId > 0 {
                resolvedAccountID = accountId
            } else if self.userRole == "superadmin", let adminId = json["admin_id"] as? Int, adminId > 0 {
                resolvedAccountID = adminId
            }
            if let resolvedAccountID {
                UserDefaults.standard.set(resolvedAccountID, forKey: "adminID")
            }

            if let token = json["token"] as? String {
                try CredentialStore.shared.setToken(token)
                if let id = self.localSessionAccountID(token: token, fallbackAccountID: resolvedAccountID) {
                    UserDefaults.standard.set(id, forKey: "adminID")
                }
            }
            let name = json["name"] as? String ?? json["username"] as? String
            return .success(name: name)
        }

        return .failure(message: Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode))
    }

    func changePassword(username: String, oldPassword: String, newUsername: String?, newPassword: String) async throws -> String {
        guard let url = URL(string: "\(baseURL)/change-password") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        var body: [String: String] = [
            "username": username,
            "old_password": oldPassword,
            "new_password": newPassword
        ]
        if let newUsername = newUsername?.trimmingCharacters(in: .whitespacesAndNewlines), !newUsername.isEmpty {
            body["new_username"] = newUsername
        }
        request.httpBody = try JSONEncoder().encode(body)

        let (data, httpResponse) = try await performDataRequest(request)
        guard (200..<300).contains(httpResponse.statusCode) else {
            let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "DormiNet.Auth", code: httpResponse.statusCode,
                          userInfo: [NSLocalizedDescriptionKey: message])
        }
        if let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let message = json["message"] as? String, !message.isEmpty {
            return message
        }
        return "เปลี่ยนรหัสผ่านสำเร็จ"
    }

    func requestSignupOTP(name: String, email: String, password: String) async throws -> (success: Bool, refCode: String?, errorMessage: String?) {
        guard let url = URL(string: "\(baseURL)/auth/register/request-otp") else {
            return (false, nil, "Invalid URL")
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try JSONEncoder().encode([
            "name": name,
            "email": email,
            "password": password
        ])

        let (data, httpResponse) = try await performDataRequest(request)
        if (200..<300).contains(httpResponse.statusCode),
           let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           (json["status"] as? String == "verification_required" || json["ref_code"] != nil) {
            return (true, json["ref_code"] as? String, nil)
        }
        return (false, nil, Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode))
    }

    func register(name: String, email: String, password: String, role: String? = nil, otp: String? = nil) async throws -> (Bool, String?, String?) {
        guard let url = URL(string: "\(baseURL)/auth/register") else { return (false, nil, "Invalid URL") }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        var body = ["name": name, "email": email, "password": password]
        if let role = role, !role.isEmpty {
            body["role"] = role
        }
        if let otp = otp?.trimmingCharacters(in: .whitespacesAndNewlines), !otp.isEmpty {
            body["otp"] = otp
        }
        request.httpBody = try JSONEncoder().encode(body)

        let (data, httpResponse) = try await performDataRequest(request)

        var errorMessage: String? = nil

        if let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] {
            if let status = json["status"] as? String, status == "success" {
                self.currentEmail = email
                if let role = json["role"] as? String {
                    self.userRole = role
                }
                var resolvedAccountID: Int? = nil
                if let accountId = json["account_id"] as? Int, accountId > 0 {
                    resolvedAccountID = accountId
                } else if self.userRole == "superadmin", let adminId = json["admin_id"] as? Int, adminId > 0 {
                    resolvedAccountID = adminId
                }
                if let resolvedAccountID {
                    UserDefaults.standard.set(resolvedAccountID, forKey: "adminID")
                }
                if let token = json["token"] as? String {
                    try CredentialStore.shared.setToken(token)
                    if let id = self.localSessionAccountID(token: token, fallbackAccountID: resolvedAccountID) {
                        UserDefaults.standard.set(id, forKey: "adminID")
                    }
                }
                let returnedName = json["name"] as? String
                return (true, returnedName, nil)
            } else if let msg = json["message"] as? String, !msg.isEmpty {
                errorMessage = msg
            } else if let err = json["error"] as? String, !err.isEmpty {
                errorMessage = err
            }
        } else {
            let extracted = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            if !extracted.isEmpty {
                errorMessage = extracted
            }
        }

        if httpResponse.statusCode != 200 {
            return (false, nil, errorMessage ?? Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode))
        }

        return (false, nil, errorMessage ?? "Registration failed")
    }

    func fetchRooms() async throws -> Data {
        return try await performGetRequest(path: "/rooms")
    }
    
    // เพิ่มฟังก์ชัน push/pull ข้อมูลอื่นๆ ได้ที่นี่
    
    // MARK: - Admin Management APIs
    
    func fetchAdmins() async throws -> [Admin] {
        guard let url = URL(string: "\(baseURL)/admins") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        let (data, httpResponse) = try await performDataRequest(request)
        
        if httpResponse.statusCode != 200 {
            let errorMsg = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: "Server Error: \(errorMsg)"])
        }
        
        do {
            let admins = try JSONDecoder().decode([Admin].self, from: data)
            return admins
        } catch {
            let jsonString = String(data: data, encoding: .utf8) ?? ""
            print("Decode Error: \(error)\nRaw JSON: \(jsonString)")
            throw error
        }
    }

    func createStaff(username: String, recoveryEmail: String, temporaryPassword: String, role: String = "admin") async throws {
        guard let url = URL(string: "\(baseURL)/admins") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        request.httpBody = try JSONEncoder().encode([
            "username": username,
            "email": recoveryEmail,
            "password": temporaryPassword,
            "role": role
        ])
        let (data, httpResponse) = try await performDataRequest(request)
        guard (200..<300).contains(httpResponse.statusCode) else {
            let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "DormiNet.Admin", code: httpResponse.statusCode,
                          userInfo: [NSLocalizedDescriptionKey: message])
        }
    }
    
    // MARK: - Dashboard APIs
    
    func fetchDashboardStats() async throws -> Data {
        return try await performGetRequest(path: "/dashboard-stats")
    }
    
    func fetchUsersData() async throws -> Data {
        return try await performGetRequest(path: "/users")
    }
    
    func fetchPaymentsData() async throws -> Data {
        return try await performGetRequest(path: "/payments")
    }
    
    func fetchLogsData() async throws -> Data {
        return try await performGetRequest(path: "/logs")
    }
    
    func fetchRoomTypesData() async throws -> Data {
        return try await performGetRequest(path: "/room-types")
    }
    
    func fetchMaintenancesData() async throws -> Data {
        return try await performGetRequest(path: "/maintenances")
    }

    func fetchTenantMedia(storedPath: String) async throws -> Data {
        let fileName = URL(fileURLWithPath: storedPath).lastPathComponent
        guard !fileName.isEmpty,
              let apiURL = URL(string: baseURL) else { throw URLError(.badURL) }
        let url = apiURL.appendingPathComponent("media").appendingPathComponent(fileName)
        var request = URLRequest(url: url)
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        let (data, httpResponse) = try await performDataRequest(request)
        guard (200..<300).contains(httpResponse.statusCode),
              data.count <= 15 * 1_024 * 1_024 else {
            throw URLError(.badServerResponse)
        }
		guard let expectedDigest = httpResponse.value(forHTTPHeaderField: "X-Content-SHA256")?.lowercased(),
		      expectedDigest.count == 64 else {
			throw URLError(.cannotDecodeRawData)
		}
		let actualDigest = SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined()
		guard actualDigest == expectedDigest else {
			throw URLError(.cannotDecodeRawData)
		}
        return data
    }

    func registerDeviceToken(token: String) async throws {
        let payload = ["device_token": token]
        let jsonData = try JSONEncoder().encode(payload)
        
        guard let url = URL(string: baseURL + "/device-token") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.httpBody = jsonData
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let authToken = authToken {
            request.setValue("Bearer \(authToken)", forHTTPHeaderField: "Authorization")
        }
        
        let (_, httpResponse) = try await performDataRequest(request)
        guard (200..<300).contains(httpResponse.statusCode) else {
            throw URLError(.badServerResponse)
        }
    }

    func fetchLatestSyncSnapshot() async throws -> Data {
        return try await performGetRequest(path: "/sync/latest")
    }

    func fetchSyncMetadata() async throws -> Data {
        return try await performGetRequest(path: "/sync/meta")
    }

    func pushSyncSnapshot(payload: Data, deviceID: String, baseVersion: Int) async throws -> Data {
        guard let url = URL(string: "\(baseURL)/sync/push") else { throw URLError(.badURL) }
        guard let payloadObject = try JSONSerialization.jsonObject(with: payload) as? [String: Any] else {
            throw URLError(.cannotParseResponse)
        }

        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        request.httpBody = try JSONSerialization.data(withJSONObject: [
            "payload": payloadObject,
            "payload_base64": payload.base64EncodedString(),
            "base_version": baseVersion,
            "device_id": deviceID,
            "client_updated_at": ISO8601DateFormatter().string(from: Date())
        ])

        let (data, httpResponse) = try await performDataRequest(request)
        if httpResponse.statusCode == 409 { throw SyncError.conflict }
        if httpResponse.statusCode == 428 { throw SyncError.updateRequired }
        if httpResponse.statusCode != 200 {
            let errorMsg = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: errorMsg])
        }
        return data
    }

    func sendLineInvoice(paymentID: UUID) async throws -> String {
        guard let url = URL(string: "\(baseURL)/line/invoices/send") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        request.httpBody = try JSONEncoder().encode(["payment_id": paymentID.uuidString])
        let (data, httpResponse) = try await performDataRequest(request)
        let body = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        if (200..<300).contains(httpResponse.statusCode) {
            return body?["message"] as? String ?? "ส่งบิลไปยัง LINE แล้ว"
        }
        let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
        throw NSError(domain: "DormiNet.LINE", code: httpResponse.statusCode,
                      userInfo: [NSLocalizedDescriptionKey: message])
    }
    
    // MARK: - Financial Ledger
    
    func voidPayment(serverId: Int?, externalId: UUID? = nil, reason: String) async throws -> String {
        guard let url = URL(string: "\(baseURL)/payments/void") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        var payload: [String: Any] = ["reason": reason]
        if let serverId, serverId > 0 {
            payload["payment_id"] = serverId
        }
        if let externalId {
            payload["external_id"] = externalId.uuidString
        }
        guard payload["payment_id"] != nil || payload["external_id"] != nil else {
            throw NSError(domain: "DormiNet.Finance", code: 400,
                          userInfo: [NSLocalizedDescriptionKey: String(localized: "ไม่พบรหัสบิลสำหรับทำรายการ")])
        }
        request.httpBody = try JSONSerialization.data(withJSONObject: payload)
        
        let (data, httpResponse) = try await performDataRequest(request)
        let body = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        if (200..<300).contains(httpResponse.statusCode) {
            return body?["message"] as? String ?? "Void successful"
        }
        let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
        throw NSError(domain: "DormiNet.Finance", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: message])
    }
    
    func refundPayment(serverId: Int?, externalId: UUID? = nil, reason: String) async throws -> String {
        guard let url = URL(string: "\(baseURL)/payments/refund") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        var payload: [String: Any] = ["reason": reason]
        if let serverId, serverId > 0 {
            payload["payment_id"] = serverId
        }
        if let externalId {
            payload["external_id"] = externalId.uuidString
        }
        guard payload["payment_id"] != nil || payload["external_id"] != nil else {
            throw NSError(domain: "DormiNet.Finance", code: 400,
                          userInfo: [NSLocalizedDescriptionKey: String(localized: "ไม่พบรหัสบิลสำหรับทำรายการ")])
        }
        request.httpBody = try JSONSerialization.data(withJSONObject: payload)
        
        let (data, httpResponse) = try await performDataRequest(request)
        let body = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        if (200..<300).contains(httpResponse.statusCode) {
            return body?["message"] as? String ?? "Refund successful"
        }
        let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
        throw NSError(domain: "DormiNet.Finance", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: message])
    }
    
    func adjustPayment(serverId: Int?, externalId: UUID? = nil, newAmount: Double, reason: String) async throws -> String {
        guard let url = URL(string: "\(baseURL)/payments/adjust") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        var payload: [String: Any] = ["new_amount": newAmount, "reason": reason]
        if let serverId, serverId > 0 {
            payload["payment_id"] = serverId
        }
        if let externalId {
            payload["external_id"] = externalId.uuidString
        }
        guard payload["payment_id"] != nil || payload["external_id"] != nil else {
            throw NSError(domain: "DormiNet.Finance", code: 400,
                          userInfo: [NSLocalizedDescriptionKey: String(localized: "ไม่พบรหัสบิลสำหรับทำรายการ")])
        }
        request.httpBody = try JSONSerialization.data(withJSONObject: payload)
        
        let (data, httpResponse) = try await performDataRequest(request)
        let body = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        if (200..<300).contains(httpResponse.statusCode) {
            return body?["message"] as? String ?? "Adjust successful"
        }
        let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
        throw NSError(domain: "DormiNet.Finance", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: message])
    }

    // MARK: - Backup & Restore APIs

    func createServerBackup() async throws {
        _ = try await performEmptyResponseRequest(path: "/system/backup/zip", method: "GET")
    }

    func fetchServerBackups() async throws -> [ServerBackupItem] {
        let data = try await performGetRequest(path: "/system/backups")
        return try JSONDecoder().decode([ServerBackupItem].self, from: data)
    }

    func deleteServerBackup(name: String) async throws {
        let encodedName = name.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? name
        _ = try await performEmptyResponseRequest(path: "/system/backups?name=\(encodedName)", method: "DELETE")
    }

    func deleteAllServerBackups() async throws {
        _ = try await performEmptyResponseRequest(path: "/system/backups/all", method: "DELETE")
    }

    func restoreServerBackup(name: String) async throws {
        let encodedName = name.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? name
        _ = try await performEmptyResponseRequest(path: "/system/backups/restore?name=\(encodedName)", method: "POST")
    }

    func logout(token overrideToken: String? = nil) async {
        let tokenToRevoke = overrideToken ?? authToken
        guard let tokenToRevoke, !tokenToRevoke.isEmpty,
              let url = URL(string: "\(baseURL)/logout") else { return }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("Bearer \(tokenToRevoke)", forHTTPHeaderField: "Authorization")
        _ = try? await session.data(for: request)
    }

    func downloadServerBackup(name: String) async throws -> URL {
        let safeName = URL(fileURLWithPath: name).lastPathComponent
            .trimmingCharacters(in: .whitespacesAndNewlines)
        guard !safeName.isEmpty, safeName != ".", safeName != "..", !safeName.contains("/") else {
            throw CocoaError(.fileWriteInvalidFileName)
        }
        let encodedName = safeName.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? safeName
        let data = try await performGetRequest(path: "/system/backups/download?name=\(encodedName)")
        let fileURL = FileManager.default.temporaryDirectory.appendingPathComponent(safeName).standardizedFileURL
        guard fileURL.deletingLastPathComponent().standardizedFileURL == FileManager.default.temporaryDirectory.standardizedFileURL else {
            throw CocoaError(.fileWriteInvalidFileName)
        }
        try data.write(to: fileURL, options: [.atomic, .completeFileProtection])
        return fileURL
    }

    func restoreServerFromZip(fileURL: URL) async throws {
        guard let url = URL(string: "\(baseURL)/system/restore/zip") else { throw URLError(.badURL) }
        let boundary = "Boundary-\(UUID().uuidString)"
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("multipart/form-data; boundary=\(boundary)", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }

        let fileData = try Data(contentsOf: fileURL)
        var body = Data()
        body.appendString("--\(boundary)\r\n")
        body.appendString("Content-Disposition: form-data; name=\"backup_file\"; filename=\"\(fileURL.lastPathComponent)\"\r\n")
        body.appendString("Content-Type: application/zip\r\n\r\n")
        body.append(fileData)
        body.appendString("\r\n--\(boundary)--\r\n")
        request.httpBody = body

        let (data, httpResponse) = try await performDataRequest(request)
        guard (200..<300).contains(httpResponse.statusCode) else {
            let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: message])
        }
    }

    func resetServerSystem() async throws {
        _ = try await performEmptyResponseRequest(path: "/system/reset", method: "POST")
    }
    
    private func performDataRequest(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let (data, response) = try await session.data(for: request)
        guard let httpResponse = response as? HTTPURLResponse else {
            throw URLError(.badServerResponse)
        }
        handleUnauthorizedIfNeeded(statusCode: httpResponse.statusCode, url: request.url)
        return (data, httpResponse)
    }

    private func handleUnauthorizedIfNeeded(statusCode: Int, url: URL?) {
        guard statusCode == 401 else { return }
        let path = url?.path.lowercased() ?? ""
        let excludedSuffixes = [
            "/auth/login", "/login", "/login/qr",
            "/auth/register", "/auth/register/request-otp",
            "/register", "/register/request-otp",
            "/forgot-password", "/reset-password", "/change-password"
        ]
        if excludedSuffixes.contains(where: { path.hasSuffix($0) }) {
            return
        }
        guard authToken != nil || UserDefaults.standard.bool(forKey: "isLoggedIn") else {
            return
        }
        let rejectedToken = authToken
        authToken = nil
        currentEmail = nil
        userRole = nil
        UserDefaults.standard.removeObject(forKey: "adminID")
        UserDefaults.standard.set(false, forKey: "isLoggedIn")
        if !UITestHarness.isUITesting {
            CredentialStore.shared.invalidateSavedAccountToken(matching: rejectedToken)
            CredentialStore.shared.errorMessage = CredentialError.expiredSession.localizedDescription
        }
    }

    private func performGetRequest(path: String) async throws -> Data {
        guard let url = URL(string: "\(baseURL)\(path)") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        let (data, httpResponse) = try await performDataRequest(request)
        
        if httpResponse.statusCode != 200 {
            let errorMsg = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: errorMsg])
        }
        
        return data
    }

    private func performEmptyResponseRequest(path: String, method: String) async throws -> Data {
        guard let url = URL(string: "\(baseURL)\(path)") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = method
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        let (data, httpResponse) = try await performDataRequest(request)
        guard (200..<300).contains(httpResponse.statusCode) else {
            let message = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: message])
        }
        return data
    }

    static func extractErrorMessage(from data: Data, statusCode: Int) -> String {
        if let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] {
            if let error = json["error"] as? String, !error.isEmpty { return error }
            if let message = json["message"] as? String, !message.isEmpty { return message }
        }
        if let str = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines), !str.isEmpty {
            if str.hasPrefix("<") {
                return "เกิดข้อผิดพลาดในการเชื่อมต่อ (HTTP \(statusCode))"
            }
            return str
        }
        return HTTPURLResponse.localizedString(forStatusCode: statusCode)
    }
    
    func deleteAdmin(id: Int) async throws -> Bool {
        guard let url = URL(string: "\(baseURL)/admins/\(id)") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "DELETE"
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        let (_, httpResponse) = try await performDataRequest(request)
        if httpResponse.statusCode == 200 {
            return true
        }
        return false
    }
    
    func updateAdmin(id: Int, username: String, email: String, backupEmail: String = "", role: String? = nil, promptPayID: String = "", paymentType: String = "promptpay", bankAccount: String = "", accountName: String = "", oldPassword: String? = nil, newPassword: String?) async throws -> Bool {
        guard let url = URL(string: "\(baseURL)/admins/\(id)") else { throw URLError(.badURL) }
        var request = URLRequest(url: url)
        request.httpMethod = "PUT"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if let token = authToken {
            request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        
        var body: [String: Any] = [
            "username": username,
            "email": email,
            "backup_email": backupEmail,
            "promptpay_id": promptPayID,
            "payment_type": paymentType,
            "bank_account": bankAccount,
            "account_name": accountName
        ]
        if let role = role, !role.isEmpty {
            body["role"] = role
        }
        if let newPassword = newPassword, !newPassword.isEmpty {
            body["new_password"] = newPassword
            if let oldPassword = oldPassword, !oldPassword.isEmpty {
                body["old_password"] = oldPassword
            }
        }
        
        request.httpBody = try JSONSerialization.data(withJSONObject: body)
        let (data, httpResponse) = try await performDataRequest(request)
        
        if httpResponse.statusCode == 200 {
            return true
        } else {
            let errorMsg = Self.extractErrorMessage(from: data, statusCode: httpResponse.statusCode)
            throw NSError(domain: "", code: httpResponse.statusCode, userInfo: [NSLocalizedDescriptionKey: errorMsg])
        }
    }
    
    func getLocalProfileImageURL(adminID: Int) -> URL? {
        let fileManager = FileManager.default
        if let docsDir = fileManager.urls(for: .documentDirectory, in: .userDomainMask).first {
            let fileURL = docsDir.appendingPathComponent("profile_\(adminID).jpg")
            if fileManager.fileExists(atPath: fileURL.path) {
                return fileURL
            }
        }
        return nil
    }

    func saveProfileImageLocally(adminID: Int, imageData: Data) async throws -> Bool {
        let fileManager = FileManager.default
        guard let docsDir = fileManager.urls(for: .documentDirectory, in: .userDomainMask).first else {
            return false
        }
        
        let fileURL = docsDir.appendingPathComponent("profile_\(adminID).jpg")
        do {
            try imageData.write(to: fileURL)
            // Also upload to backend when authenticated so profile photo syncs across devices
            if let token = authToken, !token.isEmpty,
               let url = URL(string: "\(baseURL)/admins/profile-image?id=\(adminID)") {
                let boundary = "Boundary-\(UUID().uuidString)"
                var request = URLRequest(url: url)
                request.httpMethod = "POST"
                request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
                request.setValue("multipart/form-data; boundary=\(boundary)", forHTTPHeaderField: "Content-Type")

                var body = Data()
                body.append("--\(boundary)\r\n".data(using: .utf8)!)
                body.append("Content-Disposition: form-data; name=\"profile_image\"; filename=\"profile_\(adminID).jpg\"\r\n".data(using: .utf8)!)
                body.append("Content-Type: image/jpeg\r\n\r\n".data(using: .utf8)!)
                body.append(imageData)
                body.append("\r\n--\(boundary)--\r\n".data(using: .utf8)!)
                request.httpBody = body

                if let (_, response) = try? await performDataRequest(request),
                   !(200...299).contains(response.statusCode) {
                    print("Remote profile image upload returned status \(response.statusCode)")
                }
            }
            // Update token to refresh image across the app
            DispatchQueue.main.async {
                UserDefaults.standard.set(Date().timeIntervalSince1970, forKey: "profileImageUpdateToken")
            }
            return true
        } catch {
            print("Local save failed: \(error)")
            throw error
        }
    }

    // MARK: - 1-on-1 Resident Messaging
    func fetchMessageThreads() async throws -> (threads: [ResidentMessageThread], unreadTotal: Int) {
        let data = try await performGetRequest(path: "/messages")
        let decoded = try JSONDecoder().decode(ResidentThreadsResponse.self, from: data)
        return (decoded.threads, decoded.unreadTotal)
    }

    func fetchMessages(lineUserID: String) async throws -> [ResidentMessageItem] {
        let encoded = lineUserID.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? lineUserID
        let data = try await performGetRequest(path: "/messages?line_user_id=\(encoded)")
        let decoded = try JSONDecoder().decode(ResidentMessagesResponse.self, from: data)
        return decoded.messages
    }

    func sendMessageReply(lineUserID: String, message: String) async throws -> ResidentMessageItem {
        guard let token = authToken, !token.isEmpty else {
            throw NSError(domain: "APIError", code: 401, userInfo: [NSLocalizedDescriptionKey: "No auth token"])
        }
        guard let url = URL(string: "\(baseURL)/messages/reply") else {
            throw NSError(domain: "APIError", code: 400, userInfo: [NSLocalizedDescriptionKey: "Invalid URL"])
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try JSONSerialization.data(withJSONObject: [
            "line_user_id": lineUserID,
            "message": message
        ])
        let (data, response) = try await performDataRequest(request)
        if response.statusCode != 200 {
            handleUnauthorizedIfNeeded(statusCode: response.statusCode, url: url)
            if response.statusCode == 401 {
                throw NSError(domain: "APIError", code: 401, userInfo: [NSLocalizedDescriptionKey: "Session expired"])
            }
            let messageText = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String
                ?? "Server error (\(response.statusCode))"
            throw NSError(domain: "APIError", code: response.statusCode, userInfo: [NSLocalizedDescriptionKey: messageText])
        }
        let decoded = try JSONDecoder().decode(ResidentReplyResponse.self, from: data)
        return decoded.message
    }

    func markMessagesRead(lineUserID: String) async {
        guard let token = authToken, !token.isEmpty,
              let url = URL(string: "\(baseURL)/messages/read") else { return }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try? JSONSerialization.data(withJSONObject: ["line_user_id": lineUserID])
        _ = try? await performDataRequest(request)
    }

    func clearMessages(lineUserID: String) async throws {
        guard let token = authToken, !token.isEmpty else {
            throw NSError(domain: "APIError", code: 401, userInfo: [NSLocalizedDescriptionKey: "No auth token"])
        }
        guard let url = URL(string: "\(baseURL)/messages/clear") else {
            throw NSError(domain: "APIError", code: 400, userInfo: [NSLocalizedDescriptionKey: "Invalid URL"])
        }
        var request = URLRequest(url: url)
        request.httpMethod = "POST"
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try JSONSerialization.data(withJSONObject: ["line_user_id": lineUserID])
        let (data, response) = try await performDataRequest(request)
        if response.statusCode != 200 {
            handleUnauthorizedIfNeeded(statusCode: response.statusCode, url: url)
            let messageText = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String
                ?? "Server error (\(response.statusCode))"
            throw NSError(domain: "APIError", code: response.statusCode, userInfo: [NSLocalizedDescriptionKey: messageText])
        }
    }
}

// MARK: - Models
struct ResidentMessageThread: Identifiable, Codable, Equatable {
    let lineUserID: String
    let userID: Int
    let roomNumber: String
    let residentName: String
    let lastMessage: String
    let lastSenderRole: String
    let lastMessageAt: String
    let unreadCount: Int

    var id: String { lineUserID }

    enum CodingKeys: String, CodingKey {
        case lineUserID = "line_user_id"
        case userID = "user_id"
        case roomNumber = "room_number"
        case residentName = "resident_name"
        case lastMessage = "last_message"
        case lastSenderRole = "last_sender_role"
        case lastMessageAt = "last_message_at"
        case unreadCount = "unread_count"
    }
}

struct ResidentMessageItem: Identifiable, Codable, Equatable {
    let id: Int
    let userID: Int
    let roomNumber: String
    let lineUserID: String
    let senderRole: String
    let senderName: String
    let message: String
    let isRead: Bool
    let createdAt: String

    enum CodingKeys: String, CodingKey {
        case id
        case userID = "user_id"
        case roomNumber = "room_number"
        case lineUserID = "line_user_id"
        case senderRole = "sender_role"
        case senderName = "sender_name"
        case message
        case isRead = "is_read"
        case createdAt = "created_at"
    }
}

private struct ResidentThreadsResponse: Codable {
    let threads: [ResidentMessageThread]
    let unreadTotal: Int

    enum CodingKeys: String, CodingKey {
        case threads
        case unreadTotal = "unread_total"
    }
}

private struct ResidentMessagesResponse: Codable {
    let messages: [ResidentMessageItem]
}

private struct ResidentReplyResponse: Codable {
    let status: String
    let message: ResidentMessageItem
}
struct ServerBackupItem: Identifiable, Codable {
    let name: String
    let type: String
    let size: Int64
    let createdAt: String

    var id: String { name }

    enum CodingKeys: String, CodingKey {
        case name
        case type
        case size
        case createdAt = "created_at"
    }
}

struct Admin: Identifiable, Codable {
    let id: Int
    let username: String
    let role: String
    let email: String
    let profile_image: String?
    let backup_email: String?
    let promptpay_id: String?
    let payment_type: String?
    let bank_account: String?
    let account_name: String?
    let dorm_code: String?
    
    init(id: Int, username: String, role: String, email: String, profile_image: String? = nil, backup_email: String? = nil, promptpay_id: String? = nil, payment_type: String? = "promptpay", bank_account: String? = nil, account_name: String? = nil, dorm_code: String? = nil) {
        self.id = id
        self.username = username
        self.role = role
        self.email = email
        self.profile_image = profile_image
        self.backup_email = backup_email
        self.promptpay_id = promptpay_id
        self.payment_type = payment_type
        self.bank_account = bank_account
        self.account_name = account_name
        self.dorm_code = dorm_code
    }
}

private extension Data {
    mutating func appendString(_ string: String) {
        if let data = string.data(using: .utf8) {
            append(data)
        }
    }
}
