import XCTest

final class MaintenanceUITests: XCTestCase {

    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    func testMaintenanceAddFlow() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-UITesting", "-UITestAuthenticated"]
        app.launch()

        openSidebarTab("maintenance", in: app)

        XCTAssertTrue(app.buttons.matching(identifier: "MaintenanceRow").firstMatch.waitForExistence(timeout: 6))

        let addButton = app.buttons["FloatingAddButton"]
        XCTAssertTrue(addButton.waitForExistence(timeout: 5))
        waitUntilHittable(addButton, timeout: 4)
        addButton.tap()

        let roomField = app.buttons["MaintenanceRoomField"]
        if roomField.waitForExistence(timeout: 4) {
            waitUntilHittable(roomField, timeout: 4)
            roomField.tap()
            let room102Option = app.buttons["ห้อง 102"]
            if room102Option.waitForExistence(timeout: 3) {
                room102Option.tap()
            }
        } else {
            let roomTextField = app.textFields["MaintenanceRoomField"]
            tapAndType(roomTextField, text: "102", in: app)
        }

        let issueTextView = app.textViews["MaintenanceIssueField"]
        let issueTextField = app.textFields["MaintenanceIssueField"]
        if issueTextView.waitForExistence(timeout: 3) {
            tapAndType(issueTextView, text: "แอร์ไม่เย็น", in: app)
        } else {
            tapAndType(issueTextField, text: "แอร์ไม่เย็น", in: app)
        }

        let saveButton = app.buttons["SaveMaintenanceButton"]
        XCTAssertTrue(saveButton.waitForExistence(timeout: 5))
        waitUntilHittable(saveButton, timeout: 4)
        saveButton.tap()

        let createdRow = app.buttons.matching(identifier: "MaintenanceRow").containing(
            NSPredicate(format: "label CONTAINS %@", "แอร์ไม่เย็น")
        ).firstMatch
        XCTAssertTrue(createdRow.waitForExistence(timeout: 6))
    }
}
