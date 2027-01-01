import XCTest

extension XCTestCase {
    func textInputField(_ identifier: String, in app: XCUIApplication) -> XCUIElement {
        let predicate = NSPredicate(
            format: "identifier == %@ AND (elementType == %lu OR elementType == %lu)",
            identifier,
            XCUIElement.ElementType.textField.rawValue,
            XCUIElement.ElementType.secureTextField.rawValue
        )
        return app.descendants(matching: .any).matching(predicate).firstMatch
    }

    func waitUntilHittable(_ element: XCUIElement, timeout: TimeInterval = 5, file: StaticString = #filePath, line: UInt = #line) {
        let predicate = NSPredicate(format: "exists == true AND isHittable == true")
        let expectation = XCTNSPredicateExpectation(predicate: predicate, object: element)
        let result = XCTWaiter.wait(for: [expectation], timeout: timeout)
        XCTAssertEqual(result, .completed, "Expected element to become hittable: \(element)", file: file, line: line)
    }

    func ensureHittable(_ element: XCUIElement, in app: XCUIApplication, file: StaticString = #filePath, line: UInt = #line) {
        let container: XCUIElement
        let collections = app.collectionViews
        let scrolls = app.scrollViews
        if collections.count > 0, collections.element(boundBy: collections.count - 1).isHittable {
            container = collections.element(boundBy: collections.count - 1)
        } else if scrolls.count > 0, scrolls.element(boundBy: scrolls.count - 1).isHittable {
            container = scrolls.element(boundBy: scrolls.count - 1)
        } else {
            container = app
        }

        for _ in 0..<5 {
            if element.exists && element.isHittable {
                return
            }
            let start = container.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.40))
            let end = container.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.15))
            start.press(forDuration: 0.05, thenDragTo: end)
        }

        for _ in 0..<3 {
            if element.exists && element.isHittable {
                return
            }
            let start = container.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.25))
            let end = container.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.50))
            start.press(forDuration: 0.05, thenDragTo: end)
        }

        XCTAssertTrue(element.waitForExistence(timeout: 8), "Element not found: \(element)", file: file, line: line)
        waitUntilHittable(element, timeout: 4, file: file, line: line)
    }

    func tapAndType(
        _ element: XCUIElement,
        text: String,
        in app: XCUIApplication? = nil,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        if let app {
            if !element.waitForExistence(timeout: 3) || !element.isHittable {
                ensureHittable(element, in: app, file: file, line: line)
            }
        } else {
            XCTAssertTrue(element.waitForExistence(timeout: 8), "Element not found: \(element)", file: file, line: line)
            waitUntilHittable(element, timeout: 4, file: file, line: line)
        }

        if !hasKeyboardFocus(element) {
            element.tap()
        }

        if !waitForKeyboardFocus(element, timeout: 2.0) {
            element.tap()
            _ = waitForKeyboardFocus(element, timeout: 2.0)
        }

        XCTAssertTrue(hasKeyboardFocus(element), "Keyboard focus not acquired on \(element)", file: file, line: line)
        element.typeText(text)
    }

    func openSidebarTab(
        _ tabIdentifier: String,
        in app: XCUIApplication,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let sidebarButton = app.buttons["SidebarMenuButton"]
        XCTAssertTrue(sidebarButton.waitForExistence(timeout: 8), file: file, line: line)
        waitUntilHittable(sidebarButton, timeout: 5, file: file, line: line)
        sidebarButton.tap()

        let tabId = "Tab_\(tabIdentifier)"
        let tabButton = app.buttons.matching(
            NSPredicate(format: "identifier == %@ OR identifier == %@", tabId, "\(tabId)-\(tabId)")
        ).firstMatch
        XCTAssertTrue(tabButton.waitForExistence(timeout: 6), "Sidebar tab \(tabId) did not appear", file: file, line: line)
        waitUntilHittable(tabButton, timeout: 5, file: file, line: line)
        tabButton.tap()
    }

    private func hasKeyboardFocus(_ element: XCUIElement) -> Bool {
        guard element.exists else { return false }
        return (element.value(forKey: "hasKeyboardFocus") as? Bool) == true
    }

    private func waitForKeyboardFocus(_ element: XCUIElement, timeout: TimeInterval) -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if hasKeyboardFocus(element) {
                return true
            }
            RunLoop.current.run(until: Date().addingTimeInterval(0.1))
        }
        return hasKeyboardFocus(element)
    }
}
