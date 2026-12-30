import SwiftUI
import UniformTypeIdentifiers

/// List and card. Native List and Form scroll by themselves, so the section is not inside the common ScrollView.
struct AddonsView: View {
    @EnvironmentObject var model: AppModel
    @State private var adding = false
    var body: some View {
        Group {
            if let id = model.addonOpen { AddonCard(id: id).id(id) } else { AddonList(adding: $adding) }
        }
        .toolbar {
            if model.addonOpen != nil {
                ToolbarItem(placement: .navigation) {
                    Button { model.openAddons() } label: { Label("К списку дополнений", systemImage: "chevron.left") }
                        .help("К списку дополнений · ⌘[").keyboardShortcut("[")
                }
            }
        }
        .sheet(isPresented: $adding) { AddonSourceSheet(updating: nil) }
        .tint(nil as Color?) // системный акцент
        .task(id: model.running && model.addonsSupported) {
            while !Task.isCancelled {
                if !model.busy { await model.loadAddons() }
                try? await Task.sleep(for: .seconds(5))
            }
        }
    }
}

struct AddonList: View {
    @EnvironmentObject var model: AppModel
    @Binding var adding: Bool
    private var failure: String? { if case .failed(let text) = model.addonsState { text } else { nil } }
    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            HStack(alignment: .top) {
                PageTitle(title: "Дополнения", subtitle: "Серверы MCP, хуки и навыки для Claude Code и Codex. В Antigravity дополнения не подключаются.")
                Spacer()
                Button("Добавить из Git…", systemImage: "plus") { adding = true }.buttonStyle(.borderedProminent)
                    .disabled(!model.running || !model.addonsSupported || model.busy)
            }
            content.frame(maxWidth: .infinity, maxHeight: .infinity)
        }.padding(30).frame(maxWidth: 1050, maxHeight: .infinity, alignment: .topLeading)
            // Без прокрутки снаружи заголовок, измеренный при нулевой ширине, растянул бы окно.
            .frame(minWidth: 0, maxWidth: .infinity, minHeight: 0)
    }
    @ViewBuilder private var content: some View {
        if !model.running {
            ContentUnavailableView { Label("AgentProxy остановлен", systemImage: "pause.circle") } description: { Text("Запустите AgentProxy, чтобы увидеть дополнения.") } actions: { Button("Запустить AgentProxy") { Task { await model.start() } }.disabled(model.busy) }
        } else if !model.addonsSupported {
            ContentUnavailableView("Служба AgentProxy не поддерживает дополнения", systemImage: "arrow.clockwise.circle", description: Text("Сейчас работает служба от старой сборки. Завершите сессии агентов, затем остановите и снова запустите AgentProxy кнопкой на панели инструментов. AgentProxy не делает этого сам: остановка обрывает открытые сессии."))
        } else if model.addons.isEmpty {
            if let failure {
                ContentUnavailableView { Label("Список дополнений не загрузился", systemImage: "exclamationmark.triangle") } description: { Text(failure).textSelection(.enabled) } actions: { Button("Повторить") { Task { await model.loadAddons() } } }
            } else if model.addonsState == .unknown {
                ProgressView("Загружаем дополнения…")
            } else {
                ContentUnavailableView("Дополнений пока нет", systemImage: "puzzlepiece.extension", description: Text("Укажите репозиторий Git. Перед установкой вы увидите команды, серверы MCP, навыки и нужные ключи."))
            }
        } else {
            VStack(alignment: .leading, spacing: 10) {
                if let failure { Label("Показан прежний список. \(failure)", systemImage: "exclamationmark.triangle").font(.callout).foregroundStyle(.orange).textSelection(.enabled) }
                List {
                    // Встроенные дополнения получат свой раздел над этим.
                    Section("Из Git") { ForEach(model.addons) { AddonRow(addon: $0) } }
                }.listStyle(.inset)
                Text("Изменения действуют на новые запуски. Открытые сессии сохраняют свою версию.").font(.callout).foregroundStyle(.secondary)
            }
        }
    }
}

struct AddonRow: View {
    @EnvironmentObject var model: AppModel
    let addon: Addon
    private var state: String { addon.needsAttention ? "Требует внимания" : addon.enabled ? "Включено" : "Выключено" }
    var body: some View {
        HStack(spacing: 14) {
            Button { model.openAddon(addon.id) } label: {
                VStack(alignment: .leading, spacing: 4) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text(addon.name).font(.headline).lineLimit(1).truncationMode(.middle)
                        if let version = addon.spec.version, !version.isEmpty { Text(version).foregroundStyle(.secondary).lineLimit(1) }
                    }
                    HStack(spacing: 5) {
                        if addon.needsAttention { Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange) }
                        Text("\(state) · \(addon.scope)")
                    }.font(.callout).foregroundStyle(.secondary).lineLimit(1)
                    Text(addon.url).font(.caption).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                }.frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
            }.buttonStyle(.plain).help("\(addon.name) · \(addon.url)")
                .accessibilityLabel("\(addon.name), версия \(addon.spec.version ?? "не указана"), \(state), \(addon.scope)").accessibilityHint("Открывает карточку дополнения")
            Toggle("Включить \(addon.name)", isOn: Binding(get: { addon.enabled }, set: { on in Task { await model.setAddonEnabled(addon, on) } }))
                .toggleStyle(.switch).labelsHidden().disabled(model.busy || !model.running)
            Button { model.openAddon(addon.id) } label: { Image(systemName: "chevron.right").foregroundStyle(.secondary) }
                .buttonStyle(.plain).accessibilityHidden(true)
        }.padding(.vertical, 6)
    }
}

/// One component with its command in full: this is what the user agrees to run.
struct AddonComponentRow: View {
    let item: AddonComponent
    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(alignment: .firstTextBaseline) {
                Text(item.kindTitle.isEmpty ? item.title : "\(item.kindTitle) · \(item.title)").fontWeight(.medium)
                Spacer()
                Text(addonAgents(item.agents)).font(.caption).foregroundStyle(.secondary)
            }
            if let detail = item.detail, !detail.isEmpty {
                Text(detail).font(item.kind == "skill" ? .callout : .callout.monospaced()).foregroundStyle(.secondary)
            }
            if item.unpinned == true {
                Label("При запуске загружает код из реестра пакетов или сети, а не из закреплённого коммита. Этот код может измениться без вашего подтверждения.", systemImage: "exclamationmark.triangle").font(.callout).foregroundStyle(.orange)
            }
        }.textSelection(.enabled).fixedSize(horizontal: false, vertical: true).accessibilityElement(children: .combine)
    }
}
struct AddonComponentSection: View {
    let title: String
    let items: [AddonComponent]
    var body: some View { Section(title) { ForEach(items, id: \.fact) { AddonComponentRow(item: $0) } } }
}
private struct AddonSourceRows: View {
    let url: String; let ref: String?; let path: String?; let version: String?; let commit: String; let license: String?
    var body: some View {
        row("Репозиторий", url)
        row("Версия", version?.isEmpty == false ? version! : "не указана")
        row("Ветка, тег или коммит", ref?.isEmpty == false ? ref! : "основная ветка")
        if let path, !path.isEmpty { row("Каталог", path) }
        row("Коммит", commit)
        if let license, !license.isEmpty { row("Лицензия", license) }
    }
    private func row(_ title: String, _ value: String) -> some View {
        LabeledContent(title) { Text(value).textSelection(.enabled).multilineTextAlignment(.trailing) }
    }
}

/// Add and update share the way from the source to an explicit confirmation.
struct AddonSourceSheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    let updating: Addon?
    @State private var ref = ""
    @State var preview: AddonPreview?
    @State var failure: String?
    @State private var consent = false
    @State private var download: Task<Void, Never>?
    @State private var saving = false

    private var installed: Addon? { preview.flatMap { shown in model.addons.first { $0.id == shown.id } } }
    private var unchanged: Bool { preview != nil && preview?.digest == installed?.digest }
    private var title: String {
        guard let preview else { return updating.map { "Обновление \($0.name)" } ?? "Добавить дополнение из Git" }
        return unchanged ? "Новой версии нет" : preview.isUpdate ? "Проверка обновления \(preview.id)" : "Проверка перед установкой \(preview.id)"
    }
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title).font(.title2.weight(.bold)).lineLimit(2).padding([.horizontal, .top], 24).accessibilityAddTraits(.isHeader)
            Form { if let preview { review(preview) } else { source } }.formStyle(.grouped).disabled(saving)
            if let failure { Text(failure).font(.callout).foregroundStyle(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true).padding(.horizontal, 24).padding(.bottom, 10) }
            buttons.padding([.horizontal, .bottom], 24).padding(.top, 8)
        }
        .frame(width: 640, height: preview == nil || unchanged ? 420 : 640)
        .interactiveDismissDisabled(saving || download != nil)
        .onAppear { if let updating, preview == nil, failure == nil { ref = updating.ref ?? ""; load() } }
        .onDisappear { download?.cancel() }
    }
    @ViewBuilder private var source: some View {
        Section {
            if updating == nil {
                TextField("Адрес Git", text: $model.addonDraft.url, prompt: Text("https://example.org/team/addon"))
                TextField("Ветка, тег или коммит", text: $model.addonDraft.ref, prompt: Text("Основная ветка"))
                TextField("Каталог в репозитории", text: $model.addonDraft.path, prompt: Text("Необязательно"))
            } else {
                TextField("Ветка, тег или коммит", text: $ref, prompt: Text("Как у установленной версии"))
            }
        } footer: {
            Text(updating == nil ? "Подходят адреса https://, ssh://, git@host:path и file:// без пароля и токена. Файлы скачивает Git с вашими настройками доступа, мимо профилей AgentProxy. Ничего не запускается и не устанавливается."
                : "Скачанная версия сначала откроется для проверки. До подтверждения работает установленная.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
        }.disabled(download != nil)
        if download != nil { HStack(spacing: 10) { ProgressView().controlSize(.small); Text("Скачиваем и читаем состав…") }.accessibilityElement(children: .combine) }
    }
    @ViewBuilder private func review(_ preview: AddonPreview) -> some View {
        if unchanged {
            Section { Text("Установлена та же версия, коммит \(preview.commit).").textSelection(.enabled) }
        } else {
            Section("Источник") {
                AddonSourceRows(url: preview.url, ref: preview.ref, path: preview.path, version: preview.version, commit: preview.commit, license: preview.license)
                if let text = preview.description, !text.isEmpty { Text(text).foregroundStyle(.secondary) }
            }
            if preview.isUpdate { changes(preview) }
            Section("Риски") {
                Label(preview.risk, systemImage: "exclamationmark.triangle").foregroundStyle(.orange)
                if preview.components.contains(where: { $0.unpinned == true }) {
                    Text("Часть команд загружает пакеты из реестра или сети. Закреплённый коммит на них не распространяется. Такие команды отмечены ниже.")
                }
                Text("Команды внутри скриптов дополнения AgentProxy не разбирает.")
                if preview.components.contains(where: { $0.kind == "mcp" }) {
                    Text("Сервер MCP, который открывает свой входящий порт, может не работать в Sandbox на Mac.")
                }
                ForEach(preview.warnings ?? [], id: \.self) { Label($0, systemImage: "info.circle").textSelection(.enabled) }
            }
            if preview.components.isEmpty { Section(preview.isUpdate ? "Состав новой версии" : "Состав") { Text("Хуков, серверов MCP и навыков нет.") } }
            else { AddonComponentSection(title: preview.isUpdate ? "Состав новой версии" : "Что получат агенты", items: preview.components) }
            Section("Ключи") {
                ForEach(preview.keys ?? [], id: \.name) { key in
                    LabeledContent(key.name) { Text(key.required ? "Нужен" : "Необязательный") }
                    if let text = key.description, !text.isEmpty { Text(text).font(.callout).foregroundStyle(.secondary) }
                }
                Text((preview.keys ?? []).isEmpty ? "Дополнение не просит ключей." : "Значения задаются после установки в карточке дополнения.").font(.callout).foregroundStyle(.secondary)
            }
            Section {
                Toggle("Я проверил состав и риски этой версии", isOn: $consent)
            } footer: {
                Text(preview.isUpdate ? "До подтверждения работает прежняя версия. Включённость, агенты и папки сохранятся." : "После установки дополнение выключено. Включить его нужно отдельно.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }
    @ViewBuilder private func changes(_ preview: AddonPreview) -> some View {
        let was = preview.was(installed), becomes = preview.becomes
        if was.isEmpty && becomes.isEmpty {
            Section("Команды") { Text("Хуки, серверы MCP и навыки те же. Скрипт за прежней командой мог измениться, поэтому просмотрите файлы.") }
        } else {
            Section("Было") {
                version(installed?.spec.version, preview.previousCommit ?? "")
                if was.isEmpty { Text("Ничего не удалено и не заменено.").foregroundStyle(.secondary) }
                ForEach(was, id: \.fact) { AddonComponentRow(item: $0) }
            }
            Section("Станет") {
                version(preview.version, preview.commit)
                if becomes.isEmpty { Text("Ничего не добавлено.").foregroundStyle(.secondary) }
                ForEach(becomes, id: \.fact) { AddonComponentRow(item: $0) }
            }
        }
        let files = preview.files ?? []
        Section("Изменённые файлы: \(files.count)") {
            if files.isEmpty { Text("Файлы не изменились.").foregroundStyle(.secondary) }
            else if files.count <= 12 { fileRows(files) }
            else { ScrollView { LazyVStack(alignment: .leading, spacing: 6) { fileRows(files) } }.frame(height: 200) }
        }
    }
    private func version(_ version: String?, _ commit: String) -> some View {
        LabeledContent("Версия \(version?.isEmpty == false ? version! : "не указана")") { Text(commit).font(.callout.monospaced()).textSelection(.enabled) }
    }
    private func fileRows(_ files: [String]) -> some View {
        ForEach(files, id: \.self) { line in
            let kind = switch line.first { case "+": "Добавлен"; case "-": "Удалён"; default: "Изменён" }
            HStack(alignment: .firstTextBaseline) { Text(kind).foregroundStyle(.secondary).frame(width: 80, alignment: .leading); Text(String(line.dropFirst(2))).font(.callout.monospaced()).textSelection(.enabled) }.accessibilityElement(children: .combine)
        }
    }
    @ViewBuilder private var buttons: some View {
        HStack {
            if let preview {
                Button(unchanged ? "Выбрать другую версию" : "Назад") { self.preview = nil; consent = false; failure = nil }
                // `discard` only ever removes a download, but offer it where nothing is installed yet.
                if !preview.isUpdate { Button("Удалить скачанное") { finish { try await model.discardAddon(preview) } } }
                Spacer()
                Button(unchanged ? "Закрыть" : "Отмена") { dismiss() }.keyboardShortcut(.cancelAction)
                if !unchanged {
                    Button(preview.isUpdate ? "Обновить до этой версии" : "Установить эту версию") {
                        finish { try await model.confirmAddon(preview); model.addonDraft = AddonDraft(); model.openAddon(preview.id) }
                    }.buttonStyle(.borderedProminent).disabled(!consent)
                }
            } else {
                Spacer()
                Button("Отмена") { if download != nil { download?.cancel() } else { dismiss() } }.keyboardShortcut(.cancelAction)
                Button("Скачать и проверить") { load() }.buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction)
                    .disabled(download != nil || updating == nil && model.addonDraft.url.trimmingCharacters(in: .whitespaces).isEmpty)
            }
        }.disabled(saving)
    }
    private func load() {
        guard download == nil else { return }
        failure = nil; consent = false
        download = Task {
            defer { download = nil }
            do {
                let found = if let updating { try await model.previewAddonUpdate(updating.id, ref: ref) } else { try await model.previewAddon(model.addonDraft) }
                await model.loadAddons()
                if !Task.isCancelled { preview = found }
            } catch { if !Task.isCancelled { failure = error.localizedDescription } }
        }
    }
    private func finish(_ work: @escaping () async throws -> Void) {
        saving = true; failure = nil
        Task {
            defer { saving = false }
            do { try await work(); dismiss() } catch { failure = error.localizedDescription }
        }
    }
}

struct AddonCard: View {
    @EnvironmentObject var model: AppModel
    let id: String
    @State private var updating = false
    @State private var removing = false
    @State private var editingKey: AddonKey?
    @State private var deletingKey: AddonKey?
    var body: some View {
        if let addon = model.addons.first(where: { $0.id == id }) { card(addon) }
        else { ContentUnavailableView("Дополнение не установлено", systemImage: "puzzlepiece.extension", description: Text("Возможно, его удалили из терминала.")) }
    }
    private func card(_ addon: Addon) -> some View {
        Form {
            Section {
                VStack(alignment: .leading, spacing: 6) {
                    Text(addon.name).font(.title.weight(.bold)).textSelection(.enabled).accessibilityAddTraits(.isHeader)
                    Text("\(addon.enabled ? "Включено" : "Выключено") · \(addon.scope)").foregroundStyle(.secondary)
                    if let text = addon.spec.description, !text.isEmpty { Text(text) }
                }
                AddonSourceRows(url: addon.url, ref: addon.ref, path: addon.path, version: addon.spec.version, commit: addon.commit, license: addon.spec.license)
                Button("Проверить обновление…") { updating = true }
            }
            attention(addon)
            AddonScopeSection(addon: addon).id(AddonScopeSection.Saved(addon))
            projectCommands(addon)
            keys(addon)
            if addon.components.isEmpty { Section("Состав") { Text("Хуков, серверов MCP и навыков нет.") } }
            else { AddonComponentSection(title: "Состав", items: addon.components) }
            if let warnings = addon.spec.warnings, !warnings.isEmpty {
                Section("Что не подключится и другие ограничения") { ForEach(warnings, id: \.self) { Text($0).textSelection(.enabled) } }
            }
            Section {
                Button("Удалить дополнение…", role: .destructive) { removing = true }
            } footer: {
                Text("Чтобы временно не подключать дополнение, выключите его: ключи и данные останутся.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .formStyle(.grouped).disabled(model.busy || !model.running)
        .sheet(isPresented: $updating) { AddonSourceSheet(updating: addon) }
        .sheet(item: $editingKey) { AddonKeySheet(addon: addon, key: $0) }
        .confirmationDialog("Удалить «\(addon.name)»?", isPresented: $removing, titleVisibility: .visible) {
            Button("Удалить вместе с ключами и данными", role: .destructive) { Task { await model.action { try await model.removeAddon(addon.id) } } }
            Button("Отмена", role: .cancel) {}
        } message: { Text("Новые запуски его не получат. Открытые сессии доработают со своей версией, но сохранённые данные дополнения исчезнут сразу.") }
        .confirmationDialog("Удалить ключ \(deletingKey?.name ?? "")?", isPresented: Binding(get: { deletingKey != nil }, set: { if !$0 { deletingKey = nil } }), titleVisibility: .visible, presenting: deletingKey) { key in
            Button("Удалить ключ", role: .destructive) { Task { await model.action { try await model.deleteAddonKey(addon.id, key.name) } } }
            Button("Отмена", role: .cancel) {}
        } message: { _ in Text("Значение исчезнет из защищённого хранилища. Новые запуски его не получат.") }
    }
    @ViewBuilder private func attention(_ addon: Addon) -> some View {
        if !addon.problems.isEmpty {
            Section("Требует внимания") {
                ForEach(addon.problems, id: \.self) { problem in
                    Label { VStack(alignment: .leading, spacing: 3) { Text(problem.title).fontWeight(.medium); Text(problem.advice).foregroundStyle(.secondary) } } icon: { Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange) }
                        .fixedSize(horizontal: false, vertical: true).accessibilityElement(children: .combine)
                }
            }
        }
        if let errors = addon.errors, !errors.isEmpty {
            Section {
                ForEach(errors.reversed(), id: \.self) { error in
                    VStack(alignment: .leading, spacing: 3) { Text(error.date).font(.caption).foregroundStyle(.secondary); Text(error.message).font(.callout.monospaced()).textSelection(.enabled) }.fixedSize(horizontal: false, vertical: true).accessibilityElement(children: .combine)
                }
            } header: { Text("Последние ошибки") } footer: {
                Text("Ошибка дополнения не мешает агенту запуститься. Проверьте ключи и программы из раздела «Состав», затем откройте новую сессию. Если ошибка в самом дополнении, обновите или выключите его. Записи хранятся до обновления.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }
    @ViewBuilder private func projectCommands(_ addon: Addon) -> some View {
        if addon.enabled, let projects = addon.projects, !projects.isEmpty {
            Section {
                // Плоский список: во вложенном ForEach форма повторяла строки первой папки.
                ForEach(projects.flatMap { project in addon.agents.map { [project, $0] } }, id: \.self) { pair in
                    let project = pair[0], agent = pair[1]
                    HStack {
                        Text("cd \(CLIBridge.shellQuote(project)) && \(AppIdentity.cliName) \(agent)").font(.callout.monospaced()).textSelection(.enabled)
                        Spacer()
                        Button("Скопировать") {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(model.bridge.terminalCommand(agent: agent, project: project), forType: .string)
                            model.notice = "Команда для \(addonAgents([agent])) скопирована"
                        }.accessibilityLabel("Скопировать команду для \(addonAgents([agent])) в папке \(project)")
                    }
                }
            } header: { Text("Запуск в выбранной папке") } footer: {
                Text("Кнопка «Открыть» не выбирает рабочую папку. Чтобы дополнение подключилось, выполните команду в терминале. При копировании подставится полный путь к AgentProxy.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }
    private func keys(_ addon: Addon) -> some View {
        Section {
            if addon.keys.isEmpty { Text("Дополнение не просит ключей.").foregroundStyle(.secondary) }
            ForEach(addon.keys, id: \.name) { key in
                let set = addon.isSet(key)
                HStack {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(key.name).font(.body.monospaced()).lineLimit(1).truncationMode(.middle).help(key.name)
                        Text(set ? "Задан" : key.required ? "Не задан, нужен для работы" : "Не задан, необязательный").font(.callout).foregroundStyle(!set && key.required ? .orange : .secondary)
                        if let text = key.description, !text.isEmpty { Text(text).font(.callout).foregroundStyle(.secondary) }
                    }.accessibilityElement(children: .combine)
                    Spacer()
                    Button(set ? "Заменить…" : "Задать…") { editingKey = key }.accessibilityLabel("\(set ? "Заменить" : "Задать") ключ \(key.name)")
                    if set { Button("Удалить…", role: .destructive) { deletingKey = key }.accessibilityLabel("Удалить ключ \(key.name)") }
                }
            }
        } header: { Text("Ключи") } footer: {
            Text("Значения хранятся в Keychain и здесь не показываются.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}
extension AddonKey: Identifiable { var id: String { name } }

/// Edits a copy: nothing changes until «Включить» or «Сохранить».
struct AddonScopeSection: View {
    /// A new saved scope recreates the section, so the copy never hides it.
    struct Saved: Hashable { let agents: [String]; let projects: [String]; let enabled: Bool; init(_ a: Addon) { agents = a.agents; projects = a.projects ?? []; enabled = a.enabled } }
    @EnvironmentObject var model: AppModel
    let addon: Addon
    @State private var agents: Set<String>
    @State private var everywhere: Bool
    @State private var folders: [String]
    @State private var chosen: Set<String>
    @State private var picking = false
    init(addon: Addon) {
        self.addon = addon
        let projects = addon.projects ?? []
        _agents = State(initialValue: Set(addon.agents)); _everywhere = State(initialValue: projects.isEmpty)
        _folders = State(initialValue: projects); _chosen = State(initialValue: Set(projects))
    }
    private var selectedAgents: [String] { addonAgentIDs.filter(agents.contains) }
    private var selectedFolders: [String]? { everywhere ? nil : folders.filter(chosen.contains) }
    private var valid: Bool { !agents.isEmpty && selectedFolders?.isEmpty != true }
    private var changed: Bool { selectedAgents != addonAgentIDs.filter(addon.agents.contains) || (selectedFolders ?? []) != (addon.projects ?? []) }
    var body: some View {
        Section {
            ForEach(addonAgentIDs, id: \.self) { agent in
                Toggle(isOn: member(agent, $agents)) {
                    Text(addonAgents([agent]))
                    if !addon.components.contains(where: { $0.agents.contains(agent) }) { Text("В этой версии для \(addonAgents([agent])) ничего нет") }
                }.toggleStyle(.checkbox)
            }
            Picker("Где подключать", selection: $everywhere) { Text("Все проекты").tag(true); Text("Выбранные папки").tag(false) }.pickerStyle(.radioGroup)
            if !everywhere {
                ForEach(folders, id: \.self) { folder in
                    Toggle(isOn: member(folder, $chosen)) { Text(folder).lineLimit(1).truncationMode(.middle).help(folder) }.toggleStyle(.checkbox)
                }
                Button("Добавить папку…") { picking = true }
            }
            HStack {
                Button(addon.enabled ? "Сохранить" : "Включить") { Task { await model.action { try await model.enableAddon(addon.id, agents: selectedAgents, projects: selectedFolders) } } }
                    .buttonStyle(.borderedProminent).disabled(!valid || addon.enabled && !changed)
                if addon.enabled { Button("Выключить") { Task { await model.setAddonEnabled(addon, false) } } }
                if !valid { Text(agents.isEmpty ? "Выберите агента" : "Отметьте хотя бы одну папку").font(.callout).foregroundStyle(.secondary) }
            }
        } header: { Text("Подключение") } footer: {
            Text("Изменения действуют на новые запуски. Папка включает и вложенные каталоги. Antigravity дополнения не поддерживает.").font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
        }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder], allowsMultipleSelection: true) { result in
            switch result {
            case .success(let urls): for path in urls.map(\.path) { if !folders.contains(path) { folders.append(path) }; chosen.insert(path) }
            case .failure(let error): model.error = "Не удалось выбрать папку: \(error.localizedDescription)"
            }
        }
    }
    private func member(_ value: String, _ set: Binding<Set<String>>) -> Binding<Bool> {
        Binding(get: { set.wrappedValue.contains(value) }, set: { if $0 { set.wrappedValue.insert(value) } else { set.wrappedValue.remove(value) } })
    }
}

struct AddonKeySheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    let addon: Addon
    let key: AddonKey
    @State private var value = ""
    @State var failure: String?
    @State private var saving = false
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(addon.isSet(key) ? "Заменить ключ" : "Задать ключ").font(.title2.weight(.bold)).accessibilityAddTraits(.isHeader)
            Text(key.name).font(.body.monospaced()).textSelection(.enabled)
            if let text = key.description, !text.isEmpty { Text(text).foregroundStyle(.secondary) }
            SecureField("Значение", text: $value).textFieldStyle(.roundedBorder).accessibilityLabel("Значение ключа \(key.name)")
            Text("Значение попадёт в Keychain. Новые запуски получат его, открытые сессии — нет.").font(.callout).foregroundStyle(.secondary)
            if let failure { Text(failure).font(.callout).foregroundStyle(.red).textSelection(.enabled) }
            HStack {
                Spacer()
                if saving { ProgressView().controlSize(.small).accessibilityLabel("Сохранение") }
                Button("Отмена") { value = ""; dismiss() }.keyboardShortcut(.cancelAction)
                Button("Сохранить") { save() }.buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction).disabled(value.isEmpty)
            }
        }.padding(24).frame(width: 460).fixedSize(horizontal: false, vertical: true).disabled(saving).interactiveDismissDisabled(saving)
    }
    private func save() {
        saving = true; failure = nil
        Task {
            defer { saving = false }
            do { try await model.setAddonKey(addon.id, key.name, value: value); value = ""; dismiss() } catch { failure = error.localizedDescription }
        }
    }
}

/// Ways in from the overview and from the launch commands.
struct AddonsOverview: View {
    @EnvironmentObject var model: AppModel
    var body: some View {
        if model.running {
            HStack { Text("Дополнения").font(.title2.weight(.semibold)); Spacer(); Button("Все дополнения") { model.openAddons() } }
            ForEach(model.addons) { AddonLink(addon: $0) }
        }
    }
}
struct AddonLink: View {
    @EnvironmentObject var model: AppModel
    let addon: Addon
    var body: some View {
        Button { model.openAddon(addon.id) } label: {
            HStack {
                if addon.needsAttention { Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange) }
                Text(addon.name).lineLimit(1).truncationMode(.middle)
                Text(addon.shortState).foregroundStyle(.secondary)
                Spacer()
                Image(systemName: "chevron.right").foregroundStyle(.secondary)
            }.contentShape(Rectangle())
        }.buttonStyle(.plain).accessibilityLabel("\(addon.name), \(addon.shortState)").accessibilityHint("Открывает карточку дополнения")
    }
}
struct AddonsTerminalHint: View {
    @EnvironmentObject var model: AppModel
    var body: some View {
        let enabled = model.addons.filter(\.enabled)
        if !enabled.isEmpty {
            Text("Подключаются дополнения").font(.headline)
            ForEach(enabled) { AddonLink(addon: $0) }
            if enabled.contains(where: { $0.projects?.isEmpty == false }) {
                Text("Некоторые из них работают только в выбранных папках. Команда для папки есть в карточке дополнения.").font(.callout).foregroundStyle(.secondary)
            }
        }
    }
}
