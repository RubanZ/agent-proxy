import SwiftUI

func memoryFootnote(_ text: String) -> some View {
    Text(text).font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, alignment: .leading)
}

/// Notes and settings. List and Form scroll by themselves, as in «Дополнения».
struct MemoryView: View {
    enum Tab { case notes, settings }
    @EnvironmentObject var model: AppModel
    @State private var tab = Tab.notes
    /// Before the first launch of memory there are no stores and nothing to read.
    private var empty: Bool { model.memory.status?.stores.isEmpty == true }
    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            HStack(alignment: .top) {
                PageTitle(title: "Память", subtitle: "Общие заметки Claude Code и Codex. Найденное одним агентом доступно другому в следующей сессии.")
                Spacer()
                if let status = model.memory.status, model.running, model.memorySupported {
                    Toggle(status.enabled ? "Включена" : "Выключена", isOn: Binding(get: { status.enabled }, set: { on in Task { await model.setMemoryEnabled(on) } }))
                        .toggleStyle(.switch).disabled(model.busy || status.error != nil).accessibilityLabel("Память")
                }
            }
            content.frame(maxWidth: .infinity, maxHeight: .infinity)
        }.padding(30).frame(maxWidth: 1050, maxHeight: .infinity, alignment: .topLeading)
            .frame(minWidth: 0, maxWidth: .infinity, minHeight: 0)
            .tint(nil as Color?)
            .task(id: model.running && model.memorySupported) {
                while !Task.isCancelled {
                    if !model.busy { await model.loadMemory() }
                    try? await Task.sleep(for: .seconds(5))
                }
            }
    }
    @ViewBuilder private var content: some View {
        if !model.running {
            ContentUnavailableView { Label("AgentProxy остановлен", systemImage: "pause.circle") } description: { Text("Запустите AgentProxy, чтобы увидеть заметки.") } actions: { Button("Запустить AgentProxy") { Task { await model.start() } }.disabled(model.busy) }
        } else if !model.memorySupported {
            ContentUnavailableView("Служба AgentProxy не поддерживает память", systemImage: "arrow.clockwise.circle", description: Text("Сейчас работает служба от старой сборки. Завершите сессии агентов, затем остановите и снова запустите AgentProxy кнопкой на панели инструментов. AgentProxy не делает этого сам: остановка обрывает открытые сессии."))
        } else if model.memory.status == nil {
            if let failure = model.memory.failure {
                ContentUnavailableView { Label("Состояние памяти не загрузилось", systemImage: "exclamationmark.triangle") } description: { Text(failure).textSelection(.enabled) } actions: { Button("Повторить") { Task { await model.loadMemory() } } }
            } else { ProgressView("Загружаем память…") }
        } else {
            VStack(alignment: .leading, spacing: 14) {
                if let failure = model.memory.failure { Label("Показано прежнее состояние. \(failure)", systemImage: "exclamationmark.triangle").font(.callout).foregroundStyle(.orange).textSelection(.enabled) }
                if empty { MemorySettings() } else {
                    Picker("Раздел", selection: $tab) { Text("Заметки").tag(Tab.notes); Text("Настройки").tag(Tab.settings) }.pickerStyle(.segmented).labelsHidden().fixedSize()
                    if tab == .notes { MemoryNotes() } else { MemorySettings() }
                }
            }
        }
    }
}

struct MemoryNotes: View {
    /// A change of any of these asks for the list again.
    private struct Request: Equatable { let store: String?; let words: String; let count: Int? }
    @EnvironmentObject var model: AppModel
    @State private var opened: MemoryNote?
    @State private var removing: MemoryNote?
    @State private var sending: MemoryPublication?
    private var store: MemorySource? { model.memory.shown }
    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                TextField("Поиск заметок", text: $model.memory.query, prompt: Text("Поиск по заметкам хранилища")).textFieldStyle(.roundedBorder).frame(maxWidth: 420)
                if model.memory.sources.count > 1 {
                    Picker("Хранилище", selection: Binding(get: { store?.name ?? "" }, set: { model.chooseMemoryStore($0) })) { ForEach(model.memory.sources) { Text($0.team ? "\($0.name) (командное)" : $0.name).tag($0.name) } }.fixedSize()
                }
                Spacer()
                if let store { Text("Заметок: \(store.notes)").font(.callout).foregroundStyle(.secondary) }
            }
            if let failure = model.memory.notesFailure, model.memory.notes != nil {
                Label("Показан прежний список. \(failure)", systemImage: "exclamationmark.triangle").font(.callout).foregroundStyle(.orange).textSelection(.enabled)
            }
            list.frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .task(id: Request(store: store?.name, words: model.memory.words, count: store?.notes)) {
            try? await Task.sleep(for: .milliseconds(250)) // typing
            if !Task.isCancelled { await model.loadMemoryNotes() }
        }
        .sheet(item: $opened) { note in if let store { MemoryNoteSheet(note: note, store: store.name) } }
        .sheet(item: $sending) { MemoryPublicationSheet(publication: $0) }
        .memoryNoteRemoval($removing, store: store?.name)
    }
    @ViewBuilder private var list: some View {
        if let notes = model.memory.notes {
            if notes.isEmpty {
                if model.memory.words.isEmpty, store?.team == true {
                    ContentUnavailableView("Заметок пока нет", systemImage: "person.2", description: Text("Они появятся после синхронизации или когда вы опубликуете личную заметку."))
                } else if model.memory.words.isEmpty {
                    ContentUnavailableView("Заметок пока нет", systemImage: "note.text", description: Text(model.memory.status?.enabled == true ? "Их сохранят Claude Code и Codex, запущенные через AgentProxy." : "Память выключена. После включения заметки сохранят агенты, запущенные через AgentProxy."))
                } else {
                    ContentUnavailableView("Ничего не найдено", systemImage: "magnifyingglass", description: Text("Поиск учитывает формы слов, но не синонимы и не перевод."))
                }
            } else {
                List {
                    ForEach(notes) { note in
                        Button { opened = note } label: { row(note) }.buttonStyle(.plain)
                            .accessibilityLabel("\(note.title), \(note.byline), \(note.date)").accessibilityHint("Открывает заметку")
                            .contextMenu {
                                Button("Открыть") { opened = note }
                                if let store, let sending = model.memoryPublication(note, store: store.name) { Button(sending.retract ? "Убрать из хранилища…" : "Опубликовать…") { self.sending = sending } }
                                if store?.team != true { Button("Удалить…", role: .destructive) { removing = note } }
                            }
                    }
                    if model.memory.more { Button("Показать ещё") { Task { await model.loadMemoryNotes(more: true) } } }
                }.listStyle(.inset)
            }
        } else if let failure = model.memory.notesFailure ?? store?.error {
            ContentUnavailableView { Label("Заметки не загрузились", systemImage: "exclamationmark.triangle") } description: { Text(failure).textSelection(.enabled) } actions: { Button("Повторить") { Task { await model.loadMemoryNotes() } } }
        } else { ProgressView("Загружаем заметки…") }
    }
    private func row(_ note: MemoryNote) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(note.title).font(.headline).lineLimit(2)
            if let text = note.text, !text.isEmpty { Text(text.replacingOccurrences(of: "\n", with: " ")).font(.callout).foregroundStyle(.secondary).lineLimit(1) }
            Text("\(note.byline) · \(note.date)\(store?.team == true ? " · \(store?.name ?? "")" : "") · \(note.project)").font(.caption).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle).help(note.project)
        }.padding(.vertical, 5).frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
    }
}
private extension View {
    func memoryNoteRemoval(_ note: Binding<MemoryNote?>, store: String?, done: @escaping () -> Void = {}) -> some View {
        modifier(MemoryNoteRemoval(note: note, store: store, done: done))
    }
}
private struct MemoryNoteRemoval: ViewModifier {
    @EnvironmentObject var model: AppModel
    @Binding var note: MemoryNote?
    let store: String?
    let done: () -> Void
    func body(content: Content) -> some View {
        content.confirmationDialog("Удалить заметку?", isPresented: Binding(get: { note != nil }, set: { if !$0 { note = nil } }), titleVisibility: .visible, presenting: note) { note in
            Button("Удалить навсегда", role: .destructive) {
                Task { await model.action { if let store { try await model.removeMemoryNote(note.id, store: store) } }; if model.error == nil { done() } }
            }
            Button("Отмена", role: .cancel) {}
        } message: { Text("«\($0.title)» исчезнет из поиска и подсказок, её текст восстановить нельзя. Если она заменяла другую заметку, прежняя появится снова.") }
    }
}

struct MemoryNoteSheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @State var note: MemoryNote
    let store: String
    @State private var failure: String?
    @State private var removing: MemoryNote?
    @State private var sending: MemoryPublication?
    private var team: Bool { model.memoryTeams.contains { $0.name == store } }
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(note.title).font(.title2.weight(.bold)).textSelection(.enabled).fixedSize(horizontal: false, vertical: true).accessibilityAddTraits(.isHeader)
            Text("\(note.byline) · \(note.date)").font(.callout).foregroundStyle(.secondary)
            ScrollView { Text(note.text ?? "").textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading) }
            if let words = note.keywords, !words.isEmpty { Text("Слова для поиска: \(words.joined(separator: ", "))").font(.callout).foregroundStyle(.secondary).textSelection(.enabled) }
            if team { Text("Командное хранилище: \(store)").font(.callout).foregroundStyle(.secondary) }
            Text("Проект: \(note.project)").font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
            if let failure = failure ?? model.error { Text(failure).font(.callout).foregroundStyle(.red).textSelection(.enabled) }
            HStack {
                if let sending = model.memoryPublication(note, store: store) { Button(sending.retract ? "Убрать из хранилища…" : "Опубликовать…") { self.sending = sending } }
                if !team { Button("Удалить…", role: .destructive) { removing = note }.disabled(model.busy) }
                Spacer()
                Button("Закрыть") { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }.padding(24).frame(width: 560, height: 480)
            .task { do { note = try await model.openMemoryNote(note.id, store: store) } catch { failure = error.localizedDescription } }
            .sheet(item: $sending) { sending in MemoryPublicationSheet(publication: sending) { if sending.retract { dismiss() } } }
            .memoryNoteRemoval($removing, store: store) { dismiss() }
    }
}

struct MemorySettings: View {
    private struct Writing: Identifiable { let store: String?; let saved: MemoryWriter?; var id: String { store ?? "" } }
    @EnvironmentObject var model: AppModel
    @State private var writing: Writing?
    @State private var name = ""
    @State private var picking = false
    @State private var target = ""
    @State private var removing: MemoryStore?
    @State private var connecting = false
    var body: some View {
        if let status = model.memory.status { form(status) }
    }
    private func form(_ status: MemoryStatus) -> some View {
        Form {
            if let error = status.error { Section("Требует внимания") { Label(error, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange).textSelection(.enabled) } }
            Section("Что хранится и куда уходит") {
                Text("Заметки лежат на этом компьютере открытым текстом. Когда агент читает заметку, её текст уходит провайдеру этого агента: у Claude Code это обычно Anthropic, у Codex — OpenAI.")
                Text("Заметку с найденным паролем, ключом или ссылкой подключения AgentProxy не сохранит, но распознаёт не всё.")
                Text(status.enabled ? "Выключение действует сразу, заметки останутся на диске." : "Память выключена. Включение действует со следующего запуска агента.").foregroundStyle(.secondary)
            }.fixedSize(horizontal: false, vertical: true)
            writer(status)
            ForEach(status.stores) { store($0, status) }
            Section {
                HStack {
                    TextField("Новое хранилище", text: $name, prompt: Text("Например, work")).onSubmit(add)
                    Button("Создать", action: add).disabled(name.trimmingCharacters(in: .whitespaces).isEmpty)
                }
            } footer: { memoryFootnote("Поиск и подсказки не выходят за хранилище. Отдельное хранилище нужно, чтобы рабочие заметки не попадали в личные проекты.") }
            if model.memoryTeamSupported, !status.stores.isEmpty {
                ForEach(model.memoryTeams) { MemoryTeamSection(team: $0) }
                Section {
                    Button("Подключить командное хранилище…") { connecting = true }
                } footer: { memoryFootnote("Это закрытый репозиторий Git с заметками команды. Сами заметки туда не уходят: каждую вы публикуете отдельно, посмотрев файл.") }
                MemoryWordsSection(words: status.words ?? [])
            }
            if !status.errors.isEmpty {
                Section("Последние ошибки") {
                    ForEach(status.errors.reversed(), id: \.self) { error in
                        VStack(alignment: .leading, spacing: 3) { Text(error.date).font(.caption).foregroundStyle(.secondary); Text(error.message).font(.callout).textSelection(.enabled) }.fixedSize(horizontal: false, vertical: true).accessibilityElement(children: .combine)
                    }
                }
            }
        }
        .formStyle(.grouped).disabled(model.busy || !model.running)
        .sheet(isPresented: $connecting) { MemoryTeamSheet() }
        .sheet(item: $writing) { MemoryWriterSheet(store: $0.store, saved: $0.saved, common: status.writer) }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { result in
            switch result {
            case .success(let url): change(["folder", "bind", url.path, target])
            case .failure(let error): model.error = "Не удалось выбрать папку: \(error.localizedDescription)"
            }
        }
        .confirmationDialog("Удалить хранилище «\(removing?.name ?? "")»?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }), titleVisibility: .visible, presenting: removing) { store in
            Button("Удалить вместе с заметками", role: .destructive) { Task { await model.action { try await model.removeMemoryStore(store) } } }
            Button("Отмена", role: .cancel) {}
        } message: { Text("Заметок: \($0.notes). Восстановить их нельзя. Привязанные папки перейдут в хранилище по умолчанию.") }
    }
    private func change(_ arguments: [String]) { Task { await model.action { try await model.changeMemory(arguments) } } }
    private func add() {
        let wanted = name.trimmingCharacters(in: .whitespaces)
        guard !wanted.isEmpty, !wanted.hasPrefix("-") else { return }
        Task { await model.action { try await model.changeMemory(["store", "add", wanted]); name = "" } }
    }
    private func writerText(_ w: MemoryWriter) -> String {
        guard !w.agent.isEmpty else { return "Рабочий агент во время сессии" }
        let sessions = w.otherProviders ? "все сессии" : "только сессии \(addonAgents([w.agent]))"
        return "\(addonAgents([w.agent]))\(w.model.map { " (\($0))" } ?? "") после сессии · \(sessions) · до \(w.limit ?? 30) запусков в день"
    }
    @ViewBuilder private func writer(_ status: MemoryStatus) -> some View {
        let w = status.writer, active = ([w] + status.stores.compactMap(\.writer)).filter { !$0.agent.isEmpty }
        Section {
            LabeledContent("Кто пишет") { Text(writerText(w)) }
            ForEach(Array(Set(active.map(\.agent))).sorted(), id: \.self) { agent in
                if model.config.agents.contains(where: { $0.id == agent && $0.mode != "guarded" }) {
                    Label("Для \(addonAgents([agent])) выключен Sandbox, а отдельный агент на Mac работает только в нём. Запуски пропускаются.", systemImage: "exclamationmark.triangle").foregroundStyle(.orange)
                }
            }
            if !active.isEmpty || w.today ?? 0 > 0 {
                LabeledContent("Запусков сегодня") { Text("\(w.today ?? 0)") }
                LabeledContent("Сейчас") { Text(w.running == true ? "Обрабатывает сессию, в очереди: \(w.waiting ?? 0)" : "Ждёт конца сессии") }
            }
            Button("Изменить…") { writing = Writing(store: nil, saved: w) }
        } header: { Text("Заметки пишет") } footer: { memoryFootnote("По умолчанию заметки пишет сам рабочий агент. Отдельный агент запускается один раз после сессии и расходует лимиты подписки.") }
        if let recent = w.recent, !recent.isEmpty {
            Section("Последние сессии") {
                ForEach(Array(recent.prefix(5).enumerated()), id: \.offset) { _, event in
                    VStack(alignment: .leading, spacing: 3) {
                        Text(event.result).textSelection(.enabled)
                        Text("\(memoryDate(event.time)) · сессия \(addonAgents([event.agent])) · \(event.store)").font(.caption).foregroundStyle(.secondary)
                    }.fixedSize(horizontal: false, vertical: true).accessibilityElement(children: .combine)
                }
            }
        }
    }
    private func store(_ store: MemoryStore, _ status: MemoryStatus) -> some View {
        Section {
            if let error = store.error { Label(error, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange).textSelection(.enabled); Text(store.path).font(.callout.monospaced()).textSelection(.enabled) }
            else { LabeledContent("Заметок") { Text("\(store.notes)") } }
            ForEach(store.folders, id: \.self) { folder in
                HStack {
                    Text(folder).lineLimit(1).truncationMode(.middle).help(folder)
                    Spacer()
                    Button("Отвязать") { change(["folder", "unbind", folder]) }.accessibilityLabel("Отвязать папку \(folder)")
                }
            }
            LabeledContent("Заметки пишет") { Text(store.writer.map(writerText) ?? "Как в общих настройках") }
            HStack {
                Button("Кто пишет…") { writing = Writing(store: store.name, saved: store.writer) }.accessibilityLabel("Кто пишет заметки в \(store.name)")
                Button("Привязать папку…") { target = store.name; picking = true }
                if !store.default {
                    Button("Сделать основным") { change(["store", "default", store.name]) }
                    Button("Удалить…", role: .destructive) { removing = store }
                }
            }
        } header: { Text("Хранилище «\(store.name)»") } footer: {
            if store.default { memoryFootnote("Сюда попадают заметки проектов из папок без привязки. Чтобы удалить это хранилище, сначала сделайте основным другое.") }
        }
    }
}

/// Edits a copy: nothing changes until «Сохранить».
struct MemoryWriterSheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    let store: String?
    let saved: MemoryWriter?
    let common: MemoryWriter
    @State private var draft: MemoryWriterDraft
    @State private var consent = false
    @State private var failure: String?
    @State private var saving = false
    init(store: String?, saved: MemoryWriter?, common: MemoryWriter, agent: String? = nil) {
        self.store = store; self.saved = saved; self.common = common
        var draft = MemoryWriterDraft(saved)
        if let agent { draft.agent = agent }
        _draft = State(initialValue: draft)
    }
    private var asks: Bool { draft.needsConsent(from: saved, common: common) }
    private var changed: Bool { draft != MemoryWriterDraft(saved) }
    var body: some View {
        let used = draft.effective(common), name = addonAgents([used.agent])
        VStack(alignment: .leading, spacing: 0) {
            Text(store.map { "Кто пишет заметки в «\($0)»" } ?? "Кто пишет заметки").font(.title2.weight(.bold)).padding([.horizontal, .top], 24).accessibilityAddTraits(.isHeader)
            Form {
                Section {
                    Picker("Кто пишет", selection: $draft.agent) {
                        if store != nil { Text("Как в общих настройках").tag(MemoryWriterDraft.common) }
                        Text("Рабочий агент во время сессии").tag("")
                        ForEach(addonAgentIDs, id: \.self) { Text("\(addonAgents([$0])) после сессии").tag($0) }
                    }.pickerStyle(.radioGroup)
                }
                if draft.separate {
                    Section {
                        Picker("Какие сессии читает", selection: $draft.all) {
                            Text("Только сессии \(name)").tag(false)
                            Text("Все, в том числе другого агента").tag(true)
                        }.pickerStyle(.radioGroup)
                        TextField("Модель", text: $draft.model, prompt: Text(draft.agent == "claude" ? "haiku" : "Модель Codex по умолчанию"))
                        TextField("Запусков в день", value: $draft.limit, format: .number.grouping(.never))
                    } footer: { memoryFootnote(draft.all ? "Сюда входят и сессии со своим адресом, ключом или профилем провайдера." : "Заметки об остальных сессиях пишет сам рабочий агент.") }
                }
                if used.separate {
                    Section("Что уйдёт в \(memoryProvider(used.agent))") {
                        Text("После сессии ваши сообщения и ответы агента, до 60 тысяч знаков, получит \(name), то есть провайдер \(memoryProvider(used.agent)). Найденные секреты скрываются, но распознаются не все.")
                        Text("Каждый запуск расходует лимиты подписки \(name).")
                        if asks { Toggle("Разрешаю отправлять переписку в \(memoryProvider(used.agent))", isOn: $consent).toggleStyle(.checkbox) }
                    }.fixedSize(horizontal: false, vertical: true)
                }
            }.formStyle(.grouped)
            if let failure { Text(failure).font(.callout).foregroundStyle(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true).padding(.horizontal, 24).padding(.bottom, 10) }
            HStack {
                if !draft.valid { Text("Лимит — от 1 до 1000").font(.callout).foregroundStyle(.secondary) }
                Spacer()
                Button("Отмена") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Сохранить") { save() }.buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction).disabled(!changed || !draft.valid || asks && !consent)
            }.padding([.horizontal, .bottom], 24).padding(.top, 8)
        }
        .frame(width: 560, height: 640).disabled(saving).interactiveDismissDisabled(saving)
        .onChange(of: draft.agent) { old, _ in consent = false; if addonAgentIDs.contains(old) || old == MemoryWriterDraft.common { draft.model = "" } }
        .onChange(of: draft.all) { consent = false }
    }
    private func save() {
        saving = true; failure = nil
        Task {
            defer { saving = false }
            do { try await model.saveMemoryWriter(draft, store: store); dismiss() } catch { failure = error.localizedDescription }
        }
    }
}
