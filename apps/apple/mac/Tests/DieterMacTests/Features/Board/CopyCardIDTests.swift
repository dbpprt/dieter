import AppKit
import Testing
@testable import DieterMacKit

@Test @MainActor func copyCardIDWritesFullIdentifier() {
    let id = "c_0123456789abcdef01234567"
    let pasteboard = NSPasteboard.withUniqueName()
    defer { pasteboard.releaseGlobally() }
    CopyCardIDButton(cardID: id).copy(to: pasteboard)
    #expect(pasteboard.string(forType: .string) == id)
}
