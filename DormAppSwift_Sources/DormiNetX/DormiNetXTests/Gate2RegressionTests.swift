import XCTest
import SwiftData
import CryptoKit
@testable import DormiNetX

@MainActor
final class Gate2RegressionTests: XCTestCase {
    // Reproduces IOS-HIGH-04 defect:
    // Returning from "รออนุมัติค่าใช้จ่าย" to "กำลังติดต่อช่าง" and toggling hasCost OFF
    // makes MaintenanceWorkflow.canTransition return false, permanently disabling Save
    // in MaintenanceEditor and dropping the local edit on SyncManager 409 rebase.
    func testMaintenanceWorkflowAllowsReturningFromQuoteApprovalWhenRemovingCost() {
        XCTAssertTrue(
            MaintenanceWorkflow.canTransition(
                from: "รออนุมัติค่าใช้จ่าย",
                to: "กำลังติดต่อช่าง",
                hasCost: true
            )
        )
        XCTAssertTrue(
            MaintenanceWorkflow.canTransition(
                from: "รออนุมัติค่าใช้จ่าย",
                to: "กำลังติดต่อช่าง",
                hasCost: false
            ),
            "Returning from quote approval to contacting technician and removing cost must remain savable"
        )
    }

    // Reproduces IOS-CRIT-04 / IOS-HIGH-06 defect:
    // UITestMockURLProtocol returns 200 for /change-password on staff-reset,
    // then rejects the automatic re-login with the new password with HTTP 401.
    func testUITestMockAllowsReloginAfterStaffChangePassword() async throws {
        UITestMockURLProtocol.reset()
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [UITestMockURLProtocol.self]
        let api = APIService(session: URLSession(configuration: config))
        api.baseURL = "https://dorminet.studio/api"

        let initial = try await api.loginWithResult(email: "staff-reset", password: "temp1234")
        guard case .requirePasswordChange(let username, _, _) = initial else {
            return XCTFail("Expected requirePasswordChange, got \(initial)")
        }

        _ = try await api.changePassword(
            username: username,
            oldPassword: "temp1234",
            newUsername: nil,
            newPassword: "NewPassword9!"
        )

        let relogin = try await api.loginWithResult(email: username, password: "NewPassword9!")
        guard case .success = relogin else {
            return XCTFail("Expected re-login with new password to succeed in UITestMockURLProtocol, got \(relogin)")
        }
    }

    // Verifies IOS-HIGH-01 RoomType.isDeletedLocally across a 409 conflict rebase.
    func testRoomTypeSoftDeleteSurvives409RebaseConflict() async throws {
        let suiteName = "Gate2RegressionTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(suiteName, isDirectory: true)
        defaults.set(1, forKey: "adminID")
        defer {
            defaults.removePersistentDomain(forName: suiteName)
            try? FileManager.default.removeItem(at: directory)
        }

        let standardID = UUID()
        let remote = try AccountScopedStore.makeGuestContainer()
        let remoteStandard = RoomType(name: "Standard", price: 3500)
        remoteStandard.id = standardID
        let remoteDeluxe = RoomType(name: "Deluxe", price: 5000)
        remote.mainContext.insert(remoteStandard)
        remote.mainContext.insert(remoteDeluxe)
        try remote.mainContext.save()

        let api = Gate2RebaseTestAPI()
        let manager = SyncManager(api: api, defaults: defaults, outbox: SyncOutbox(directory: directory))
        let remoteBackup = try manager.exportLocalBackupData(modelContext: remote.mainContext)
        let backupObj = try XCTUnwrap(JSONSerialization.jsonObject(with: remoteBackup) as? [String: Any])
        let remotePayload = try JSONSerialization.data(withJSONObject: XCTUnwrap(backupObj["snapshot"]))
        let checksum = SHA256.hash(data: remotePayload).map { String(format: "%02x", $0) }.joined()
        api.fetchResponse = try JSONSerialization.data(withJSONObject: [
            "status": "success",
            "has_snapshot": true,
            "version": 1,
            "payload": JSONSerialization.jsonObject(with: remotePayload),
            "payload_base64": remotePayload.base64EncodedString(),
            "checksum": checksum
        ])
        api.conflictOnBaseVersionZero = true

        let local = try AccountScopedStore.makeGuestContainer()
        let deletedStandard = RoomType(name: "Standard", price: 3500)
        deletedStandard.id = standardID
        deletedStandard.isDeletedLocally = true
        deletedStandard.isDirty = true
        local.mainContext.insert(deletedStandard)
        try local.mainContext.save()

        await manager.autoPushLocalChanges(modelContext: local.mainContext)

        XCTAssertEqual(manager.state, .completed)
        let remaining = try local.mainContext.fetch(FetchDescriptor<RoomType>())
        XCTAssertEqual(remaining.map(\.name), ["Deluxe"])
        XCTAssertFalse(try XCTUnwrap(remaining.first).isDirty)
    }
}

@MainActor
private final class Gate2RebaseTestAPI: APIService {
    private var token: String? = "gate2-test-token"
    override var authToken: String? {
        get { token }
        set { token = newValue }
    }
    var conflictOnBaseVersionZero = false
    var fetchResponse: Data = Data("{\"status\":\"success\",\"has_snapshot\":false}".utf8)

    override func fetchSyncMetadata() async throws -> Data {
        Data("{\"status\":\"success\",\"sync_protocol\":2,\"has_snapshot\":true,\"version\":1}".utf8)
    }

    override func pushSyncSnapshot(payload: Data, deviceID: String, baseVersion: Int) async throws -> Data {
        if conflictOnBaseVersionZero && baseVersion == 0 {
            throw SyncError.conflict
        }
        let checksum = SHA256.hash(data: payload).map { String(format: "%02x", $0) }.joined()
        return try JSONSerialization.data(withJSONObject: [
            "status": "success",
            "version": baseVersion + 1,
            "checksum": checksum
        ])
    }

    override func fetchLatestSyncSnapshot() async throws -> Data {
        fetchResponse
    }
}
