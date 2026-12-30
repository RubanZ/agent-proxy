import SwiftUI

private let accent = Color.teal
struct ContentView: View {
    @EnvironmentObject var model: AppModel
    @State private var stopConfirmation = false
    var body: some View {
        NavigationSplitView {
            VStack(alignment: .leading, spacing: 18) {
                HStack(spacing: 10) {
                    Image(systemName: "point.3.connected.trianglepath.dotted").font(.title).foregroundStyle(accent)
                    VStack(alignment: .leading, spacing: 2) { Text("AgentProxy").font(.headline); Text(AppIdentity.platformLabel).font(.caption2.weight(.semibold)).foregroundStyle(.secondary).tracking(1.5) }
                }.padding(.horizontal, 14).padding(.top, 22)
                List(selection: $model.selection) {
                    navigationLabel("Обзор", "square.grid.2x2").tag("overview")
                    navigationLabel("Агенты", "terminal").tag("agents")
                    navigationLabel("Прокси", "network").tag("proxies")
                    navigationLabel("Дополнения", "puzzlepiece.extension").tag("addons")
                    navigationLabel("Токены", "chart.bar.xaxis").tag("usage")
                    navigationLabel("Защита", "lock.shield").tag("protection")
                }.listStyle(.sidebar)
                VStack(alignment: .leading, spacing: 7) {
                    Label(model.running ? "AgentProxy работает" : "AgentProxy остановлен", systemImage: model.running ? "circle.fill" : "pause.circle").font(.caption.weight(.medium)).foregroundStyle(model.running ? accent : .secondary)
                    Text(AppIdentity.environmentLabel).font(.caption2).foregroundStyle(.secondary)
                }.padding(16)
            }.navigationSplitViewColumnWidth(min: 190, ideal: 210, max: 250)
        } detail: {
            VStack(spacing: 0) {
                if let error = model.error { message(error, symbol: "exclamationmark.triangle.fill", color: .orange) { model.error = nil } }
                if let notice = model.notice { message(notice, symbol: "checkmark.circle.fill", color: accent) { model.notice = nil } }
                // Списку и форме дополнений нужна вся высота, прокрутка у них своя.
                if model.selection == "addons" { AddonsView() } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 24) {
                        switch model.selection {
                        case "agents": AgentsView()
                        case "proxies": ProxiesView()
                        case "usage": UsageView()
                        case "protection": ProtectionView()
                        default: OverviewView()
                        }
                    }.padding(30).frame(maxWidth: 1050, alignment: .leading).frame(maxWidth: .infinity)
                }
                }
            }
            .background(Color(nsColor: .windowBackgroundColor))
            .toolbar {
                ToolbarItem { if model.busy { ProgressView().controlSize(.small).accessibilityLabel("Выполняется операция") } }
                ToolbarItem { Button { Task { await model.refresh() } } label: { Label("Обновить", systemImage: "arrow.clockwise") }.disabled(model.busy || !model.running).help("Обновить статус · ⌘R") }
                ToolbarItem { Button(model.running ? "Остановить AgentProxy" : "Запустить AgentProxy", systemImage: model.running ? "stop.fill" : "play.fill") { if model.running { stopConfirmation = true } else { Task { await model.start() } } }.disabled(model.busy) }
            }
            .confirmationDialog("Остановить AgentProxy?", isPresented: $stopConfirmation, titleVisibility: .visible) {
                Button("Остановить маршруты", role: .destructive) { Task { await model.stop() } }
                Button("Отмена", role: .cancel) {}
            } message: { Text("Активные управляемые команды потеряют сеть. Повторный запуск AgentProxy не возобновляет их автоматически.") }
        }.tint(accent)
    }
    private func navigationLabel(_ title: String, _ symbol: String) -> some View {
        Label { Text(title) } icon: { Image(systemName: symbol).foregroundStyle(.secondary) }
    }
    private func message(_ text: String, symbol: String, color: Color, dismiss: @escaping () -> Void) -> some View {
        HStack(alignment: .top, spacing: 10) { Image(systemName: symbol).foregroundStyle(color); Text(text).font(.callout).textSelection(.enabled); Spacer(minLength: 0); Button(action: dismiss) { Image(systemName: "xmark") }.buttonStyle(.plain).accessibilityLabel("Закрыть сообщение") }.padding(14).background(color.opacity(0.10))
    }
}
struct PageTitle: View {
    let title: String; let subtitle: String
    var body: some View { VStack(alignment: .leading, spacing: 8) { Text(title).font(.largeTitle.weight(.bold)); Text(subtitle).font(.body).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true) } }
}
struct Surface<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View { VStack(alignment: .leading, spacing: 16) { content }.padding(20).frame(maxWidth: .infinity, alignment: .leading).background(.background, in: RoundedRectangle(cornerRadius: 16)).overlay(RoundedRectangle(cornerRadius: 16).stroke(.quaternary)) }
}
struct OverviewView: View {
    @EnvironmentObject var model: AppModel
    var tokenUsage: TokenUsageSummary { TokenUsageSummary(rows: model.snapshot?.usage ?? []) }
    var body: some View {
        PageTitle(title: "Каждому агенту — свой маршрут", subtitle: "Запускайте рабочие CLI через выбранные прокси и следите за их использованием в одном месте.")
        HStack(spacing: 14) {
            metric("Активные сессии", value: "\(model.activeCount)", symbol: "arrow.triangle.branch")
            metric("Прокси-профили", value: "\(model.config.profiles.count)", symbol: "network")
            metric("Расход токенов", value: tokenUsage.value, symbol: "chart.bar", detail: tokenUsage.detail, exact: tokenUsage.exact)
        }
        if !model.running {
            Surface { Label("AgentProxy остановлен", systemImage: "pause.circle").font(.title3.weight(.semibold)); Text("Запустите AgentProxy, чтобы настраивать профили и открывать управляемые сессии.").foregroundStyle(.secondary); Button("Запустить AgentProxy") { Task { await model.start() } }.buttonStyle(.borderedProminent).disabled(model.busy) }
        } else if model.config.profiles.isEmpty {
            Surface { Label("Начните с прокси", systemImage: "plus.circle").font(.title3.weight(.semibold)); Text("Добавьте прокси или одиночную ссылку подключения. Для VLESS, Trojan, SS, VMess, Hysteria2 и TUIC установите ядро sing-box в разделе «Прокси».").foregroundStyle(.secondary); Button("Добавить первый профиль") { model.selection = "proxies" }.buttonStyle(.borderedProminent) }
        }
        HStack { Text("Ваши агенты").font(.title2.weight(.semibold)); Spacer(); Button("Настроить") { model.selection = "agents" } }
        if model.visibleAgents.isEmpty { Surface { Text(model.agentsEmptyMessage).foregroundStyle(.secondary); Text("Откройте «Настроить», чтобы обновить список или вернуть скрытых агентов.").font(.callout).foregroundStyle(.secondary) } }
        ForEach(model.visibleAgents) { installed in
            Surface {
                HStack(spacing: 14) {
                    Image(systemName: installed.symbol).font(.title2).foregroundStyle(accent).frame(width: 42, height: 42).background(accent.opacity(0.10), in: RoundedRectangle(cornerRadius: 11))
                    VStack(alignment: .leading, spacing: 5) { Text(installed.name).font(.headline); Text(installed.managed ? (model.config.profiles.first(where: { $0.id == model.config.agents.first(where: { $0.id == installed.id })?.profileID })?.name ?? "Прокси не выбран") : installed.reason).font(.callout).foregroundStyle(.secondary) }
                    Spacer()
                    if installed.managed, let agent = model.config.agents.first(where: { $0.id == installed.id }) {
                    Text(agent.modeTitle).font(.caption).padding(.horizontal, 10).padding(.vertical, 6).background(.quaternary, in: Capsule())
                    Button("Открыть", systemImage: "arrow.up.right") { Task { await model.launch(agent) } }.disabled(!model.running || agent.profileID.isEmpty || agent.mode == "strict" || model.busy).help("Открыть \(agent.name) в Terminal")
                    }
                }
            }
        }
        AddonsOverview()
        if let sessions = model.snapshot?.sessions, !sessions.isEmpty {
            Text("Сейчас работают").font(.title2.weight(.semibold))
            ForEach(sessions) { session in
                Surface { HStack { Label(session.agent, systemImage: session.failures > 0 ? "exclamationmark.triangle" : "circle.fill").foregroundStyle(session.failures > 0 ? .orange : accent); Text(session.profile).foregroundStyle(.secondary); Spacer(); Text(session.failures > 0 ? "Ошибок прокси: \(session.failures)" : "Маршрут открыт").font(.caption) } }
            }
        }
        Label("Защита действует для управляемых запусков. Сеть остальных приложений не меняется.", systemImage: "info.circle").font(.callout).foregroundStyle(.secondary)
    }
    func metric(_ title: String, value: String, symbol: String, detail: String? = nil, exact: String? = nil) -> some View {
        Surface {
            Image(systemName: symbol).foregroundStyle(accent).frame(height: 16)
            Text(value).font(.title2.weight(.semibold)).lineLimit(1).minimumScaleFactor(0.5).frame(height: 24, alignment: .leading).help(exact ?? value).accessibilityLabel(exact ?? value)
            Text(title).font(.caption).foregroundStyle(.secondary).lineLimit(1).frame(height: 14, alignment: .leading)
            Text(detail ?? " ").font(.caption2).foregroundStyle(.secondary).lineLimit(1).frame(height: 14, alignment: .leading).accessibilityHidden(detail?.isEmpty != false)
        }
    }
}
struct AgentsView: View {
    @EnvironmentObject var model: AppModel
    var body: some View {
        PageTitle(title: "Агенты", subtitle: "Отдельный прокси и режим защиты для каждого CLI. Сохранённые изменения действуют на новые сессии.")
        HStack {
            Text("Установлено: \(model.installedAgents.count)").font(.headline)
            Spacer()
            Button("Обновить список", systemImage: "arrow.clockwise") { Task { await model.refreshAgents() } }.disabled(model.busy)
        }
        Text("Переключатели меняют видимость в меню и на главной. Программы, профили, история и активные сессии сохраняются.").font(.callout).foregroundStyle(.secondary)
        if model.installedAgents.isEmpty { Surface { Text(model.agentsEmptyMessage); Text("Установите агента или укажите путь к нему, затем нажмите «Обновить список».").foregroundStyle(.secondary) } }
        ForEach(model.installedAgents) { installed in
            Surface {
                Toggle(isOn: Binding(get: { !model.hiddenAgents.contains(installed.id) }, set: { model.setAgentVisible(installed.id, $0) })) {
                    Label(installed.name, systemImage: installed.symbol).font(.headline)
                }.toggleStyle(.switch).accessibilityLabel("Показывать \(installed.name)")
                Text(installed.path).font(.caption.monospaced()).foregroundStyle(.secondary).textSelection(.enabled)
                if !installed.managed { Text(installed.reason).font(.callout).foregroundStyle(.secondary) }
                if let agent = model.config.agents.first(where: { $0.id == installed.id }) {
                    DisclosureGroup("Маршрут и защита") { AgentEditor(agent: agent).id(agent) }
                }
            }
        }
        let missing = model.config.agents.filter { configured in !model.installedAgents.contains(where: { $0.id == configured.id }) }
        if !missing.isEmpty {
            DisclosureGroup("Не найдено · указать исходный CLI") {
                ForEach(missing) { agent in AgentEditor(agent: agent).id(agent) }
            }
        }
        Surface {
            Label("Запуск из терминала", systemImage: "terminal").font(.headline)
            let available = model.quickLaunchItems.filter { $0.enabled }
            if available.isEmpty {
                Text("Установите CLI, включите агента и назначьте ему прокси-профиль.").foregroundStyle(.secondary)
            } else {
                Text("Скопируйте команду в терминал проекта. В буфере обмена будет полный путь к приложению.").foregroundStyle(.secondary)
                ForEach(available) { item in
                    HStack {
                        Text("\(AppIdentity.cliName) \(item.id)").font(.body.monospaced()).textSelection(.enabled)
                        Spacer()
                        Button("Скопировать команду", systemImage: "doc.on.doc") {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(model.bridge.terminalCommand(agent: item.id), forType: .string)
                            model.notice = "Команда для \(item.agent?.name ?? item.id) скопирована"
                        }
                        .accessibilityLabel("Скопировать команду для \(item.agent?.name ?? item.id)")
                    }
                }
            }
            AddonsTerminalHint()
            Text("При запуске действуют сохранённые профиль и режим защиты. Скрытие агента не ограничивает ручные команды.").font(.callout).foregroundStyle(.secondary)
        }
    }
}
struct AgentEditor: View {
    @EnvironmentObject var model: AppModel
    @State var agent: AgentConfig
    var body: some View {
        Surface {
            HStack { Label(agent.name, systemImage: agent.symbol).font(.title3.weight(.semibold)); Spacer(); Text(agent.modeTitle).font(.caption).foregroundStyle(.secondary) }
            Picker("Прокси-профиль", selection: $agent.profileID) { Text("Выберите профиль").tag(""); ForEach(model.config.profiles) { Text($0.name).tag($0.id) } }
            Picker("Защита запуска", selection: $agent.mode) { Text("Sandbox дерева процессов").tag("guarded"); Text("Только проксирование API").tag("api"); Text("Строгий · требуется Network Extension").tag("strict") }
            if agent.mode == "api" { Label("Дочерние команды могут обращаться напрямую. Этот режим не запрещает обход прокси.", systemImage: "exclamationmark.triangle").font(.callout).foregroundStyle(.orange) }
            if agent.mode == "strict" { Label("Запуск заблокирован: системная защита не подтверждена.", systemImage: "lock.fill").font(.callout).foregroundStyle(.orange) }
            TextField("Абсолютный путь к исходному CLI", text: $agent.executable).textFieldStyle(.roundedBorder).accessibilityLabel("Путь CLI \(agent.name)")
            if let found = model.discovery[agent.id], found.hasPrefix("/") { Button("Использовать найденный CLI") { agent.executable = found }.font(.caption).help(found) }
            HStack {
                Button("Сохранить") { Task { await model.saveAgent(agent) } }.buttonStyle(.borderedProminent)
                Button("Проверить прокси") { Task { await model.check(agent) } }.disabled(agent.profileID.isEmpty || model.config.agents.first(where: { $0.id == agent.id }) != agent)
                Spacer()
                Button("Открыть в Terminal", systemImage: "terminal") { Task { await model.launch(agent) } }.disabled(agent.profileID.isEmpty || agent.mode == "strict" || model.config.agents.first(where: { $0.id == agent.id }) != agent || !model.visibleAgents.contains(where: { $0.id == agent.id && $0.managed }))
            }.disabled(model.busy || !model.running)
        }
    }
}
struct ProxiesView: View {
    @EnvironmentObject var model: AppModel
    @State private var editing: ProxyProfile?
    @State private var deleting: ProxyProfile?
    var body: some View {
        HStack(alignment: .top) { PageTitle(title: "Прокси-профили", subtitle: "Прокси и одиночные ссылки VLESS, Trojan, SS, VMess, Hysteria2, TUIC. Реквизиты — в Keychain."); Spacer(); Button("Добавить", systemImage: "plus") { editing = model.pendingProfileDraft?.profile ?? ProxyProfile(id: UUID().uuidString.lowercased(), name: "", endpoint: "") }.buttonStyle(.borderedProminent).disabled(!model.running || model.busy) }
        ProxyBypassCard()
        if let draft = model.pendingProfileDraft { Button("Вернуться к черновику и сверить с AgentProxy") { editing = draft.profile } }
        if model.config.profiles.isEmpty { ContentUnavailableView("Профилей пока нет", systemImage: "network", description: Text("Добавьте адрес вашего прокси, затем назначьте его одному или нескольким агентам.")) }
        ForEach(model.config.profiles) { profile in
            Surface { HStack { Image(systemName: "network").font(.title2).foregroundStyle(accent); VStack(alignment: .leading, spacing: 6) { Text(profile.name).font(.headline); Text(profileAddressLabel(profile.endpoint)).font(.system(.callout, design: .monospaced)).foregroundStyle(.secondary).textSelection(.enabled) }; Spacer(); Button("Изменить") { editing = model.pendingProfileDraft?.profile ?? profile }; Button(role: .destructive) { deleting = profile } label: { Image(systemName: "trash") }.accessibilityLabel("Удалить профиль \(profile.name)") }.disabled(!model.running || model.busy) }.onAppear { if ConnectionAcceptance.enabled && profile.name == "Synthetic link" { ConnectionAcceptance.rowVisible = true } }.onDisappear { if ConnectionAcceptance.enabled && profile.name == "Synthetic link" { ConnectionAcceptance.rowVisible = false } }
        }
        Surface {
            Label("Ядро sing-box", systemImage: model.connectionEngine?.state == "ready" ? "checkmark.shield" : "exclamationmark.shield").font(.headline)
            let panel = KernelPresentation(model.connectionEngine)
            Text(panel.status).foregroundStyle(.secondary)
            if model.connectionEngine?.updating == true {
                if model.connectionEngine?.updateState == "checking" { ProgressView() }
                else { ProgressView(value: Double(model.connectionEngine?.progress ?? 0), total: 100) }
            }
            if let notice = panel.notice { Text(notice).font(.callout).foregroundStyle(model.connectionEngine?.updateState == "error" ? .orange : .secondary) }
            HStack {
                if let title = panel.primary { Button(title) { Task { await model.installConnectionEngine() } }.buttonStyle(.borderedProminent) }
                Button("Проверить обновления") { Task { await model.checkConnectionEngineUpdates(force: true) } }.buttonStyle(.borderless)
            }.disabled(!model.running || model.connectionEngine?.updating == true)
            DisclosureGroup("Дополнительно") {
                HStack {
                    if panel.showIntegrity { Button("Проверить целостность") { Task { await model.action { try await model.refreshConnectionEngine() } } } }
                    Link("Официальный выпуск", destination: URL(string: model.connectionEngine?.releaseURL ?? "") ?? SingBoxRelease.url)
                    Button("Установить из файла…") { Task { await model.chooseConnectionEngine() } }
                }.disabled(model.busy || !model.running || model.connectionEngine?.updating == true)
            }

            Text("Проверка выпусков выполняется автоматически. Загрузка и установка — только по нажатию. Архив и файл проверяются до переключения; текущие сессии продолжают работать.").font(.caption).foregroundStyle(.secondary)
        }.task(id: model.running) { if model.running { await model.checkConnectionEngineUpdates() } }

        .sheet(item: $editing) { ProfileSheet(profile: $0) }
        .task {
            let env = ProcessInfo.processInfo.environment
            if env["AGENTPROXY_DEV_SMOKE"] == "1", env["AGENTPROXY_DEV_SMOKE_PROFILE"] == "1", model.bridge.dataDirectory.path.contains("smoke"), model.config.profiles.isEmpty {
                editing = ProxyProfile(id: "smoke-" + UUID().uuidString.lowercased(), name: ConnectionAcceptance.enabled ? "Synthetic link" : "Synthetic UI profile", endpoint: "")
            } else if ConnectionAcceptance.enabled && env["AGENTPROXY_DEV_ACCEPTANCE_RESTART"] == "1" {
                model.profileSmokeStage = 2; editing = model.config.profiles.first
            }
        }
        .onChange(of: model.profileSmokeStage) { _, stage in
            if stage == 1 { Task { try? await Task.sleep(for: .milliseconds(300)); if ConnectionAcceptance.enabled { do { guard ConnectionAcceptance.visibleProfile() else { throw CLIError(message:"saved profile not visible") }; try ConnectionAcceptance.capture("macos-list") } catch { model.profileSmokeFailed = true } }; model.profileSmokeStage = 2; editing = model.config.profiles.first } }
        }
        .confirmationDialog("Удалить профиль?", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), titleVisibility: .visible) { Button("Удалить профиль и его пароль", role: .destructive) { if let profile = deleting { Task { await model.deleteProfile(profile) } }; deleting = nil }; Button("Отмена", role: .cancel) { deleting = nil } } message: { Text("Назначения агентам будут очищены. Уже открытые сессии сохранят свой маршрут до завершения.") }
    }
}
struct ProfileSheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) var dismiss
    @State var profile: ProxyProfile
    @State private var updateCredentials = false
    @State private var username = ""
    @State private var password = ""
    @State private var connectionOptions = ""
    @State private var scheme = "http"
    @State private var host = ""
    @State private var port = ""
    @State private var pasteInput = ""
    @State private var parseError: String?
    @State private var parsing = false
    @State private var saving = false
    @State private var revision = 0
    @State private var expectedRevision: UInt64?
    @State private var recovery: ProfileEditorRecovery?
    @State private var recoveryNotice: String?
    private var endpoint: String { let address = host.contains(":") && !host.hasPrefix("[") ? "[\(host)]" : host; return "\(scheme)://\(address):\(port)" }
    private func serverChanged() { parsing = false; revision += 1; username = ""; password = ""; connectionOptions = ""; updateCredentials = true; parseError = nil }
    private func paste(_ input: String) {
        pasteInput = ""; parsing = true; parseError = nil; revision += 1; let current = revision
        username = ""; password = ""; connectionOptions = ""; updateCredentials = true
        Task { do {
            let data = try await model.bridge.call(["proxy-parse"], input: Data(input.utf8))
            let parsed = try JSONDecoder().decode(ParsedProxy.self, from: data)
            guard revision == current else { return }
            scheme = parsed.scheme; host = parsed.host; port = parsed.port
            username = parsed.username; password = parsed.password; connectionOptions = parsed.options ?? ""; parseError = nil; parsing = false
        } catch { guard revision == current else { return }; parsing = false; parseError = "Неверная ссылка или неподдерживаемые параметры. XHTTP, небезопасный TLS и подписки не поддерживаются." } }
    }
    var body: some View {
        VStack(alignment: .leading, spacing: 20) {
            Text(profile.name.isEmpty ? "Новый прокси" : "Настройки прокси").font(.title2.weight(.bold))
            Form {
                TextField("Название", text: $profile.name)
                SecureField("Вставить одиночную ссылку", text: Binding(get: { pasteInput }, set: { if !$0.isEmpty { paste($0) } })).help("HTTP, HTTPS, SOCKS5, VLESS, Trojan, SS, VMess, Hysteria2, TUIC. Ссылка сразу очищается. XHTTP и подписки не поддерживаются.")
                Picker("Схема", selection: Binding(get: { scheme }, set: { serverChanged(); connectionOptions = ""; scheme = $0 })) { ForEach(["http", "https", "socks5", "vless", "trojan", "ss", "vmess", "hysteria2", "tuic"], id: \.self) { Text($0.uppercased()).tag($0) } }
                TextField("Сервер / IPv6", text: Binding(get: { host }, set: { serverChanged(); host = $0 }))
                TextField("Порт", text: Binding(get: { port }, set: { serverChanged(); port = $0 }))
                Toggle("Обновить учётные данные", isOn: $updateCredentials)
                SecureField("Логин / UUID / метод SS", text: Binding(get: { username }, set: { parsing = false; revision += 1; username = $0; updateCredentials = true; parseError = nil }))
                SecureField("Пароль", text: Binding(get: { password }, set: { parsing = false; revision += 1; password = $0; updateCredentials = true; parseError = nil }))
                SecureField("Параметры TLS и транспорта", text: Binding(get: { connectionOptions }, set: { parsing = false; revision += 1; connectionOptions = $0; updateCredentials = true; parseError = nil })).help("Параметры ссылки после ?, например security=tls&type=ws&path=%2F. Хранятся вместе с реквизитами. Только поддерживаемые параметры; произвольные конфиги запрещены.")
                Text("При смене сервера реквизиты очищаются. Пустые реквизиты отключают авторизацию.").font(.caption).foregroundStyle(.secondary)
            }.formStyle(.grouped).disabled(saving || model.pendingProfileOperation != nil)
            if let error = parseError ?? model.error { Text(error).font(.callout).foregroundStyle(.orange).textSelection(.enabled) }
            if !model.profileSaveAvailable { Text("Сохранение профиля требует нового ядра AgentProxy. Завершите свои сессии и перезапустите AgentProxy вручную.").font(.callout).foregroundStyle(.orange) }
            if model.pendingProfileOperation != nil {
                Button("Сверить с AgentProxy") { Task {
                    recovery = nil
                    saving = true; defer { saving = false }
                    do {
                        recovery = try await model.prepareProfileRecovery()
                        if model.pendingProfileOperation == nil && model.notice != nil { password = ""; dismiss() }
                    } catch { model.error = error.localizedDescription }
                } }.disabled(saving || model.busy)
            }
            if let current = recovery {
                Text("Исход прошлой записи неизвестен. Сейчас в ядре: \(current.currentProfile.map { "\($0.name) · \($0.endpoint)" } ?? "профиль отсутствует"). Черновик сохранён. Это не подтверждение сохранения.").font(.callout).textSelection(.enabled)
                Button("Продолжить редактирование с этой версией") {
                    do {
                        expectedRevision = try model.acceptProfileRecovery(current)
                        recovery = nil; updateCredentials = current.updateCredentialsAfterRecovery(updateCredentials)
                        recoveryNotice = current.currentProfile == nil
                            ? "Выбор авторизации черновика сохранён. Проверьте поля и сохраните профиль."
                            : "Реквизиты черновика сохранены в полях. Для их записи снова включите обновление."
                    } catch { model.error = error.localizedDescription }
                }.disabled(saving || model.busy)
            }
            if let recoveryNotice { Text(recoveryNotice).font(.caption).foregroundStyle(.secondary) }
            HStack {
                Button("Отмена", role: .cancel) { password = ""; dismiss() }.keyboardShortcut(.cancelAction).disabled(saving)
                Spacer(); if model.busy { ProgressView().controlSize(.small) }
                Button(model.pendingProfileOperation == nil ? "Сохранить" : "Проверить результат") { Task {
                    if ConnectionAcceptance.enabled { ConnectionAcceptance.phase = "form-action" }
                    guard !parsing && !saving else { return }
                    saving = true; defer { saving = false }
                    let current = revision, draftEndpoint = endpoint, draftUser = username, draftPassword = password, draftOptions = connectionOptions, draftUpdate = updateCredentials
                    do {
                    let data = try await model.bridge.call(["proxy-parse"], input: Data(draftEndpoint.utf8))
                    let parsed = try JSONDecoder().decode(ParsedProxy.self, from: data)
                    guard current == revision && !parsing else { return }
                    if draftUpdate {
                        let check = ConnectionValidation(endpoint: parsed.endpoint, credentials: ProxyCredentials(username: draftUser, password: draftPassword, options: draftOptions))
                        _ = try await model.bridge.call(["proxy-validate"], input: JSONEncoder().encode(check))
                        guard current == revision && !parsing else { return }
                    }
                    profile.endpoint = parsed.endpoint
                    if ConnectionAcceptance.enabled { ConnectionAcceptance.phase = "form-persist" }
                    if await model.saveProfile(profile, updateCredentials: draftUpdate, username: draftUser, password: draftPassword, options: draftOptions, expectedRevision: expectedRevision) { password = ""; connectionOptions = ""; if ConnectionAcceptance.enabled { model.profileSmokeStage = 1 }; dismiss() }
                } catch { parseError = "Проверьте схему, адрес и порт. Реквизиты не сохранены." } } }
                .buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction).accessibilityIdentifier("profile-save").disabled(profile.name.isEmpty || host.isEmpty || port.isEmpty || model.busy || parsing || saving || parseError != nil || !model.profileSaveAvailable)
            }
        }.padding(24).frame(width: 560).interactiveDismissDisabled(saving)
        .task {
            expectedRevision = model.profileRevision
            if let draft = model.pendingProfileDraft {
                profile = draft.profile; expectedRevision = draft.revision
                do {
                    let data = try await model.bridge.call(["proxy-parse"], input: Data(profile.endpoint.utf8))
                    let parsed = try JSONDecoder().decode(ParsedProxy.self, from: data)
                    scheme = parsed.scheme; host = parsed.host; port = parsed.port
                    username = draft.credentials?.username ?? ""; password = draft.credentials?.password ?? ""; connectionOptions = draft.credentials?.options ?? ""
                    updateCredentials = draft.credentials != nil
                } catch { parseError = "Не удалось прочитать черновик" }
                return
            }
            if smokeEnabled && model.profileSmokeStage == 0 { await smokeNew(); return }
            guard !profile.endpoint.isEmpty else { return }
            let current = revision
            do {
                let data = try await model.bridge.call(["proxy-parse"], input: Data(profile.endpoint.utf8))
                let parsed = try JSONDecoder().decode(ParsedProxy.self, from: data)
                guard revision == current else { return }
                scheme = parsed.scheme; host = parsed.host; port = parsed.port
                do {
                    let secret = try await model.bridge.call(["secret", "get", profile.id])
                    let credentials = try JSONDecoder().decode(ProxyCredentials.self, from: secret)
                    guard revision == current else { return }
                    username = credentials.username; password = credentials.password; connectionOptions = credentials.options ?? ""
                } catch { parseError = "Реквизиты недоступны или привязаны к другому адресу. Введите заново при необходимости." }
            } catch { parseError = "Не удалось прочитать профиль" }
            if smokeEnabled && model.profileSmokeStage == 2 { await smokeReopen() }
        }
    }
    private var smokeEnabled: Bool {
        let env = ProcessInfo.processInfo.environment
        return env["AGENTPROXY_DEV_SMOKE"] == "1" && env["AGENTPROXY_DEV_SMOKE_PROFILE"] == "1" && model.bridge.dataDirectory.path.contains("smoke")
    }
    private func waitSmoke(_ condition: () -> Bool) async throws {
        for _ in 0..<100 { if condition() { return }; try await Task.sleep(for: .milliseconds(40)) }
        throw CLIError(message: "Profile editor smoke failed")
    }
    private func smokeNew() async {
        do {
            if ConnectionAcceptance.enabled {
                try await waitSmoke { model.connectionEngine != nil }
                guard model.connectionEngine?.state == "missing", let source = ProcessInfo.processInfo.environment["AGENTPROXY_DEV_ACCEPTANCE_ENGINE"], let port = ProcessInfo.processInfo.environment["AGENTPROXY_DEV_ACCEPTANCE_PORT"] else { throw CLIError(message:"isolated engine precondition failed") }
                try await model.addConnectionEngine(URL(fileURLWithPath:source))
                guard model.connectionEngine?.state == "ready" else { throw CLIError(message:"engine not ready") }
                paste("vless://00112233-4455-6677-8899-aabbccddeeff@127.0.0.1:\(port)?type=tcp&security=none")
                try await waitSmoke { username == "00112233-4455-6677-8899-aabbccddeeff" && !parsing && scheme == "vless" }
                try await Task.sleep(for:.milliseconds(200))
                try ConnectionAcceptance.capture("macos-editor",editor:true)
                guard ConnectionAcceptance.pressSave() else { throw CLIError(message:"real save button unavailable") }
                return
            }
            paste("socks5://u%2540:p%3A%40%252F@[::1]:1080")
            try await waitSmoke { username == "u%40" && password == "p:@%2F" && host == "::1" && scheme == "socks5" }
            paste("https://other%3Auser:p%2Fss@proxy.example:443")
            try await waitSmoke { username == "other:user" && password == "p/ss" && host == "proxy.example" }
            serverChanged(); host = "changed.example"
            guard username.isEmpty && password.isEmpty else { throw CLIError(message: "credentials transferred") }
            paste("https://sensitive:bad@proxy.example:99999")
            try await waitSmoke { parseError != nil && username.isEmpty && password.isEmpty }
            paste("https://proxy.example:443")
            try await waitSmoke { parseError == nil && host == "proxy.example" && username.isEmpty && password.isEmpty }
            paste("https://other%3Auser:p%2Fss@proxy.example:443")
            try await waitSmoke { username == "other:user" && password == "p/ss" }
            if ProcessInfo.processInfo.environment["AGENTPROXY_DEV_SMOKE_LINK"] == "1" {
                paste("vless://00112233-4455-6677-8899-aabbccddeeff@127.0.0.1:443?security=tls&type=ws&path=%2Fsynthetic")
                try await waitSmoke { scheme == "vless" && username == "00112233-4455-6677-8899-aabbccddeeff" && connectionOptions.contains("type=ws") }
            }
            profile.endpoint = endpoint
            guard await model.saveProfile(profile, updateCredentials: true, username: username, password: password, options: connectionOptions) else { throw CLIError(message: "save failed") }
            model.profileSmokeStage = 1; dismiss()
        } catch { await finishSmoke(failed: true) }
    }
    private func smokeReopen() async {
        if ConnectionAcceptance.enabled {
            try? await waitSmoke { model.connectionEngine != nil }
            let success = username == "00112233-4455-6677-8899-aabbccddeeff" && password.isEmpty && scheme == "vless" && connectionOptions.contains("type=tcp") && model.connectionEngine?.state == "ready"
            serverChanged(); port = "444"
            model.profileSmokeFailed = model.profileSmokeFailed || !success || !username.isEmpty || !connectionOptions.isEmpty
            model.profileSmokeDone = true; password = ""; dismiss(); return
        }
        let link = ProcessInfo.processInfo.environment["AGENTPROXY_DEV_SMOKE_LINK"] == "1"
        let success = link ? username == "00112233-4455-6677-8899-aabbccddeeff" && password.isEmpty && host == "127.0.0.1" && scheme == "vless" && connectionOptions.contains("type=ws") : username == "other:user" && password == "p/ss" && host == "proxy.example" && scheme == "https"
        serverChanged(); port = "444"
        await finishSmoke(failed: !success || !username.isEmpty || !password.isEmpty || !connectionOptions.isEmpty)
    }
    private func finishSmoke(failed: Bool) async {
        _ = try? await model.bridge.call(["secret", "delete", profile.id])
        var config = model.config; config.profiles.removeAll { $0.id == profile.id }
        do { try await model.save(config) } catch { model.profileSmokeFailed = true }
        model.profileSmokeFailed = model.profileSmokeFailed || failed
        model.profileSmokeDone = true; password = ""; dismiss()
    }
}
struct UsageView: View {
    @EnvironmentObject var model: AppModel
    @State private var filter = "all"
    var rows: [UsageRow] { (model.snapshot?.usage ?? []).filter { filter == "all" || $0.agent == filter } }
    var body: some View {
        PageTitle(title: "Использование токенов", subtitle: "Локальные счётчики по агентам и моделям. Это наблюдаемое использование, а не счёт провайдера.")
        Picker("Агент", selection: $filter) { Text("Все агенты").tag("all"); ForEach(model.config.agents) { Text($0.name).tag($0.id) } }.pickerStyle(.segmented)
        if rows.isEmpty { ContentUnavailableView("Данные пока неизвестны", systemImage: "chart.bar.xaxis", description: Text("События usage ещё не поступали. Отсутствие событий не означает нулевой расход.")) }
        ForEach(rows) { row in
            Surface {
                HStack { Label(row.agent, systemImage: "terminal").font(.headline); Text(row.model == "unknown" ? "Модель неизвестна" : row.model).foregroundStyle(.secondary); Spacer(); Text(row.source).font(.caption).foregroundStyle(.secondary) }
                HStack(spacing: 24) { token("Вход", row.counts.input, known: row.available?.contains("input") == true); token("Выход", row.counts.output, known: row.available?.contains("output") == true); token("Кэш · чтение", row.counts.cached, known: row.available?.contains("cached") == true); token("Кэш · запись", row.counts.cacheWrite, known: row.available?.contains("cacheWrite") == true); token("Рассуждения", row.counts.reasoning, known: row.available?.contains("reasoning") == true) }
                Text("Последнее событие: \(row.updated)").font(.caption).foregroundStyle(.secondary)
            }
        }
        Surface { Label("Источники данных", systemImage: "arrow.down.doc").font(.headline); Text("Claude Code: только OTEL-метрики, автоматически для управляемых запусков. Codex: JSON-счётчики app-server и codex exec. Antigravity: итоговые usage-события headless JSON.").foregroundStyle(.secondary); Text("Для JSON-потока запускайте CLI с --usage-stream или импортируйте поток через usage import. Накопительные счётчики дедуплицируются. Модель без явного поля отмечается неизвестной.").font(.callout).foregroundStyle(.secondary); Text("На главной — расход по сохранённой статистике без календарного периода. Кэш Claude OTEL не входит во входные токены и учитывается дополнительно. Для Codex и agy кэш и рассуждения повторно не прибавляются.").font(.caption).foregroundStyle(.secondary) }
    }
    func token(_ title: String, _ value: Int64, known: Bool) -> some View { VStack(alignment: .leading, spacing: 6) { Text(known ? value.formatted() : "—").font(.title3.monospacedDigit().weight(.medium)); Text(title).font(.caption).foregroundStyle(.secondary) }.frame(maxWidth: .infinity, alignment: .leading) }
}
struct ProtectionView: View {
    @EnvironmentObject var model: AppModel
    var body: some View {
        PageTitle(title: "Проверяемая защита", subtitle: "Выбирайте уровень защиты осознанно. Ошибка прокси никогда не включает прямой маршрут в локальном брокере.")
        Surface { Label("Sandbox дерева процессов", systemImage: "lock.shield.fill").font(.title3.weight(.semibold)).foregroundStyle(accent); Text("Агент и его дочерние процессы подключаются через AgentProxy. Исключения задаются в разделе «Прокси». Доступ к локальным TCP-портам и Unix-сокетам можно отключить по отдельности. UDP заблокирован."); Button("Проверить на этом Mac", systemImage: "checkmark.shield") { Task { await model.diagnose() } }.disabled(model.busy); if let diagnostics = model.diagnostics { Text(diagnostics).font(.system(.callout, design: .monospaced)).textSelection(.enabled) } }
        Surface { Label("Строгая системная изоляция недоступна", systemImage: "lock.trianglebadge.exclamationmark").font(.title3.weight(.semibold)).foregroundStyle(.orange); Text("Network Extension не активирован. Строгий режим блокирует запуск до появления подписанного компонента и подтверждённой политики. Его исходник и правила подготовлены для следующего этапа.") }
        Surface { Label("Границы защиты", systemImage: "info.circle").font(.headline); Text("Sandbox ограничивает сеть дерева процессов, но не является защитой от враждебного кода с доступом к локальным IPC, файлам и другим приложениям того же пользователя. Запуск через существующий внешний процесс может выйти за дерево."); Text("DNS через системный резолвер/XPC требует отдельной системной политики; UDP запрещён. Команды ssh и Git по SSH используют исключения прокси. QUIC и локальные сервисы с собственными слушающими портами могут не работать. Доступность API зависит от выбранного прокси.").foregroundStyle(.secondary); Text("Режим «Только API» задаёт прокси окружением и не изолирует дочерние команды. При недоступном Sandbox автоматического перехода в этот режим нет.").font(.callout).foregroundStyle(.secondary) }
    }
}
