import XCTest
import SwiftData
import CryptoKit
@testable import DormiNetX

@MainActor
final class RemediationTests: XCTestCase {
    private func withDefaults(_ body: (UserDefaults, URL) async throws -> Void) async throws {
        let suiteName = "RemediationTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(suiteName, isDirectory: true)
        defaults.set(1, forKey: "adminID")
        defer {
            defaults.removePersistentDomain(forName: suiteName)
            try? FileManager.default.removeItem(at: directory)
        }
        try await body(defaults, directory)
    }

    private func makeMockedAPI(
        handler: @escaping @Sendable (URLRequest) throws -> (HTTPURLResponse, Data)
    ) -> APIService {
        let token = UUID().uuidString.lowercased()
        RemediationMockURLProtocol.register(token: token, handler: handler)
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [RemediationMockURLProtocol.self]
        let session = URLSession(configuration: config)
        let api = APIService(session: session)
        api.baseURL = "https://\(token).mock.invalid/api"
        return api
    }

    // MARK: - IOS-CRIT-01
    func testGuestContainersAreIsolatedPerCall() throws {
        let first = try AccountScopedStore.makeGuestContainer()
        let room = Room(roomNumber: "101", roomType: "Standard")
        first.mainContext.insert(room)
        try first.mainContext.save()
        XCTAssertEqual(try first.mainContext.fetchCount(FetchDescriptor<Room>()), 1)

        let second = try AccountScopedStore.makeGuestContainer()
        XCTAssertEqual(try second.mainContext.fetchCount(FetchDescriptor<Room>()), 0)
    }

    // MARK: - IOS-CRIT-03
    func testInvoiceGeneratorBuildsPendingInvoicesWithAccurateDepositAndRent() throws {
        let roomType = RoomType(name: "Standard", price: 3500)

        let bookedUser = DormUser(firstName: "A", lastName: "B")
        bookedUser.roomNumber = "101"
        bookedUser.status = "จอง"
        bookedUser.moveInDate = "2026-10-15"
        bookedUser.deposit = 2000

        let bookingInvoice = InvoiceGenerator.buildPayment(for: bookedUser, month: "2026-10", roomType: roomType)
        XCTAssertEqual(bookingInvoice.paymentStatus, "pending")
        XCTAssertEqual(bookingInvoice.paidAmount, 0)
        XCTAssertEqual(bookingInvoice.paymentDate, "")
        XCTAssertEqual(bookingInvoice.rentFee, 0)
        XCTAssertEqual(bookingInvoice.depositFee, 2000)
        XCTAssertEqual(bookingInvoice.amount, 2000)
        XCTAssertEqual(bookingInvoice.paymentPlan, "booking")
        XCTAssertEqual(bookingInvoice.dueDate, BillingCycle.dueDateKey(month: "2026-10", moveInDate: "2026-10-15"))

        let moveInUser = DormUser(firstName: "C", lastName: "D")
        moveInUser.roomNumber = "102"
        moveInUser.status = "กำลังพักอาศัย"
        moveInUser.moveInDate = "2026-10-15"
        moveInUser.deposit = 5000

        let moveInInvoice = InvoiceGenerator.buildPayment(for: moveInUser, month: "2026-10", roomType: roomType)
        XCTAssertEqual(moveInInvoice.paymentStatus, "pending")
        XCTAssertEqual(moveInInvoice.paidAmount, 0)
        XCTAssertEqual(moveInInvoice.paymentDate, "")
        XCTAssertEqual(moveInInvoice.rentFee, 3500)
        XCTAssertEqual(moveInInvoice.depositFee, 5000)
        XCTAssertEqual(moveInInvoice.amount, 8500)
        XCTAssertEqual(moveInInvoice.paymentPlan, "monthly")
        XCTAssertEqual(moveInInvoice.dueDate, BillingCycle.dueDateKey(month: "2026-10", moveInDate: "2026-10-15"))

        let nextMonthInvoice = InvoiceGenerator.buildPayment(for: moveInUser, month: "2026-11", roomType: roomType)
        XCTAssertEqual(nextMonthInvoice.paymentStatus, "pending")
        XCTAssertEqual(nextMonthInvoice.paidAmount, 0)
        XCTAssertEqual(nextMonthInvoice.rentFee, 3500)
        XCTAssertEqual(nextMonthInvoice.depositFee, 0)
        XCTAssertEqual(nextMonthInvoice.amount, 3500)
        XCTAssertEqual(nextMonthInvoice.dueDate, BillingCycle.dueDateKey(month: "2026-11", moveInDate: "2026-10-15"))

        let guestContainer = try AccountScopedStore.makeGuestContainer()
        let flatFeeType = RoomType(name: "Flat", price: 3000)
        guestContainer.mainContext.insert(flatFeeType)
        flatFeeType.waterFee = 150
        flatFeeType.electricFee = 500
        flatFeeType.commonFee = 200
        let flatInvoice = InvoiceGenerator.buildPayment(for: moveInUser, month: "2026-11", roomType: flatFeeType)
        XCTAssertEqual(flatInvoice.rentFee, 3000)
        XCTAssertEqual(flatInvoice.waterFee, 150)
        XCTAssertEqual(flatInvoice.electricFee, 500)
        XCTAssertEqual(flatInvoice.commonFee, 200)
        XCTAssertEqual(flatInvoice.amount, 3850)
    }

    // MARK: - IOS-CRIT-04
    func testLoginWithResultAndChangePasswordHandleStaffForcePasswordChange() async throws {
        let captured = LockedBox<[URLRequest]>([])
        let api = makeMockedAPI { request in
            captured.withValue { $0.append(request) }
            let path = request.url?.path ?? ""
            if path.hasSuffix("/auth/login") {
                let data = try JSONSerialization.data(withJSONObject: [
                    "status": "require_password_change",
                    "require_password_change": true,
                    "admin_id": 14,
                    "name": "staff-01",
                    "role": "admin",
                    "email": "staff01@dorm.test"
                ])
                let resp = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!
                return (resp, data)
            }
            if path.hasSuffix("/change-password") {
                let data = try JSONSerialization.data(withJSONObject: ["message": "Password changed"])
                let resp = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!
                return (resp, data)
            }
            let resp = HTTPURLResponse(url: request.url!, statusCode: 404, httpVersion: nil, headerFields: nil)!
            return (resp, Data())
        }

        let loginResult = try await api.loginWithResult(email: "staff-01", password: "admin")
        XCTAssertEqual(
            loginResult,
            .requirePasswordChange(username: "staff-01", role: "admin", email: "staff01@dorm.test")
        )

        let message = try await api.changePassword(
            username: "staff-01",
            oldPassword: "admin",
            newUsername: "staff-renamed",
            newPassword: "NewPassword9!"
        )
        XCTAssertEqual(message, "Password changed")
        let capturedRequests = captured.snapshot()
        XCTAssertEqual(capturedRequests.count, 2)

        let changeReq = capturedRequests[1]
        XCTAssertEqual(changeReq.url?.path, "/api/change-password")
        XCTAssertEqual(changeReq.httpMethod, "POST")
        let body = try JSONDecoder().decode([String: String].self, from: XCTUnwrap(RemediationMockURLProtocol.bodyData(from: changeReq)))
        XCTAssertEqual(body["username"], "staff-01")
        XCTAssertEqual(body["old_password"], "admin")
        XCTAssertEqual(body["new_username"], "staff-renamed")
        XCTAssertEqual(body["new_password"], "NewPassword9!")
    }

    // MARK: - IOS-HIGH-01
    func testRoomTypeSoftDeleteTriggersSyncOmitsDeletedAndCleansUp() async throws {
        try await withDefaults { defaults, directory in
            let container = try AccountScopedStore.makeGuestContainer()
            let context = container.mainContext

            let active = RoomType(name: "Standard", price: 3500)
            active.isDirty = false
            let deleted = RoomType(name: "Deluxe", price: 5000)
            deleted.isDeletedLocally = true
            deleted.isDirty = true
            context.insert(active)
            context.insert(deleted)
            try context.save()

            let api = RemediationSyncTestAPI()
            let manager = SyncManager(api: api, defaults: defaults, outbox: SyncOutbox(directory: directory))
            await manager.autoPushLocalChanges(modelContext: context)

            XCTAssertEqual(manager.state, .completed)
            XCTAssertEqual(api.pushedPayloads.count, 1)

            let decoder = JSONDecoder()
            decoder.dateDecodingStrategy = .iso8601
            let envelope = try decoder.decode(SyncEnvelope.self, from: XCTUnwrap(api.pushedPayloads.first))
            XCTAssertEqual(envelope.roomTypes.map(\.name), ["Standard"])

            let remainingTypes = try context.fetch(FetchDescriptor<RoomType>())
            XCTAssertEqual(remainingTypes.map(\.name), ["Standard"])
            XCTAssertFalse(try XCTUnwrap(remainingTypes.first).isDirty)
        }
    }

    // MARK: - IOS-HIGH-03
    func testLocalSessionAccountIDUsesFallbackWhenStaffJWTMissingAccountID() throws {
        let previousAdminID = UserDefaults.standard.object(forKey: "adminID")
        UserDefaults.standard.removeObject(forKey: "adminID")
        defer {
            if let previousAdminID {
                UserDefaults.standard.set(previousAdminID, forKey: "adminID")
            } else {
                UserDefaults.standard.removeObject(forKey: "adminID")
            }
        }

        let api = APIService()
        let now = Date(timeIntervalSince1970: 1_000)
        for role in ["admin", "services", "dorm"] {
            let token = try makeJWT(claims: ["admin_id": 7, "role": role, "exp": 2_000.0])
            XCTAssertNil(api.localSessionAccountID(token: token, now: now))
            XCTAssertEqual(api.localSessionAccountID(token: token, now: now, fallbackAccountID: 42), 42)
            XCTAssertNil(api.localSessionAccountID(token: token, now: now, fallbackAccountID: 0))
        }
    }

    // MARK: - IOS-HIGH-04
    func testMaintenanceWorkflowRejectsSkippingStepsAndAllowsSequentialNextStep() {
        let cases: [(from: String, to: String, hasCost: Bool, expected: Bool)] = [
            ("รอดำเนินการ", "กำลังติดต่อช่าง", false, true),
            ("รอดำเนินการ", "กำลังซ่อม", false, false),
            ("รอดำเนินการ", "เสร็จสิ้น", false, false),
            ("กำลังติดต่อช่าง", "กำลังซ่อม", false, true),
            ("กำลังซ่อม", "เสร็จสิ้น", false, true),
            ("รอดำเนินการ", "กำลังติดต่อช่าง", true, true),
            ("รอดำเนินการ", "รออนุมัติค่าใช้จ่าย", true, false),
            ("รอดำเนินการ", "เสร็จสิ้น", true, false),
            ("กำลังติดต่อช่าง", "รออนุมัติค่าใช้จ่าย", true, true),
            ("กำลังติดต่อช่าง", "รอตรวจสอบชำระเงิน", true, false),
            ("รอตรวจสอบชำระเงิน", "กำลังซ่อม", true, true),
            ("กำลังซ่อม", "เสร็จสิ้น", true, true)
        ]

        for testCase in cases {
            XCTAssertEqual(
                MaintenanceWorkflow.canTransition(from: testCase.from, to: testCase.to, hasCost: testCase.hasCost),
                testCase.expected,
                "from=\(testCase.from) to=\(testCase.to) hasCost=\(testCase.hasCost)"
            )
        }
    }

    // MARK: - IOS-MED-03
    func testLedgerActionsSendExternalIDAndExtractPlainTextErrors() async throws {
        let billID = UUID()
        let recorded = LockedBox<[(path: String, body: [String: Any])]>([])
        let api = makeMockedAPI { request in
            let path = request.url?.path ?? ""
            if let data = RemediationMockURLProtocol.bodyData(from: request),
               let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] {
                recorded.withValue { $0.append((path, json)) }
            }
            let resp = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = try JSONSerialization.data(withJSONObject: ["message": "ok-\(URL(fileURLWithPath: path).lastPathComponent)"])
            return (resp, payload)
        }

        let voidMsg = try await api.voidPayment(serverId: nil, externalId: billID, reason: "duplicate bill")
        XCTAssertEqual(voidMsg, "ok-void")
        let refundMsg = try await api.refundPayment(serverId: nil, externalId: billID, reason: "overpaid")
        XCTAssertEqual(refundMsg, "ok-refund")
        let adjustMsg = try await api.adjustPayment(serverId: nil, externalId: billID, newAmount: 2500, reason: "discount")
        XCTAssertEqual(adjustMsg, "ok-adjust")

        let recordedBodies = recorded.snapshot()
        XCTAssertEqual(recordedBodies.count, 3)
        for entry in recordedBodies {
            XCTAssertNil(entry.body["payment_id"])
            XCTAssertEqual(entry.body["external_id"] as? String, billID.uuidString)
        }
        XCTAssertEqual(recordedBodies[2].body["new_amount"] as? Double, 2500)

        let errorAPI = makeMockedAPI { request in
            let resp = HTTPURLResponse(url: request.url!, statusCode: 400, httpVersion: nil, headerFields: nil)!
            return (resp, Data("cannot adjust below paid_amount\n".utf8))
        }

        for operation in [
            { _ = try await errorAPI.voidPayment(serverId: nil, externalId: billID, reason: "test") },
            { _ = try await errorAPI.refundPayment(serverId: nil, externalId: billID, reason: "test") },
            { _ = try await errorAPI.adjustPayment(serverId: nil, externalId: billID, newAmount: 100, reason: "test") }
        ] {
            do {
                try await operation()
                XCTFail("Expected plain-text error to throw")
            } catch {
                XCTAssertEqual(error.localizedDescription, "cannot adjust below paid_amount")
            }
        }
    }

    // MARK: - IOS-MED-07
    func testSyncManagerUsesInjectedUserDefaultsForDeviceIDAndPreferences() async throws {
        let previousStandardDeviceID = UserDefaults.standard.object(forKey: "deviceID")
        let previousStandardRole = UserDefaults.standard.object(forKey: "userRole")
        let previousStandardEmail = UserDefaults.standard.object(forKey: "userEmail")
        UserDefaults.standard.set("standard-device-id", forKey: "deviceID")
        UserDefaults.standard.set("superadmin", forKey: "userRole")
        UserDefaults.standard.set("standard@dorm.test", forKey: "userEmail")
        defer {
            restoreUserDefault(previousStandardDeviceID, forKey: "deviceID")
            restoreUserDefault(previousStandardRole, forKey: "userRole")
            restoreUserDefault(previousStandardEmail, forKey: "userEmail")
        }

        try await withDefaults { defaults, directory in
            defaults.removeObject(forKey: "deviceID")
            defaults.set("superadmin", forKey: "userRole")
            defaults.set("suite@dorm.test", forKey: "userEmail")

            let container = try AccountScopedStore.makeGuestContainer()
            let room = Room(roomNumber: "201", roomType: "Standard")
            room.isDirty = true
            container.mainContext.insert(room)
            try container.mainContext.save()

            let api = RemediationSyncTestAPI()
            let manager = SyncManager(api: api, defaults: defaults, outbox: SyncOutbox(directory: directory))
            await manager.autoPushLocalChanges(modelContext: container.mainContext)

            let decoder = JSONDecoder()
            decoder.dateDecodingStrategy = .iso8601
            let pushed = try decoder.decode(SyncEnvelope.self, from: XCTUnwrap(api.pushedPayloads.first))
            XCTAssertNotEqual(pushed.deviceID, "standard-device-id")
            XCTAssertEqual(pushed.deviceID, defaults.string(forKey: "deviceID"))

            // Verify autoPull reads userRole/userEmail from injected suite (rejecting standard@dorm.test mismatch)
            let remoteContainer = try AccountScopedStore.makeGuestContainer()
            remoteContainer.mainContext.insert(Room(roomNumber: "remote-room", roomType: "Standard"))
            try remoteContainer.mainContext.save()
            let remoteBackup = try manager.exportLocalBackupData(modelContext: remoteContainer.mainContext)
            let backupObj = try XCTUnwrap(JSONSerialization.jsonObject(with: remoteBackup) as? [String: Any])
            let remotePayload = try JSONSerialization.data(withJSONObject: XCTUnwrap(backupObj["snapshot"]))
            let checksum = SHA256.hash(data: remotePayload).map { String(format: "%02x", $0) }.joined()
            let isoNow = ISO8601DateFormatter().string(from: Date())

            api.customMetadata = try JSONSerialization.data(withJSONObject: [
                "status": "success",
                "sync_protocol": 2,
                "has_snapshot": true,
                "email": "standard@dorm.test",
                "version": 2,
                "created_at": isoNow,
                "device_id": "other-device"
            ])
            api.customLatest = try JSONSerialization.data(withJSONObject: [
                "status": "success",
                "has_snapshot": true,
                "version": 2,
                "payload": JSONSerialization.jsonObject(with: remotePayload),
                "payload_base64": remotePayload.base64EncodedString(),
                "checksum": checksum
            ])

            await manager.autoPullRecentRemoteIfNeeded(modelContext: container.mainContext)
            XCTAssertEqual(try container.mainContext.fetch(FetchDescriptor<Room>()).map(\.roomNumber), ["201"])
        }
    }

    private func restoreUserDefault(_ value: Any?, forKey key: String) {
        if let value {
            UserDefaults.standard.set(value, forKey: key)
        } else {
            UserDefaults.standard.removeObject(forKey: key)
        }
    }

    private func makeJWT(claims: [String: Any]) throws -> String {
        let header = try JSONSerialization.data(withJSONObject: ["alg": "HS256", "typ": "JWT"])
        let payload = try JSONSerialization.data(withJSONObject: claims)
        return "\(base64URL(header)).\(base64URL(payload)).test-sig"
    }

    private func base64URL(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }
}

private final class LockedBox<Value>: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Value

    init(_ value: Value) {
        self.value = value
    }

    func withValue(_ body: (inout Value) -> Void) {
        lock.lock()
        defer { lock.unlock() }
        body(&value)
    }

    func snapshot() -> Value {
        lock.lock()
        defer { lock.unlock() }
        return value
    }
}

private final class RemediationMockURLProtocol: URLProtocol, @unchecked Sendable {
    private static let lock = NSLock()
    nonisolated(unsafe) private static var handlers: [String: @Sendable (URLRequest) throws -> (HTTPURLResponse, Data)] = [:]

    static func register(
        token: String,
        handler: @escaping @Sendable (URLRequest) throws -> (HTTPURLResponse, Data)
    ) {
        lock.lock()
        handlers[token] = handler
        lock.unlock()
    }

    static func bodyData(from request: URLRequest) -> Data? {
        if let body = request.httpBody {
            return body
        }
        guard let stream = request.httpBodyStream else { return nil }
        stream.open()
        defer { stream.close() }
        var data = Data()
        let bufferSize = 4096
        let buffer = UnsafeMutablePointer<UInt8>.allocate(capacity: bufferSize)
        defer { buffer.deallocate() }
        while stream.hasBytesAvailable {
            let read = stream.read(buffer, maxLength: bufferSize)
            if read > 0 {
                data.append(buffer, count: read)
            } else {
                break
            }
        }
        return data
    }

    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        guard let host = request.url?.host,
              let token = host.split(separator: ".").first.map(String.init) else {
            client?.urlProtocol(self, didFailWithError: URLError(.badURL))
            return
        }
        Self.lock.lock()
        let handler = Self.handlers[token]
        Self.lock.unlock()
        guard let handler else {
            client?.urlProtocol(self, didFailWithError: URLError(.cannotFindHost))
            return
        }
        do {
            let (response, data) = try handler(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

@MainActor
private final class RemediationSyncTestAPI: APIService {
    private var token: String? = "remediation-test-token"
    override var authToken: String? {
        get { token }
        set { token = newValue }
    }
    var pushedPayloads: [Data] = []
    var customMetadata: Data?
    var customLatest: Data?

    override func fetchSyncMetadata() async throws -> Data {
        customMetadata ?? Data("{\"status\":\"success\",\"sync_protocol\":2,\"has_snapshot\":false}".utf8)
    }

    override func pushSyncSnapshot(payload: Data, deviceID: String, baseVersion: Int) async throws -> Data {
        pushedPayloads.append(payload)
        let checksum = SHA256.hash(data: payload).map { String(format: "%02x", $0) }.joined()
        return try JSONSerialization.data(withJSONObject: [
            "status": "success",
            "version": baseVersion + 1,
            "checksum": checksum
        ])
    }

    override func fetchLatestSyncSnapshot() async throws -> Data {
        customLatest ?? Data("{\"status\":\"success\",\"has_snapshot\":false}".utf8)
    }
}
