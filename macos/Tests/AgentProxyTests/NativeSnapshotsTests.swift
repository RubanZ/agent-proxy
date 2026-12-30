import AppKit
import SwiftUI
import XCTest
@testable import AgentProxy

final class NativeSnapshotsTests: XCTestCase {
    @MainActor func testNativeViewsWithoutWindows() throws {
        guard let output = ProcessInfo.processInfo.environment["AGENTPROXY_NATIVE_SNAPSHOTS"],
              let fixturePath = ProcessInfo.processInfo.environment["AGENTPROXY_NATIVE_FIXTURE"] else { throw XCTSkip("Opt-in windowless native capture") }
        NSApplication.shared.setActivationPolicy(.prohibited)
        let data = try Data(contentsOf: URL(fileURLWithPath: fixturePath))
        let json = try JSONSerialization.jsonObject(with: data) as! [String: Any]
        let dir = URL(fileURLWithPath: output, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let model = AppModel(bridge: CLIBridge(executable: URL(fileURLWithPath: "/must-not-run"), dataDirectory: dir.appendingPathComponent("isolated-state")))
        model.snapshot = try JSONDecoder().decode(Snapshot.self, from: JSONSerialization.data(withJSONObject: json["snapshot"]!))
        model.installedAgents = try JSONDecoder().decode([InstalledAgent].self, from: JSONSerialization.data(withJSONObject: json["discovered"]!))
        model.addons = [try JSONDecoder().decode(Addon.self, from: JSONSerialization.data(withJSONObject: json["addon"]!))]
        model.addonsState = .ready; model.discoveryLoaded = true
        for dark in [false, true] {
            NSApplication.shared.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
            for page in ["overview", "agents", "usage", "quick", "addon-card", "addon-review", "addon-diff", "addon-composition", "addon-files-diff"] {
                model.selection = page
                let preview = try JSONDecoder().decode(AddonPreview.self, from: JSONSerialization.data(withJSONObject: json["preview"]!))
                let fileOnly = try JSONDecoder().decode(AddonPreview.self, from: JSONSerialization.data(withJSONObject: json["fileOnlyPreview"]!))
                let detail: AnyView
                switch page {
                case "addon-card": detail = AnyView(AddonCard(id: "fixture-helper"))
                case "addon-review": detail = AnyView(AddonSourceSheet(updating: model.addons.first, preview: preview))
                case "addon-diff": detail = AnyView(Form { AddonChangesSections(preview: preview, installed: model.addons.first) }.formStyle(.grouped))
                case "addon-composition": detail = AnyView(Form {
                    AddonComponentSection(title: "Состав новой версии", items: preview.components)
                    Section("Источник") { Text(preview.url); Text(preview.commit) }
                    Section("Риски") { Text(preview.risk); Text("Команды внутри скриптов AgentProxy не разбирает.") }
                }.formStyle(.grouped))
                case "addon-files-diff":
                    var previous = model.addons[0]; previous.components = preview.components; previous.commit = preview.commit; previous.spec.version = preview.version
                    detail = AnyView(Form { AddonChangesSections(preview: fileOnly, installed: previous) }.formStyle(.grouped))

                default:
                    detail = AnyView(ScrollView { VStack(alignment: .leading, spacing: 24) {
                        switch page {
                        case "agents": AgentsView()
                        case "usage": UsageView()
                        case "quick": QuickLaunchView()
                        default: OverviewView()
                        }
                    }.padding(30) })
                }
                let view = detail.environmentObject(model).environment(\.colorScheme, dark ? .dark : .light)
                    .foregroundStyle(.primary).tint(.accentColor).background(Color(nsColor: .windowBackgroundColor))
                let host = NSHostingView(rootView: view)
                host.frame = NSRect(x: 0, y: 0, width: 1120, height: page.hasSuffix("diff") ? 1700 : 900)
                host.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
                host.layoutSubtreeIfNeeded()
                guard let bitmap = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { return XCTFail("No native bitmap") }
                host.cacheDisplay(in: host.bounds, to: bitmap)
                let png = try XCTUnwrap(bitmap.representation(using: .png, properties: [:]))
                try png.write(to: dir.appendingPathComponent("macos-\(page)-\(dark ? "dark" : "light").png"))
            }
        }
        XCTAssertFalse(NSApplication.shared.isActive)
    }
}
