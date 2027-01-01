import AppKit
import SwiftUI
import XCTest

/// Draws real views in a window that is never shown. AGENTPROXY_SNAPSHOT_DIR keeps the images.
@MainActor extension XCTestCase {
    func draw(_ name: String, _ view: AnyView, _ size: NSSize, _ theme: NSAppearance.Name, end: String?) async throws {
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled, .fullSizeContentView], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: theme)
        let host = NSHostingView(rootView: view.frame(width: size.width, height: size.height).background(Color(nsColor: .windowBackgroundColor)))
        window.contentView = host
        host.frame = NSRect(origin: .zero, size: size)
        for _ in 0..<8 { host.layoutSubtreeIfNeeded(); try await Task.sleep(for: .milliseconds(25)) }
        XCTAssertFalse(window.isVisible)
        // A view that needs more than the window would push it off the screen; 60 covers the title bar.
        XCTAssertLessThanOrEqual(host.subviews.map(\.frame.height).max() ?? 0, size.height + 60, "\(name) does not fit")
        try capture(host, name)
        if let end {
            func scroll(in view: NSView) -> NSScrollView? { view as? NSScrollView ?? view.subviews.lazy.compactMap(scroll).first }
            let content = try XCTUnwrap(scroll(in: host))
            content.documentView?.scroll(NSPoint(x: 0, y: content.documentView?.bounds.maxY ?? 0))
            for _ in 0..<4 { host.layoutSubtreeIfNeeded(); try await Task.sleep(for: .milliseconds(25)) }
            try capture(host, end)
        }
        window.contentView = nil
    }
    private func capture(_ host: NSView, _ name: String) throws {
        let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
        host.cacheDisplay(in: host.bounds, to: bitmap)
        var colors = Set<String>()
        for x in stride(from: 5, to: bitmap.pixelsWide, by: 61) { for y in stride(from: 5, to: bitmap.pixelsHigh, by: 13) { colors.insert(bitmap.colorAt(x: x, y: y)?.description ?? "") } }
        XCTAssertGreaterThan(colors.count, 5, "\(name) is blank")
        if let directory = ProcessInfo.processInfo.environment["AGENTPROXY_SNAPSHOT_DIR"] {
            try XCTUnwrap(bitmap.representation(using: .png, properties: [:])).write(to: URL(fileURLWithPath: directory).appendingPathComponent(name + ".png"))
        }
    }
}
