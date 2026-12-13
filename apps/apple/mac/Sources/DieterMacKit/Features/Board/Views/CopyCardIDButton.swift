import AppKit
import SwiftUI

struct CopyCardIDButton: View {
    let cardID: String

    var body: some View {
        Button("Copy Card ID", systemImage: "doc.on.doc") { copy(to: .general) }
            .disabled(cardID.isEmpty)
    }

    func copy(to pasteboard: NSPasteboard) {
        pasteboard.clearContents()
        pasteboard.setString(cardID, forType: .string)
    }
}
