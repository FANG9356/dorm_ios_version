import XCTest

final class LoginUITests: XCTestCase {

    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    private func enterCredentials(username: String, password: String, in app: XCUIApplication) {
        let usernameField = app.textFields["UsernameField"]
        tapAndType(usernameField, text: username, in: app)

        let revealPasswordButton = app.buttons["eye.fill"]
        if revealPasswordButton.exists && revealPasswordButton.isHittable {
            revealPasswordButton.tap()
            let plainPasswordField = app.textFields["PasswordField"]
            if plainPasswordField.waitForExistence(timeout: 3) {
                tapAndType(plainPasswordField, text: password, in: app)
                return
            }
        }

        let passwordField = app.secureTextFields["PasswordField"]
        tapAndType(passwordField, text: password, in: app)
    }

    func testLoginFailureShowsErrorText() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-UITesting"]
        app.launch()

        let loginButton = app.buttons["LoginButton"]
        XCTAssertTrue(loginButton.waitForExistence(timeout: 6))

        enterCredentials(username: "wrongadmin", password: "wrongpass", in: app)
        XCTAssertTrue(loginButton.isEnabled)
        loginButton.tap()

        let errorText = app.staticTexts["LoginErrorText"]
        XCTAssertTrue(errorText.waitForExistence(timeout: 6))
    }

    func testLoginSuccessNavigatesToMainDashboard() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-UITesting"]
        app.launch()

        let loginButton = app.buttons["LoginButton"]
        XCTAssertTrue(loginButton.waitForExistence(timeout: 6))

        enterCredentials(username: "admin", password: "password123", in: app)
        XCTAssertTrue(loginButton.isEnabled)
        loginButton.tap()

        let sidebarButton = app.buttons["SidebarMenuButton"]
        XCTAssertTrue(sidebarButton.waitForExistence(timeout: 8))
    }

    func testStaffRequirePasswordChangePresentsSheet() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-UITesting"]
        app.launch()

        let loginButton = app.buttons["LoginButton"]
        XCTAssertTrue(loginButton.waitForExistence(timeout: 6))

        enterCredentials(username: "staff-reset", password: "temp1234", in: app)
        XCTAssertTrue(loginButton.isEnabled)
        loginButton.tap()

        let toggleNewPassword = app.buttons["ToggleForceNewPasswordButton"]
        if toggleNewPassword.waitForExistence(timeout: 6), toggleNewPassword.isHittable {
            toggleNewPassword.tap()
        }
        let newPasswordField = textInputField("ForceNewPasswordField", in: app)
        tapAndType(newPasswordField, text: "NewStaffPass123!", in: app)

        let toggleConfirmPassword = app.buttons["ToggleForceConfirmPasswordButton"]
        if toggleConfirmPassword.waitForExistence(timeout: 4), toggleConfirmPassword.isHittable {
            toggleConfirmPassword.tap()
        }
        let confirmPasswordField = textInputField("ForceConfirmPasswordField", in: app)
        tapAndType(confirmPasswordField, text: "NewStaffPass123!\n", in: app)

        if app.keyboards.count > 0 {
            let navTitle = app.navigationBars.firstMatch
            if navTitle.exists {
                navTitle.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()
            }
        }

        let submitButton = app.buttons["ForcePasswordChangeSubmitButton"]
        ensureHittable(submitButton, in: app)
        XCTAssertTrue(submitButton.isEnabled)
        submitButton.tap()

        let sidebarButton = app.buttons["SidebarMenuButton"]
        XCTAssertTrue(
            sidebarButton.waitForExistence(timeout: 12),
            "SidebarMenuButton missing. StaticTexts=\(app.staticTexts.allElementsBoundByIndex.map(\.label)) Buttons=\(app.buttons.allElementsBoundByIndex.map(\.identifier))"
        )
    }
}
