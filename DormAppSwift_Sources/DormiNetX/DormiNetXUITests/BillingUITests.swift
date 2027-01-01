import XCTest

final class BillingUITests: XCTestCase {

    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    func testPartialPaymentFlow() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-UITesting", "-UITestAuthenticated"]
        app.launch()

        openSidebarTab("bills", in: app)

        let firstBill = app.buttons.matching(identifier: "BillRow").firstMatch
        XCTAssertTrue(firstBill.waitForExistence(timeout: 6))
        waitUntilHittable(firstBill, timeout: 4)
        firstBill.tap()

        let partialPayButton = app.buttons["PartialPaymentButton"]
        ensureHittable(partialPayButton, in: app)
        partialPayButton.tap()

        let amountField = app.textFields["PaymentAmountField"]
        tapAndType(amountField, text: "1000", in: app)

        let confirmButton = app.buttons["ConfirmPaymentButton"]
        XCTAssertTrue(confirmButton.waitForExistence(timeout: 5))
        waitUntilHittable(confirmButton, timeout: 4)
        confirmButton.tap()

        let successMessage = app.staticTexts["PaymentSuccessAlert"]
        let successAlert = app.alerts["บันทึกสำเร็จ"]
        XCTAssertTrue(successMessage.waitForExistence(timeout: 6) || successAlert.waitForExistence(timeout: 2))

        if successAlert.exists {
            let okButton = successAlert.buttons.firstMatch
            if okButton.exists {
                okButton.tap()
            }
        }

        XCTAssertTrue(app.staticTexts["บางส่วน"].waitForExistence(timeout: 5))
    }
}
