import XCTest

final class TenantLifecycleUITests: XCTestCase {

    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    func testAddTenantAndSearch() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-UITesting", "-UITestAuthenticated"]
        app.launch()

        openSidebarTab("tenants", in: app)

        XCTAssertTrue(app.buttons["TenantCard_101"].waitForExistence(timeout: 6))

        let addButton = app.buttons["FloatingAddButton"]
        XCTAssertTrue(addButton.waitForExistence(timeout: 5))
        waitUntilHittable(addButton, timeout: 4)
        addButton.tap()

        let firstNameField = app.textFields["FirstNameField"]
        tapAndType(firstNameField, text: "สมชาย", in: app)

        let lastNameField = app.textFields["นามสกุล"]
        tapAndType(lastNameField, text: "รักดี", in: app)

        let roomPicker = app.buttons["RoomNumberField"]
        if roomPicker.waitForExistence(timeout: 4) {
            ensureHittable(roomPicker, in: app)
            roomPicker.tap()
            let room102Option = app.buttons.matching(
                NSPredicate(format: "label CONTAINS %@", "102")
            ).firstMatch
            XCTAssertTrue(room102Option.waitForExistence(timeout: 4))
            room102Option.tap()
        } else {
            let roomTextField = app.textFields["RoomNumberField"]
            tapAndType(roomTextField, text: "102", in: app)
        }

        let saveButton = app.buttons["SaveTenantButton"]
        ensureHittable(saveButton, in: app)
        saveButton.tap()

        let searchField = app.textFields["SearchTenantField"]
        tapAndType(searchField, text: "102", in: app)

        let tenantCard = app.buttons["TenantCard_102"]
        XCTAssertTrue(tenantCard.waitForExistence(timeout: 6))
    }
}
