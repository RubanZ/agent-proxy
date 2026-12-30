import SwiftUI

struct ProxyBypass: Codable, Equatable, Sendable {
    var localhost: Bool
    var privateNetworks: Bool
    var rules: [String]
    // A previous core cannot enforce this switch. Keep its missing field nil.
    var unixSockets: Bool?

    var diagnosticArguments: [String] {
        var args = ["diagnose-guard"]
        if localhost { args.append("--localhost") }
        if unixSockets == true { args.append("--unix-sockets") }
        return args
    }

    mutating func reset() {
        localhost = true
        privateNetworks = true
        if unixSockets != nil { unixSockets = true }
        rules = []
    }

    var summary: String {
        var items: [String] = []
        if localhost { items.append("Этот компьютер") }
        if privateNetworks { items.append("Локальная сеть") }
        if unixSockets == true { items.append("Unix-сокеты") }
        if !rules.isEmpty { items.append("Свои правила (\(rules.count))") }
        return items.isEmpty ? "Исключений нет" : items.joined(separator: " · ")
    }

    var rulesText: String {
        get { rules.joined(separator: "\n") }
        set {
            rules = newValue.components(separatedBy: .newlines)
                .map { $0.trimmingCharacters(in: .whitespaces) }
                .filter { !$0.isEmpty }
        }
    }
}

struct ProxyBypassCard: View {
    @EnvironmentObject var model: AppModel
    @State private var editing = false

    var body: some View {
        Surface {
            HStack {
                VStack(alignment: .leading, spacing: 6) {
                    Label("Исключения прокси", systemImage: "point.3.connected.trianglepath.dotted").font(.headline)
                    Text(model.snapshot?.bypass?.summary ?? "Для настройки исключений перезапустите AgentProxy после завершения сессий.")
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Button("Настроить исключения") { editing = true }
                    .disabled(model.snapshot?.bypass == nil || !model.running || model.busy)
            }
        }
        .sheet(isPresented: $editing) {
            if let bypass = model.snapshot?.bypass { ProxyBypassEditor(initial: bypass) }
        }
    }
}

private struct ProxyBypassEditor: View {
    @EnvironmentObject var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @State private var draft: ProxyBypass
    @State private var text: String
    @State private var failure: String?
    @State private var saving = false

    init(initial: ProxyBypass) {
        _draft = State(initialValue: initial)
        _text = State(initialValue: initial.rulesText)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 13) {
            Text("Исключения прокси").font(.title2.bold())
            Text("Для всех профилей, включая Git по SSH в Sandbox. Изменения действуют со следующего запуска агента.")
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: 4) {
                Toggle("Этот компьютер (localhost)", isOn: $draft.localhost)
                Text("Агент сможет подключаться ко всем локальным TCP-портам, включая другие прокси.")
                    .font(.callout).foregroundStyle(.secondary)
            }
            VStack(alignment: .leading, spacing: 4) {
                Toggle("Локальная сеть", isOn: $draft.privateNetworks)
                Text("10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, fc00::/7")
                    .font(.system(.callout, design: .monospaced)).foregroundStyle(.secondary)
            }
            VStack(alignment: .leading, spacing: 4) {
                if let sockets = Binding($draft.unixSockets) {
                    Toggle("Локальные Unix-сокеты", isOn: sockets)
                    Text("Агент и его дочерние процессы смогут создавать Unix-сокеты, принимать подключения и обращаться к Orca, SSH-агенту и Docker. Сокет управления AgentProxy останется закрытым.")
                        .font(.callout).foregroundStyle(.secondary)
                } else {
                    Text("Для настройки Unix-сокетов перезапустите службу AgentProxy после завершения сессий.")
                        .font(.callout).foregroundStyle(.secondary)
                }
            }
            VStack(alignment: .leading, spacing: 6) {
                Text("Домены, IP-адреса и диапазоны").font(.headline)
                Text("По одному правилу на строку. Например, example.org, *.example.org, 192.0.2.5, 192.0.2.0/24 или 192.0.2.10-192.0.2.20.")
                    .font(.callout).foregroundStyle(.secondary)
                TextEditor(text: $text).font(.system(.body, design: .monospaced))
                    .accessibilityLabel("Домены, IP-адреса и диапазоны").frame(height: 110).padding(5)
                    .background(.background, in: RoundedRectangle(cornerRadius: 6))
                    .overlay(RoundedRectangle(cornerRadius: 6).stroke(.quaternary))
                Text("Маска *.example.org охватывает поддомены любого уровня. Для самого example.org добавьте отдельную строку.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            if let failure { Text(failure).foregroundStyle(.red).textSelection(.enabled) }
            HStack {
                Button("По умолчанию") { draft.reset(); text = ""; failure = nil }
                Spacer()
                Button("Отмена") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Сохранить") { Task { await save() } }.buttonStyle(.borderedProminent)
                    .disabled(!model.running || model.busy)
            }
        }.padding(22).frame(width: 560).disabled(saving).interactiveDismissDisabled(saving)
    }

    private func save() async {
        guard !saving else { return }
        saving = true
        defer { saving = false }
        draft.rulesText = text
        do {
            try await model.saveBypass(draft)
            dismiss()
        } catch { failure = error.localizedDescription }
    }
}
