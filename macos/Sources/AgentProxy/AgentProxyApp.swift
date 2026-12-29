import SwiftUI
import AppKit

@main
struct AgentProxyApp: App {
    @StateObject private var model = AppModel()
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate
    @MainActor private func captureIfRequested() async {
        let env = ProcessInfo.processInfo.environment
        guard let path = env["AGENTPROXY_DEV_CAPTURE_PATH"] else { return }
        if let page = env["AGENTPROXY_DEV_CAPTURE_PAGE"] { model.selection = page }
        if env["AGENTPROXY_DEV_SMOKE_PROFILE"] == "1" {
            for _ in 0..<200 { if model.profileSmokeDone { break }; try? await Task.sleep(for: .milliseconds(100)) }
        }
        try? await Task.sleep(for: .seconds(1))
        guard let window = NSApplication.shared.windows.first(where: { $0.title == AppIdentity.name }), let view = window.contentView,
              let bitmap = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
        view.cacheDisplay(in: view.bounds, to: bitmap)
        if let png = bitmap.representation(using: .png, properties: [:]) {
            do {
                try png.write(to: URL(fileURLWithPath: path), options: .atomic)
                let result: [String: Any] = ["windowVisible": window.isVisible, "width": view.bounds.width, "height": view.bounds.height, "coreRunning": model.running, "agents": model.config.agents.count, "profiles": model.config.profiles.count, "error": model.error ?? "", "profileEditorPassed": model.profileSmokeDone && !model.profileSmokeFailed]
                if ConnectionAcceptance.enabled, let directory = env["AGENTPROXY_DEV_ACCEPTANCE_DIR"] {
                    let safe: [String:Any] = ["windowVisible":window.isVisible,"profiles":model.config.profiles.count,"profileEditorPassed":model.profileSmokeDone && !model.profileSmokeFailed,"listVisible":ConnectionAcceptance.visibleProfile(),"engineReady":model.connectionEngine?.state == "ready","phase":ConnectionAcceptance.phase,"saveAction":ConnectionAcceptance.saveAction]
                    try JSONSerialization.data(withJSONObject:safe,options:.sortedKeys).write(to:URL(fileURLWithPath:directory).appendingPathComponent("macos-result.json"),options:.atomic)
                }
                if let data = try? JSONSerialization.data(withJSONObject: result, options: [.sortedKeys]), let text = String(data: data, encoding: .utf8) { print(text) }
            } catch { print("capture failed") }
        }
        if ProcessInfo.processInfo.arguments.contains("--smoke") { NSApplication.shared.terminate(nil) }
    }
    private var captureTheme: ColorScheme? {
        switch ProcessInfo.processInfo.environment["AGENTPROXY_DEV_APPEARANCE"] { case "dark": .dark; case "light": .light; default: nil }
    }
    var body: some Scene {
        WindowGroup(AppIdentity.name, id: "main") {
            ContentView().environmentObject(model).preferredColorScheme(captureTheme).frame(minWidth: 920, minHeight: 650).task { await model.boot(); await captureIfRequested() }
        }
        .defaultSize(width: 1120, height: 780)
        .commands {
            CommandGroup(after: .newItem) { Button("Обновить статус") { Task { await model.refresh() } }.keyboardShortcut("r") }
        }
        MenuBarExtra {
            MenuContent().environmentObject(model)
        } label: { Label(AppIdentity.name, systemImage: model.running ? "point.3.connected.trianglepath.dotted" : "network.slash") }
    }
}
@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        if let theme = ProcessInfo.processInfo.environment["AGENTPROXY_DEV_APPEARANCE"] { NSApplication.shared.appearance = NSAppearance(named: theme == "dark" ? .darkAqua : .aqua) }
    }
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }
}
struct MenuContent: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.openWindow) var openWindow
    var body: some View {
        Text(AppIdentity.name).font(.headline)
        Text(model.running ? "AgentProxy работает · сессий: \(model.activeCount)" : "AgentProxy остановлен")
        Divider()
        ForEach(model.quickLaunchItems) { item in
            if let agent = item.agent {
                Button(item.title) { Task { await model.launch(agent) } }.disabled(!item.enabled)
            } else {
                Text(item.title)
            }
        }
        if model.visibleAgents.isEmpty { Text(model.agentsEmptyMessage) }
        Button("Настроить агентов") { model.selection = "agents"; openWindow(id: "main") }
        Divider()
        Button("Открыть окно") { openWindow(id: "main"); NSApplication.shared.activate(ignoringOtherApps: true) }
        Button(model.running ? "Остановить AgentProxy…" : "Запустить AgentProxy") {
            if model.running {
                let alert = NSAlert(); alert.messageText = "Остановить AgentProxy?"; alert.informativeText = "Активные управляемые команды потеряют сеть."; alert.addButton(withTitle: "Остановить AgentProxy"); alert.addButton(withTitle: "Отмена")
                if alert.runModal() == .alertFirstButtonReturn { Task { await model.stop() } }
            } else { Task { await model.start() } }
        }.disabled(model.busy)
        Divider()
        Button("Завершить приложение") { NSApplication.shared.terminate(nil) }
        Text("AgentProxy продолжает работу после выхода")
    }
}
