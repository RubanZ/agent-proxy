import AppKit

// Test-only actions are gated by the existing isolated smoke directory and
// flags. They invoke the form default key action and capture only own views.
@MainActor
enum ConnectionAcceptance {
    static var phase = "starting"
    static var rowVisible = false
    static var saveAction = "none"
    static var enabled: Bool {
        let env = ProcessInfo.processInfo.environment
        return env["AGENTPROXY_DEV_LINK_ACCEPTANCE"] == "1" && env["AGENTPROXY_DEV_SMOKE"] == "1" && (env["AGENTPROXY_DEV_HOME"]?.contains("ap-link-smoke-") ?? false)
    }
    static func pressSave() -> Bool {
        guard let window = NSApplication.shared.windows.first(where: { $0.sheetParent != nil }),
              let event = NSEvent.keyEvent(with:.keyDown,location:.zero,modifierFlags:[],timestamp:0,windowNumber:window.windowNumber,context:nil,characters:"\r",charactersIgnoringModifiers:"\r",isARepeat:false,keyCode:36) else { return false }
        // The real button declares keyboardShortcut(.defaultAction). Dispatch
        // that action in its own sheet; do not call the model or save helper.
        window.makeFirstResponder(nil)
        saveAction = "default-key-equivalent"
        if !window.performKeyEquivalent(with:event) {
            saveAction = "default-key-down"
            window.keyDown(with:event)
        }
        return true
    }
    static func visibleProfile() -> Bool { rowVisible }
    static func capture(_ name: String, editor: Bool = false) throws {
        guard let directory = ProcessInfo.processInfo.environment["AGENTPROXY_DEV_ACCEPTANCE_DIR"] else { throw CLIError(message:"capture directory missing") }
        let window = editor ? NSApplication.shared.windows.first(where: { $0.sheetParent != nil }) : NSApplication.shared.windows.first(where: { $0.title == AppIdentity.name })
        guard let view = window?.contentView, let bitmap = view.bitmapImageRepForCachingDisplay(in:view.bounds) else { throw CLIError(message:"own view missing") }
        view.cacheDisplay(in:view.bounds,to:bitmap)
        guard let png = bitmap.representation(using:.png,properties:[:]) else { throw CLIError(message:"capture failed") }
        try png.write(to:URL(fileURLWithPath:directory).appendingPathComponent(name+".png"),options:.atomic)
    }
}
