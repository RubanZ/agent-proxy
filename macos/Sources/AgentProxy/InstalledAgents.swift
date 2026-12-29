import Foundation

struct InstalledAgent: Codable, Identifiable, Equatable, Sendable {
    let id: String
    let name: String
    let command: String
    let path: String
    let managed: Bool
    let reason: String
    var symbol: String { switch id { case "codex": "terminal.fill"; case "claude": "asterisk"; default: "sparkles" } }
}

struct AgentQuickLaunchItem: Identifiable {
    let id: String
    let title: String
    let agent: AgentConfig?
    let enabled: Bool
}

/// Visibility is local presentation state, separate from routes, credentials and history.
struct AgentVisibility {
    let file: URL
    init(directory: URL) { file = directory.appendingPathComponent("agent-visibility.json") }
    func load() throws -> Set<String> {
        guard FileManager.default.fileExists(atPath: file.path) else { return [] }
        return Set(try JSONDecoder().decode([String].self, from: Data(contentsOf: file)))
    }
    func save(_ hidden: Set<String>) throws {
        try FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        try JSONEncoder().encode(hidden.sorted()).write(to: file, options: [.atomic])
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
    }
}
