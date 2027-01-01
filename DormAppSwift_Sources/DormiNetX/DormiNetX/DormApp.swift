import SwiftUI
import SwiftData
import UIKit
import SQLite3

/// Owns the local SwiftData container for the currently authenticated account.
///
/// Each account gets a separate persistent store. This keeps local data isolated
/// even when multiple accounts use the same physical iPhone/iPad.
@MainActor
enum AccountScopedStore {
    static let schema = Schema([
        DormUser.self,
        Payment.self,
        PaymentTransaction.self,
        FinancialReceipt.self,
        Room.self,
        Maintenance.self,
        RoomType.self,
        LocalSystemLog.self
    ])

    private static let fileManager = FileManager.default
    private static var containerCache: [Int: ModelContainer] = [:]

    static func makeContainer(accountID: Int) throws -> ModelContainer {
        guard accountID > 0 else {
            throw AccountStoreError.invalidAccountID
        }

        if UITestHarness.isUITesting {
            let container = try makeGuestContainer()
            UITestHarness.seedIfNeeded(in: container.mainContext)
            return container
        }

        if let cached = containerCache[accountID] {
            return cached
        }

        let directory = try accountsDirectory()
        let storeURL = directory.appendingPathComponent("account_\(accountID).store")

        let configuration = ModelConfiguration(
            schema: schema,
            url: storeURL,
            allowsSave: true,
            cloudKitDatabase: .none
        )

        sanitizeLegacyPaymentSlipArrays(at: storeURL)

        let container = try ModelContainer(
            for: schema,
            configurations: [configuration]
        )
        if try PaymentLedger.migrateLegacyBalances(in: container.mainContext) > 0 {
            try container.mainContext.save()
        }
        containerCache[accountID] = container
        return container
    }

    /// A temporary in-memory container is used while the user is logged out.
    /// Every call creates an isolated instance so logged-out state or tests never
    /// leak across sessions.
    static func makeGuestContainer() throws -> ModelContainer {
        let configuration = ModelConfiguration(
            schema: schema,
            isStoredInMemoryOnly: true
        )

        return try ModelContainer(
            for: schema,
            configurations: [configuration]
        )
    }

    static func invalidateContainer(for accountID: Int) {
        containerCache.removeValue(forKey: accountID)
    }

    static func invalidateAll() {
        containerCache.removeAll()
    }

    /// Repairs legacy/NULL/incompatible `ZPAYMENT.ZSLIPPATHARRAY` blobs before SwiftData opens
    /// the store so `Payment.slipPathArray.getter` never triggers a SwiftData `_assertionFailure`.
    static func sanitizeLegacyPaymentSlipArrays(at storeURL: URL) {
        guard fileManager.fileExists(atPath: storeURL.path) else { return }
        var db: OpaquePointer?
        guard sqlite3_open_v2(storeURL.path, &db, SQLITE_OPEN_READWRITE, nil) == SQLITE_OK,
              let db else {
            if let db { sqlite3_close(db) }
            return
        }
        defer { sqlite3_close(db) }

        var hasSlipArrayColumn = false
        var hasSlipPathColumn = false
        var pragmaStmt: OpaquePointer?
        if sqlite3_prepare_v2(db, "PRAGMA table_info(ZPAYMENT);", -1, &pragmaStmt, nil) == SQLITE_OK {
            while sqlite3_step(pragmaStmt) == SQLITE_ROW {
                if let cName = sqlite3_column_text(pragmaStmt, 1) {
                    let name = String(cString: cName).uppercased()
                    if name == "ZSLIPPATHARRAY" { hasSlipArrayColumn = true }
                    if name == "ZSLIPPATH" { hasSlipPathColumn = true }
                }
            }
        }
        sqlite3_finalize(pragmaStmt)
        guard hasSlipArrayColumn else { return }

        guard let emptyBlob = canonicalSwiftDataSlipArrayBlob(for: []) else { return }
        let expectsJSON = emptyBlob.first == UInt8(ascii: "[")
        let expectsBPlist = emptyBlob.starts(with: Data("bplist00".utf8))

        let selectSQL = hasSlipPathColumn
            ? "SELECT Z_PK, ZSLIPPATHARRAY, COALESCE(ZSLIPPATH, '') FROM ZPAYMENT;"
            : "SELECT Z_PK, ZSLIPPATHARRAY, '' FROM ZPAYMENT;"
        var selectStmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, selectSQL, -1, &selectStmt, nil) == SQLITE_OK else {
            sqlite3_finalize(selectStmt)
            return
        }

        struct RowFix {
            let pk: Int64
            let replacementBlob: Data
            let recoveredSlipPath: String?
        }
        var fixes: [RowFix] = []

        while sqlite3_step(selectStmt) == SQLITE_ROW {
            let pk = sqlite3_column_int64(selectStmt, 0)
            let existingSlipPath = sqlite3_column_text(selectStmt, 2).map { String(cString: $0) } ?? ""
            let colType = sqlite3_column_type(selectStmt, 1)

            if colType == SQLITE_NULL {
                let fallback = existingSlipPath.isEmpty ? [] : [existingSlipPath]
                let blob = canonicalSwiftDataSlipArrayBlob(for: fallback) ?? emptyBlob
                fixes.append(RowFix(pk: pk, replacementBlob: blob, recoveredSlipPath: nil))
                continue
            }

            let rawData: Data
            if colType == SQLITE_BLOB {
                let byteCount = Int(sqlite3_column_bytes(selectStmt, 1))
                if byteCount > 0, let ptr = sqlite3_column_blob(selectStmt, 1) {
                    rawData = Data(bytes: ptr, count: byteCount)
                } else {
                    rawData = Data()
                }
            } else if let txt = sqlite3_column_text(selectStmt, 1) {
                rawData = Data(String(cString: txt).utf8)
            } else {
                rawData = Data()
            }

            if rawData.isEmpty {
                let fallback = existingSlipPath.isEmpty ? [] : [existingSlipPath]
                let blob = canonicalSwiftDataSlipArrayBlob(for: fallback) ?? emptyBlob
                fixes.append(RowFix(pk: pk, replacementBlob: blob, recoveredSlipPath: nil))
                continue
            }

            let isCompatibleFormat: Bool
            if expectsJSON {
                isCompatibleFormat = (try? JSONDecoder().decode([String].self, from: rawData)) != nil
            } else if expectsBPlist {
                isCompatibleFormat = (try? NSKeyedUnarchiver.unarchivedArrayOfObjects(ofClass: NSString.self, from: rawData)) != nil
            } else {
                isCompatibleFormat = false
            }

            if !isCompatibleFormat {
                let decoded = decodeLegacyStringArray(from: rawData)
                let merged = decoded.isEmpty && !existingSlipPath.isEmpty ? [existingSlipPath] : decoded
                let blob = canonicalSwiftDataSlipArrayBlob(for: merged) ?? emptyBlob
                let recoveredFirst = existingSlipPath.isEmpty ? merged.first : nil
                fixes.append(RowFix(pk: pk, replacementBlob: blob, recoveredSlipPath: recoveredFirst))
            }
        }
        sqlite3_finalize(selectStmt)

        guard !fixes.isEmpty else { return }
        for fix in fixes {
            if let recovered = fix.recoveredSlipPath, hasSlipPathColumn {
                var updStmt: OpaquePointer?
                if sqlite3_prepare_v2(db, "UPDATE ZPAYMENT SET ZSLIPPATHARRAY = ?, ZSLIPPATH = ? WHERE Z_PK = ?;", -1, &updStmt, nil) == SQLITE_OK {
                    _ = fix.replacementBlob.withUnsafeBytes { ptr in
                        sqlite3_bind_blob(updStmt, 1, ptr.baseAddress, Int32(fix.replacementBlob.count), unsafeBitCast(-1, to: sqlite3_destructor_type.self))
                    }
                    sqlite3_bind_text(updStmt, 2, recovered, -1, unsafeBitCast(-1, to: sqlite3_destructor_type.self))
                    sqlite3_bind_int64(updStmt, 3, fix.pk)
                    sqlite3_step(updStmt)
                }
                sqlite3_finalize(updStmt)
            } else {
                var updStmt: OpaquePointer?
                if sqlite3_prepare_v2(db, "UPDATE ZPAYMENT SET ZSLIPPATHARRAY = ? WHERE Z_PK = ?;", -1, &updStmt, nil) == SQLITE_OK {
                    _ = fix.replacementBlob.withUnsafeBytes { ptr in
                        sqlite3_bind_blob(updStmt, 1, ptr.baseAddress, Int32(fix.replacementBlob.count), unsafeBitCast(-1, to: sqlite3_destructor_type.self))
                    }
                    sqlite3_bind_int64(updStmt, 2, fix.pk)
                    sqlite3_step(updStmt)
                }
                sqlite3_finalize(updStmt)
            }
        }
    }

    private static func decodeLegacyStringArray(from data: Data) -> [String] {
        if let json = try? JSONDecoder().decode([String].self, from: data) {
            return json.filter { !$0.isEmpty }
        }
        if let plist = try? PropertyListSerialization.propertyList(from: data, options: [], format: nil) as? [String] {
            return plist.filter { !$0.isEmpty }
        }
        if let unarchived = try? NSKeyedUnarchiver.unarchivedArrayOfObjects(ofClass: NSString.self, from: data) {
            return unarchived.map { $0 as String }.filter { !$0.isEmpty }
        }
        return []
    }

    private static func canonicalSwiftDataSlipArrayBlob(for values: [String]) -> Data? {
        let tempDir = fileManager.temporaryDirectory.appendingPathComponent("swiftdata-probe-\(UUID().uuidString)", isDirectory: true)
        try? fileManager.createDirectory(at: tempDir, withIntermediateDirectories: true)
        defer { try? fileManager.removeItem(at: tempDir) }

        let tempURL = tempDir.appendingPathComponent("probe.store")
        do {
            let config = ModelConfiguration(schema: schema, url: tempURL, allowsSave: true, cloudKitDatabase: .none)
            let container = try ModelContainer(for: schema, configurations: [config])
            let p = Payment(month: "2027-01", amount: 0)
            p.slipPathArray = values
            container.mainContext.insert(p)
            try container.mainContext.save()
        } catch {
            return nil
        }

        var db: OpaquePointer?
        guard sqlite3_open_v2(tempURL.path, &db, SQLITE_OPEN_READONLY, nil) == SQLITE_OK, let db else {
            if let db { sqlite3_close(db) }
            return nil
        }
        defer { sqlite3_close(db) }

        var stmt: OpaquePointer?
        var result: Data?
        if sqlite3_prepare_v2(db, "SELECT ZSLIPPATHARRAY FROM ZPAYMENT LIMIT 1;", -1, &stmt, nil) == SQLITE_OK,
           sqlite3_step(stmt) == SQLITE_ROW {
            let byteCount = Int(sqlite3_column_bytes(stmt, 0))
            if byteCount > 0, let ptr = sqlite3_column_blob(stmt, 0) {
                result = Data(bytes: ptr, count: byteCount)
            }
        }
        sqlite3_finalize(stmt)
        return result
    }

    private static func accountsDirectory() throws -> URL {
        let applicationSupport = try fileManager.url(
            for: .applicationSupportDirectory,
            in: .userDomainMask,
            appropriateFor: nil,
            create: true
        )

        let directory = applicationSupport
            .appendingPathComponent("DormiNet", isDirectory: true)
            .appendingPathComponent("Accounts", isDirectory: true)

        try fileManager.createDirectory(
            at: directory,
            withIntermediateDirectories: true
        )

        return directory
    }
}

enum AccountStoreError: LocalizedError {
    case invalidAccountID

    var errorDescription: String? {
        switch self {
        case .invalidAccountID:
            return "Invalid authenticated account ID."
        }
    }
}

/// Keeps SwiftData attached to the same account as the authentication state.
/// Existing views can continue using @Query and @Environment(\.modelContext).
struct AccountScopedRootView: View {
    @AppStorage("isLoggedIn") private var isLoggedIn: Bool = false
    @AppStorage("adminID") private var adminID: Int = 0
    @ObservedObject private var credentials = CredentialStore.shared

    @State private var modelContainer: ModelContainer
    @State private var loadedStoreKey: String = ""
    @State private var storeInitError: Error? = nil

    init() {
        UITestHarness.configureIfNeeded()

        var initialContainer: ModelContainer?
        var initialStoreKey: String = "guest"
        var initError: Error? = nil

        if UITestHarness.isRunningUnitTests {
            initialStoreKey = "unit-test"
            initialContainer = try? AccountScopedStore.makeGuestContainer()
        } else if UserDefaults.standard.bool(forKey: "isLoggedIn"),
                  let accountID = Self.resolveAccountID() {
            do {
                initialContainer = try AccountScopedStore.makeContainer(accountID: accountID)
                initialStoreKey = "account-\(accountID)"
            } catch {
                initError = error
            }
        }

        if initialContainer == nil {
            do {
                initialContainer = try AccountScopedStore.makeGuestContainer()
            } catch {
                if initError == nil {
                    initError = error
                }
            }
        }

        _modelContainer = State(initialValue: initialContainer ?? Self.fallbackContainer())
        _loadedStoreKey = State(initialValue: initialStoreKey)
        if let initError = initError {
            _storeInitError = State(initialValue: initError)
        }
    }

    private static func fallbackContainer() -> ModelContainer {
        do {
            return try AccountScopedStore.makeGuestContainer()
        } catch {
            fatalError("Critical SwiftData failure: \(error)")
        }
    }

    private var storeKey: String {
        if UITestHarness.isRunningUnitTests {
            return "unit-test"
        }
        guard isLoggedIn, let accountID = Self.resolveAccountID() else {
            return "guest"
        }
        return "account-\(accountID)"
    }

    var body: some View {
        if UITestHarness.isRunningUnitTests {
            EmptyView()
        } else {
            Group {
                if let error = storeInitError {
                    SwiftDataRecoveryView(error: error, accountID: Self.resolveAccountID() ?? 0) {
                        storeInitError = nil
                        reloadContainerIfNeeded()
                    } onLogout: {
                        storeInitError = nil
                        resetToGuestStore()
                    }
                } else if storeKey != loadedStoreKey {
                    AccountStoreLoadingView()
                        .onAppear {
                            reloadContainerIfNeeded()
                        }
                } else {
                    SplashView()
                        .id(loadedStoreKey)
                }
            }
                .modelContainer(modelContainer)
                .task(id: storeKey) {
                    reloadContainerIfNeeded()
                }
                .task {
                    guard !UITestHarness.isUITesting else { return }
                    if UserDefaults.standard.bool(forKey: "isLoggedIn") {
                        if let serverAccountID = await APIService.shared.resolveServerAccountID(),
                           serverAccountID > 0,
                           UserDefaults.standard.integer(forKey: "adminID") != serverAccountID {
                            UserDefaults.standard.set(serverAccountID, forKey: "adminID")
                            reloadContainerIfNeeded()
                        }
                    }
                }
                .onChange(of: storeKey) { _, _ in
                    reloadContainerIfNeeded()
                }
                .alert("ข้อมูลความปลอดภัย", isPresented: Binding(
                    get: { credentials.errorMessage != nil },
                    set: { if !$0 { credentials.errorMessage = nil } }
                )) {
                    Button("ตกลง", role: .cancel) { credentials.errorMessage = nil }
                } message: { Text(credentials.errorMessage ?? "") }
        }
    }

    private func reloadContainerIfNeeded() {
        guard !UITestHarness.isRunningUnitTests else { return }
        guard storeKey != loadedStoreKey else {
            return
        }

        guard isLoggedIn, let accountID = Self.resolveAccountID() else {
            AccountScopedStore.invalidateAll()
            do {
                modelContainer = try AccountScopedStore.makeGuestContainer()
                loadedStoreKey = "guest"
                storeInitError = nil
            } catch {
                print("Failed to create guest SwiftData container: \(error)")
                storeInitError = error
            }
            return
        }

        do {
            modelContainer = try AccountScopedStore.makeContainer(accountID: accountID)
            loadedStoreKey = storeKey
            storeInitError = nil
            print("Opened local SwiftData store for account \(accountID)")
        } catch {
            print("Failed to open account-local SwiftData store: \(error)")
            storeInitError = error
        }
    }

    private func resetToGuestStore() {
        APIService.shared.authToken = nil
        APIService.shared.currentEmail = nil
        APIService.shared.userRole = nil
        UserDefaults.standard.removeObject(forKey: "adminID")
        isLoggedIn = false
        AccountScopedStore.invalidateAll()

        do {
            modelContainer = try AccountScopedStore.makeGuestContainer()
            loadedStoreKey = "guest"
        } catch {
            print("Failed to recover guest SwiftData container: \(error)")
        }
    }

    /// Pure read-only resolver for the local store account ID from the saved session.
    private static func resolveAccountID() -> Int? {
        guard let token = CredentialStore.shared.token, !token.isEmpty else {
            return nil
        }
        if let accountID = APIService.shared.localSessionAccountID(token: token), accountID > 0 {
            return accountID
        }
        return nil
    }
}

private struct AccountStoreLoadingView: View {
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        ZStack {
            GlassBackgroundView()
                .ignoresSafeArea()

            VStack(spacing: 14) {
                ProgressView()
                    .tint(colorScheme == .dark ? .white : .indigo)
                    .scaleEffect(1.1)
                Text("กำลังเปิดข้อมูลของบัญชีนี้")
                    .font(.custom("SukhumvitSet-Bold", size: 16))
                    .foregroundStyle(.primary)
                Text("เตรียมข้อมูลภายในเครื่อง")
                    .font(.custom("SukhumvitSet-Text", size: 12))
                    .foregroundStyle(.secondary)
            }
            .padding(.horizontal, 24)
            .padding(.vertical, 22)
            .background(.ultraThinMaterial, in: RoundedRectangle(cornerRadius: 28, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 28, style: .continuous)
                    .stroke(Color.primary.opacity(0.08), lineWidth: 1)
            )
        }
    }
}

private struct SwiftDataRecoveryView: View {
    let error: Error
    let accountID: Int
    let onRetry: () -> Void
    let onLogout: () -> Void
    
    @State private var isBusy = false
    
    private var isDiskFull: Bool {
        let nsError = error as NSError
        return nsError.domain == NSCocoaErrorDomain && (nsError.code == CocoaError.fileWriteOutOfSpace.rawValue || nsError.code == 512 || nsError.code == 640)
    }

    var body: some View {
        ZStack {
            GlassBackgroundView().ignoresSafeArea()
            
            VStack(spacing: 24) {
                Image(systemName: isDiskFull ? "externaldrive.fill.badge.xmark" : "exclamationmark.triangle.fill")
                    .font(.system(size: 48))
                    .foregroundColor(isDiskFull ? .orange : .red)
                    .padding(.top, 20)
                
                VStack(spacing: 8) {
                    Text(isDiskFull ? "พื้นที่เก็บข้อมูลเต็ม" : "ข้อมูลมีปัญหา (Schema Mismatch)")
                        .font(.custom("SukhumvitSet-Bold", size: 22))
                    
                    Text(isDiskFull ? "ไม่สามารถเปิดฐานข้อมูลได้เนื่องจากพื้นที่ในเครื่องของคุณไม่เพียงพอ กรุณาลบข้อมูลที่ไม่จำเป็นแล้วลองใหม่" : "พบปัญหาขณะอัปเกรดโครงสร้างฐานข้อมูล หรือไฟล์ฐานข้อมูลในเครื่องเสียหาย\n(\(error.localizedDescription))")
                        .font(.custom("SukhumvitSet-Medium", size: 14))
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                        .padding(.horizontal)
                }
                
                VStack(spacing: 12) {
                    Button {
                        isBusy = true
                        DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) {
                            onRetry()
                            isBusy = false
                        }
                    } label: {
                        HStack {
                            if isBusy { ProgressView().padding(.trailing, 4) }
                            Text("ลองใหม่อีกครั้ง")
                                .font(.custom("SukhumvitSet-Bold", size: 16))
                        }
                        .frame(maxWidth: .infinity)
                        .padding()
                        .background(Color.indigo)
                        .foregroundColor(.white)
                        .cornerRadius(12)
                    }
                    .disabled(isBusy)
                    
                    if !isDiskFull {
                        Button {
                            isBusy = true
                            deleteLocalData()
                            DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) {
                                onRetry()
                                isBusy = false
                            }
                        } label: {
                            Text("ล้างข้อมูลในเครื่องและโหลดใหม่")
                                .font(.custom("SukhumvitSet-Bold", size: 16))
                                .frame(maxWidth: .infinity)
                                .padding()
                                .background(Color.red.opacity(0.1))
                                .foregroundColor(.red)
                                .cornerRadius(12)
                        }
                        .disabled(isBusy)
                    }
                    
                    Button {
                        onLogout()
                    } label: {
                        Text("ออกจากระบบ")
                            .font(.custom("SukhumvitSet-Medium", size: 16))
                            .foregroundStyle(.secondary)
                            .padding(.top, 8)
                    }
                }
                .padding(.horizontal, 20)
                .padding(.bottom, 20)
            }
            .background(Color(UIColor.secondarySystemBackground).opacity(0.95))
            .cornerRadius(24)
            .shadow(color: .black.opacity(0.1), radius: 20, x: 0, y: 10)
            .padding(.horizontal, 24)
        }
    }
    
    private func deleteLocalData() {
        do {
            let directory = try FileManager.default.url(
                for: .applicationSupportDirectory,
                in: .userDomainMask,
                appropriateFor: nil,
                create: false
            )
            .appendingPathComponent("DormiNet", isDirectory: true)
            .appendingPathComponent("Accounts", isDirectory: true)
            
            let storeURL = directory.appendingPathComponent("account_\(accountID).store")
            let shmURL = directory.appendingPathComponent("account_\(accountID).store-shm")
            let walURL = directory.appendingPathComponent("account_\(accountID).store-wal")
            
            try? FileManager.default.removeItem(at: storeURL)
            try? FileManager.default.removeItem(at: shmURL)
            try? FileManager.default.removeItem(at: walURL)
            print("Deleted corrupted store for account \(accountID)")
        } catch {
            print("Failed to delete corrupted store: \(error)")
        }
    }
}

@main
struct DormApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) var appDelegate
    @AppStorage("appTheme") private var appTheme: Int = AppTheme.system.rawValue
    @AppStorage("appLanguageCode") private var appLanguageCode = "system"

    init() {
        UITestHarness.configureIfNeeded()
        UIScrollView.appearance().keyboardDismissMode = .interactive
    }

    var body: some Scene {
        WindowGroup {
            AccountScopedRootView()
                .globalKeyboardDismiss()
                .preferredColorScheme(AppTheme(rawValue: appTheme)?.colorScheme)
                .environment(\.locale, appLanguageCode == "system" ? .current : Locale(identifier: appLanguageCode))
        }
    }
}
