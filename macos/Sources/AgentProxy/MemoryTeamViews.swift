import SwiftUI

/// One team store in the settings.
struct MemoryTeamSection: View {
    @EnvironmentObject var model: AppModel
    let team: MemoryTeam
    @State private var address = ""
    @State private var picking = false
    @State private var removing = false
    @State var rejectedShown = false
    private var work: String? { model.memory.work[team.name] ?? (team.syncing ? "Синхронизируем…" : nil) }
    var body: some View {
        Section {
            if let error = team.error { Label(memoryPlain(error), systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange).textSelection(.enabled) }
            LabeledContent("Репозиторий") { Text(team.url).textSelection(.enabled).lineLimit(1).truncationMode(.middle).help(team.url) }
            LabeledContent("Ветка") { Text(team.branch).textSelection(.enabled) }
            LabeledContent("Доступ") { MemoryAccess(visibility: team.visibility) }
            LabeledContent("Синхронизация") {
                if let work { HStack(spacing: 8) { ProgressView().controlSize(.small); Text(work) }.accessibilityElement(children: .combine) }
                else { Text(team.synced.map(memoryDate) ?? "Ещё не было") }
            }
            LabeledContent("Заметок") { Text("\(team.notes)") }
            HStack {
                Button("Синхронизировать") { Task { await model.syncMemoryTeam(team.name) } }.accessibilityLabel("Синхронизировать \(team.name)")
                Button("Отключить…", role: .destructive) { removing = true }.accessibilityLabel("Отключить \(team.name)")
                    .confirmationDialog("Отключить хранилище «\(team.name)»?", isPresented: $removing, titleVisibility: .visible) {
                        Button("Отключить", role: .destructive) { Task { await model.removeMemoryTeam(team.name) } }
                        Button("Отмена", role: .cancel) {}
                    } message: { Text("Удалится только копия на этом Mac. Репозиторий и заметки в нём останутся, хранилище можно подключить снова.") }
            }.disabled(work != nil)
        } header: { Text("Командное хранилище «\(team.name)»") }
        Section {
            ForEach(team.projects, id: \.self) { project in
                HStack {
                    Text(project).lineLimit(1).truncationMode(.middle).textSelection(.enabled).help(project)
                    Spacer()
                    Button("Убрать") { change(["deny", team.name, project]) }.accessibilityLabel("Убрать проект \(project)")
                }
            }
            HStack {
                TextField("Адрес проекта", text: $address, prompt: Text(verbatim: "git@example.org:team/app.git")).onSubmit(allow)
                Button("Добавить", action: allow).disabled(address.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                Button("Выбрать папку…") { picking = true }
                    .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { result in
                        switch result {
                        case .success(let url): change(["allow", team.name, "--project=" + url.path])
                        case .failure(let error): model.error = "Не удалось выбрать папку: \(error.localizedDescription)"
                        }
                    }
            }
        } header: { Text("Разрешённые проекты «\(team.name)»") } footer: {
            memoryFootnote(team.projects.isEmpty ? "Пока проектов нет, публиковать нечего и агенты командных заметок не видят." : "Публиковать можно заметки только этих проектов. Агенты видят командные заметки, когда работают в них.")
        }
        if !team.rejected.isEmpty {
            Section {
                DisclosureGroup("Отклонённые файлы: \(team.rejectedTotal)", isExpanded: $rejectedShown) {
                    ForEach(team.rejected, id: \.self) { item in
                        VStack(alignment: .leading, spacing: 3) { Text(item.name).font(.callout.monospaced()); Text(memoryPlain(item.reason)).font(.callout).foregroundStyle(.secondary) }
                            .textSelection(.enabled).fixedSize(horizontal: false, vertical: true).frame(maxWidth: .infinity, alignment: .leading).accessibilityElement(children: .combine)
                    }
                    if team.rejectedTotal > team.rejected.count { Text("Показаны первые \(team.rejected.count).").font(.callout).foregroundStyle(.secondary) }
                }
            } footer: { memoryFootnote("Эти файлы из репозитория «\(team.name)» не прошли проверку. В поиск и к агентам они не попадают.") }
        }
    }
    private func change(_ arguments: [String]) { Task { await model.action { try await model.changeMemory(["team"] + arguments) } } }
    private func allow() {
        guard !address.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        Task { await model.action { try await model.allowMemoryProject(address, team: team.name); address = "" } }
    }
}

struct MemoryAccess: View {
    let visibility: String
    var body: some View {
        if visibility == "private" { Label("Закрыт от посторонних", systemImage: "lock") }
        else { Label("Не удалось проверить. Убедитесь сами, что репозиторий закрыт", systemImage: "questionmark.circle").foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true) }
    }
}

struct MemoryWordsSection: View {
    @EnvironmentObject var model: AppModel
    let words: [String]
    @State private var word = ""
    var body: some View {
        Section {
            ForEach(words, id: \.self) { word in
                HStack { Text(word).textSelection(.enabled); Spacer(); Button("Убрать") { change(word, add: false) }.accessibilityLabel("Убрать слово \(word)") }
            }
            HStack {
                TextField("Новое слово", text: $word, prompt: Text("Например, имя заказчика")).onSubmit(add)
                Button("Добавить", action: add).disabled(word.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            }
        } header: { Text("Слова для подсветки") } footer: { memoryFootnote("Перед публикацией AgentProxy отметит эти слова в заметке. Сам список остаётся на этом Mac.") }
    }
    private func add() { if !word.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { change(word, add: true) } }
    private func change(_ value: String, add: Bool) { Task { await model.action { try await model.changeMemoryWord(value, add: add); if add { word = "" } } } }
}

struct MemoryTeamSheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @State var name = ""
    @State var url = ""
    @State var branch = ""
    @State var failure: String?
    @State private var task: Task<Void, Never>?
    private func clean(_ text: String) -> String { text.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var working: Bool { task != nil || model.memory.work[clean(name)] != nil }
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("Подключить командное хранилище").font(.title2.weight(.bold)).padding([.horizontal, .top], 24).accessibilityAddTraits(.isHeader)
            Form {
                Section {
                    TextField("Имя", text: $name, prompt: Text("Например, team"))
                    TextField("Адрес репозитория", text: $url, prompt: Text(verbatim: "git@example.org:team/notes.git"))
                    TextField("Ветка", text: $branch, prompt: Text("Основная ветка"))
                } footer: { memoryFootnote("Нужен отдельный закрытый репозиторий Git. AgentProxy скачает его с вашими настройками доступа. При подключении ничего не публикуется.") }
                    .disabled(working)
                if working {
                    HStack(spacing: 10) { ProgressView().controlSize(.small); Text("Проверяем доступ и скачиваем заметки. Это может занять до 4 минут.") }.accessibilityElement(children: .combine)
                }
            }.formStyle(.grouped)
            if let failure { Text(failure).font(.callout).foregroundStyle(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true).padding(.horizontal, 24).padding(.bottom, 10) }
            HStack {
                Spacer()
                Button("Отмена") { task?.cancel(); dismiss() }.keyboardShortcut(.cancelAction)
                Button("Подключить", action: add).buttonStyle(.borderedProminent).keyboardShortcut(.defaultAction).disabled(working || clean(name).isEmpty || clean(url).isEmpty)
            }.padding([.horizontal, .bottom], 24).padding(.top, 8)
        }
        .frame(width: 560, height: 420).interactiveDismissDisabled(working)
        .onDisappear { task?.cancel() }
    }
    private func add() {
        guard !working else { return }
        failure = nil
        task = Task {
            defer { task = nil }
            do { try await model.addMemoryTeam(name: name, url: url, branch: branch); dismiss() } catch { failure = memorySentence(error.localizedDescription) }
        }
    }
}

/// Shows the whole file before anything leaves the computer. Return sends nothing: no button here is the default one.
struct MemoryPublicationSheet: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @StateObject var publication: MemoryPublication
    var done: () -> Void = {}
    private var retract: Bool { publication.retract }
    private var sending: Bool { publication.phase == .sending }
    private var locked: Bool { sending || publication.phase == .unknown }
    private var title: String {
        switch publication.phase {
        case .sent: retract ? "Заметка убрана из хранилища" : "Заметка опубликована"
        case .unknown: retract ? "Неизвестно, убрана ли заметка" : "Неизвестно, ушла ли заметка"
        default: retract ? "Убрать заметку из хранилища" : "Публикация заметки"
        }
    }
    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title).font(.title2.weight(.bold)).padding([.horizontal, .top], 24).accessibilityAddTraits(.isHeader)
            Form { if publication.phase == .sent { sent } else { review } }.formStyle(.grouped)
            if let failure = publication.failure, publication.phase != .unknown, publication.draft != nil {
                Text(failure).font(.callout).foregroundStyle(.red).textSelection(.enabled).fixedSize(horizontal: false, vertical: true).padding(.horizontal, 24).padding(.bottom, 10)
            }
            buttons.padding([.horizontal, .bottom], 24).padding(.top, 8)
        }
        .frame(width: 720, height: 640).interactiveDismissDisabled(sending)
        .task { if publication.draft == nil { await publication.check() } }
        .onChange(of: publication.phase) { _, phase in
            if phase == .sent || phase == .unknown { AccessibilityNotification.Announcement(title).post() }
        }
        .onDisappear { if publication.phase == .sent { done() } }
    }
    /// Stays until the outcome is known, whatever file is shown below.
    @ViewBuilder private var doubt: some View {
        if let doubt = publication.doubt {
            Section { Label(doubt, systemImage: "questionmark.circle.fill").foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true) }
        }
    }
    @ViewBuilder private var sent: some View {
        doubt
        Section {
            LabeledContent("Хранилище") { Text(publication.store) }
            if let commit = publication.draft?.commit { LabeledContent("Коммит") { Text(commit).font(.body.monospaced()).textSelection(.enabled) } }
        } footer: {
            memoryFootnote(retract ? "Поиск и агенты её больше не покажут, а в истории Git текст остался. Личная заметка, если она есть, не удалена." : "Остальные увидят её после синхронизации. Личная заметка осталась на месте.")
        }
    }
    @ViewBuilder private var review: some View {
        if publication.phase == .unknown {
            Section {
                if let doubt = publication.doubt { Label(doubt, systemImage: "questionmark.circle.fill").foregroundStyle(.orange) }
                if let failure = publication.failure { Text(failure).textSelection(.enabled) }
                Text("Повторите ту же команду с тем же файлом. \(retract ? "Дважды заметка не уберётся" : "Второй копии не будет").")
            }.fixedSize(horizontal: false, vertical: true)
        } else { doubt }
        if publication.changed {
            Section {
                Label(publication.changeText, systemImage: "arrow.triangle.2.circlepath").foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            }
        }
        if !retract, model.memoryTeams.count > 1 {
            Section {
                Picker("Хранилище", selection: Binding(get: { publication.store }, set: { name in Task { await publication.choose(name) } })) { ForEach(model.memoryTeams) { Text($0.name).tag($0.name) } }.disabled(locked || publication.doubt != nil)
            }
        }
        if let draft = publication.draft { content(draft) }
        else if publication.phase == .loading { HStack(spacing: 10) { ProgressView().controlSize(.small); Text("Готовим файл и проверяем его…") }.accessibilityElement(children: .combine) }
        else if let failure = publication.failure {
            Section("Файл не подготовлен") {
                Label(failure, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                Text("\(publication.doubt == nil ? "Ничего не отправлено. " : "")Устраните причину и нажмите «Проверить ещё раз».")
            }
        }
    }
    @ViewBuilder private func content(_ draft: MemoryDraft) -> some View {
        let blocks = draft.findings.filter(\.blocks)
        Section("Куда уйдёт") {
            LabeledContent("Хранилище") { Text(draft.store) }
            LabeledContent("Репозиторий") { Text(draft.url).textSelection(.enabled) }
            if let address = draft.redirect { LabeledContent("Git отправит на") { Text(address).textSelection(.enabled) } }
            LabeledContent("Ветка") { Text(draft.branch).textSelection(.enabled) }
            LabeledContent("Доступ") { MemoryAccess(visibility: draft.visibility) }
            LabeledContent("Файл") { Text(draft.path).textSelection(.enabled) }
            if !draft.gitAuthor.isEmpty { LabeledContent("Автор коммита") { Text(draft.gitAuthor).textSelection(.enabled) } }
        }
        if draft.blocked || !blocks.isEmpty {
            Section("Отправить нельзя") {
                if blocks.isEmpty { Text("Ядро не разрешило отправку.") }
                ForEach(blocks, id: \.self) { item in
                    VStack(alignment: .leading, spacing: 4) {
                        Label(item.place.map { "\(item.title): \($0)" } ?? item.title, systemImage: "xmark.octagon.fill").foregroundStyle(.red)
                        if let advice = item.advice(store: draft.store) { Text(advice) }
                    }.textSelection(.enabled).fixedSize(horizontal: false, vertical: true).accessibilityElement(children: .combine)
                }
            }
        }
        if !draft.warnings.isEmpty {
            Section("Предупреждения") {
                ForEach(draft.warnings, id: \.self) { item in
                    Label(item.place.map { "\(item.title): \($0)" } ?? item.title, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        Section(retract ? "Что будет записано" : "Файл целиком") {
            if draft.file?.isEmpty == false { MemoryDraftFile(lines: draft.lines) }
            else { Text("Файл не показан: в нём найден секрет или невидимый символ.").foregroundStyle(.secondary) }
        }
        Section {
            if draft.published { Label(retract ? "Заметка уже убрана из хранилища." : "Этот файл уже есть в хранилище, отправлять нечего.", systemImage: "checkmark.circle") }
            else {
                Label(draft.notice, systemImage: "exclamationmark.triangle").fixedSize(horizontal: false, vertical: true)
                if publication.sendable {
                    if publication.changed { Toggle("Новый файл просмотрен", isOn: $publication.reviewed).toggleStyle(.checkbox).disabled(locked) }
                    if !draft.warnings.isEmpty { Toggle("Предупреждения просмотрены, отправить с ними", isOn: $publication.accepted).toggleStyle(.checkbox).disabled(locked) }
                }
            }
        }
    }
    private var buttons: some View {
        HStack {
            if publication.phase == .shown { Button("Проверить ещё раз") { Task { await publication.check() } } }
            if sending { ProgressView().controlSize(.small); Text(retract ? "Убираем. Это может занять до 4 минут." : "Отправляем. Это может занять до 4 минут.").font(.callout).foregroundStyle(.secondary) }
            Spacer()
            Button(publication.phase == .sent ? "Готово" : "Закрыть") { dismiss() }.keyboardShortcut(.cancelAction).disabled(sending)
            if publication.sendable {
                Button(publication.phase == .unknown ? "Повторить" : retract ? "Убрать из «\(publication.store)»" : "Опубликовать в «\(publication.store)»", role: retract ? .destructive : nil) { Task { await publication.send() } }
                    .buttonStyle(.borderedProminent).disabled(!publication.canSend)
            }
        }
    }
}

/// Places are marked with colour, an underline and a line of words below.
struct MemoryDraftFile: View {
    let lines: [MemoryDraft.Line]
    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            ForEach(lines) { line in
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    Text("\(line.id)").foregroundStyle(.secondary).frame(width: 30, alignment: .trailing).accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(styled(line)).textSelection(.enabled)
                        ForEach(line.findings, id: \.self) { item in
                            Label(words(item, line), systemImage: item.blocks ? "xmark.octagon.fill" : "exclamationmark.triangle.fill").font(.callout).foregroundStyle(item.blocks ? .red : .orange)
                        }
                    }.frame(maxWidth: .infinity, alignment: .leading)
                }
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel((["Строка \(line.id): \(line.text.isEmpty ? "пустая" : line.text)"] + line.findings.map { words($0, line) }).joined(separator: ". "))
            }
        }.font(.callout.monospaced())
    }
    private func words(_ item: MemoryDraft.Finding, _ line: MemoryDraft.Line) -> String {
        "\(item.blocks ? "Отправить нельзя" : "Предупреждение"): \(item.title)" + (line.excerpt(item).map { " — «\($0)», знак \(item.column ?? 1)" } ?? "")
    }
    private func styled(_ line: MemoryDraft.Line) -> AttributedString {
        let color: Color = line.findings.contains(where: \.blocks) ? .red : .orange
        if line.text.isEmpty { return AttributedString(" ") } // an empty Text has another height
        return line.pieces.reduce(into: AttributedString()) { all, piece in
            var text = AttributedString(piece.text)
            if piece.marked { text.backgroundColor = color.opacity(0.3); text.underlineStyle = .single }
            all += text
        }
    }
}
