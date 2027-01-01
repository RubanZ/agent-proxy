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
        let addonFlow = await smokeAddon(env), memoryFlow = await smokeMemory(env), teamFlow = await smokeMemoryTeam(env)
        try? await Task.sleep(for: .seconds(1))
        guard let window = NSApplication.shared.windows.first(where: { $0.title == AppIdentity.name }), let view = window.contentView,
              let bitmap = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
        view.cacheDisplay(in: view.bounds, to: bitmap)
        if let png = bitmap.representation(using: .png, properties: [:]) {
            do {
                try png.write(to: URL(fileURLWithPath: path), options: .atomic)
                let result: [String: Any] = ["windowVisible": window.isVisible, "width": view.bounds.width, "height": view.bounds.height, "coreRunning": model.running, "agents": model.config.agents.count, "profiles": model.config.profiles.count, "addons": model.addons.count, "addonsReady": model.addonsState == .ready, "addonFlowPassed": addonFlow, "memoryFlowPassed": memoryFlow, "teamFlowPassed": teamFlow, "error": model.error ?? "", "profileEditorPassed": model.profileSmokeDone && !model.profileSmokeFailed]
                if ConnectionAcceptance.enabled, let directory = env["AGENTPROXY_DEV_ACCEPTANCE_DIR"] {
                    let safe: [String:Any] = ["windowVisible":window.isVisible,"profiles":model.config.profiles.count,"profileEditorPassed":model.profileSmokeDone && !model.profileSmokeFailed,"listVisible":ConnectionAcceptance.visibleProfile(),"engineReady":model.connectionEngine?.state == "ready","phase":ConnectionAcceptance.phase,"saveAction":ConnectionAcceptance.saveAction]
                    try JSONSerialization.data(withJSONObject:safe,options:.sortedKeys).write(to:URL(fileURLWithPath:directory).appendingPathComponent("macos-result.json"),options:.atomic)
                }
                if let data = try? JSONSerialization.data(withJSONObject: result, options: [.sortedKeys]), let text = String(data: data, encoding: .utf8) { print(text) }
            } catch { print("capture failed") }
        }
        if addonFlow { try? await model.removeAddon("smoke-addon") } // вместе с ключом в Keychain
        if ProcessInfo.processInfo.arguments.contains("--smoke") { NSApplication.shared.terminate(nil) }
    }
    /// Весь путь через настоящие CLI, службу и Keychain, только в отдельном каталоге данных проверки.
    @MainActor private func smokeAddon(_ env: [String: String]) async -> Bool {
        guard env["AGENTPROXY_DEV_SMOKE"] == "1", let url = env["AGENTPROXY_DEV_SMOKE_ADDON"], model.bridge.dataDirectory.path.contains("smoke") else { return false }
        do {
            let preview = try await model.previewAddon(AddonDraft(url: url))
            guard model.addons.isEmpty, preview.id == "smoke-addon", preview.components.count == 2, preview.keys?.map(\.name) == ["SMOKE_TOKEN"] else { return false }
            try await model.confirmAddon(preview)
            guard model.addons.first?.enabled == false, model.addons.first?.missingKeys == ["SMOKE_TOKEN"] else { return false }
            try await model.setAddonKey(preview.id, "SMOKE_TOKEN", value: "synthetic")
            try await model.enableAddon(preview.id, agents: ["codex"], projects: [model.bridge.dataDirectory.path])
            let update = try await model.previewAddonUpdate(preview.id, ref: "")
            guard let addon = model.addons.first else { return false }
            return addon.enabled && addon.agents == ["codex"] && addon.projects?.count == 1 && addon.keysSet == ["SMOKE_TOKEN"] && !addon.needsAttention && update.digest == addon.digest && update.isUpdate
        } catch { model.error = error.localizedDescription; return false }
    }
    /// Память через настоящие CLI и службу. Агенты не запускаются, в конце память выключена.
    @MainActor private func smokeMemory(_ env: [String: String]) async -> Bool {
        guard env["AGENTPROXY_DEV_SMOKE"] == "1", env["AGENTPROXY_DEV_SMOKE_ADDON"] != nil, model.bridge.dataDirectory.path.contains("smoke") else { return false }
        do {
            await model.loadMemory()
            guard model.memory.status?.enabled == false, model.memory.status?.stores.isEmpty == true else { return false }
            await model.setMemoryEnabled(true)
            try await model.changeMemory(["store", "add", "work"])
            try await model.changeMemory(["folder", "bind", model.bridge.dataDirectory.path, "work"])
            var draft = MemoryWriterDraft(nil); draft.agent = "claude"; draft.limit = 5
            try await model.saveMemoryWriter(draft, store: "work")
            guard let work = model.memory.status?.stores.first(where: { $0.name == "work" }), work.folders.count == 1, work.writer?.agent == "claude", work.writer?.limit == 5, model.memory.status?.writer.agent == "" else { return false }
            try await model.saveMemoryWriter(MemoryWriterDraft(nil), store: "work")
            _ = try await model.bridge.call(["memory", "add", "--store=work", "--project=" + model.bridge.dataDirectory.path, "--title=Повторный вебхук создаёт второй заказ"], input: Data("Нужен уникальный индекс".utf8))
            model.chooseMemoryStore("work"); model.memory.query = "вебхука"
            await model.loadMemoryNotes()
            guard let note = model.memory.notes?.first, try await model.openMemoryNote(note.id, store: "work").text == "Нужен уникальный индекс" else { return false }
            try await model.removeMemoryNote(note.id, store: "work")
            try await model.removeMemoryStore(work)
            await model.setMemoryEnabled(false)
            return model.memory.status?.enabled == false && model.memory.status?.stores.map(\.name) == ["personal"] && model.error == nil
        } catch { model.error = error.localizedDescription; return false }
    }
    /// Командное хранилище в локальном bare-репозитории: подключить, разрешить, опубликовать, найти, убрать, отключить.
    @MainActor private func smokeMemoryTeam(_ env: [String: String]) async -> Bool {
        guard env["AGENTPROXY_DEV_SMOKE"] == "1", let url = env["AGENTPROXY_DEV_SMOKE_TEAM"], let project = env["AGENTPROXY_DEV_SMOKE_PROJECT"], model.bridge.dataDirectory.path.contains("smoke") else { return false }
        do {
            await model.setMemoryEnabled(true)
            try await model.addMemoryTeam(name: "team", url: url, branch: "")
            guard model.memoryTeams.first?.visibility == "unknown", model.memoryTeams.first?.projects == [] else { return false }
            try await model.changeMemory(["team", "allow", "team", "--project=" + project])
            guard model.memoryTeams.first?.projects.count == 1 else { return false }
            _ = try await model.bridge.call(["memory", "add", "--store=personal", "--project=" + project, "--title=Повторный вебхук создаёт второй заказ"], input: Data("Нужен уникальный индекс".utf8))
            model.chooseMemoryStore("personal"); model.memory.query = ""
            await model.loadMemoryNotes()
            guard let note = model.memory.notes?.first, let publication = model.memoryPublication(note, store: "personal"), !publication.retract else { return false }
            await publication.check()
            // Локальный адрес не проверить на закрытость, поэтому без отметки отправки нет.
            guard publication.draft?.file?.contains("Нужен уникальный индекс") == true, publication.draft?.warnings.count == 1, !publication.canSend else { return false }
            publication.accepted = true
            await publication.send()
            guard publication.phase == .sent else { model.error = publication.failure; return false }
            model.chooseMemoryStore("team"); model.memory.query = "вебхука"
            await model.loadMemoryNotes()
            guard let found = model.memory.notes?.first, found.id == note.id, found.author == "CI Person", let retraction = model.memoryPublication(found, store: "team"), retraction.retract else { return false }
            await retraction.check()
            retraction.accepted = true
            await retraction.send()
            guard retraction.phase == .sent else { model.error = retraction.failure; return false }
            await model.syncMemoryTeam("team")
            await model.loadMemoryNotes()
            guard model.memory.notes == [], model.memoryTeams.first?.notes == 0 else { return false }
            await model.removeMemoryTeam("team")
            await model.setMemoryEnabled(false)
            return model.memoryTeams.isEmpty && model.memory.status?.enabled == false && model.error == nil
        } catch { model.error = error.localizedDescription; return false }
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
        Menu("Дополнения") {
            ForEach(model.addons) { addon in
                Button("\(addon.name) · \(addon.shortState)") { model.openAddon(addon.id); openWindow(id: "main") }
            }
            if !model.addons.isEmpty { Divider() }
            Button("Все дополнения") { model.openAddons(); openWindow(id: "main") }
        }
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
