import Foundation

/// Drafts belong to an agent, rather than to the lifetime of a navigation view.
struct RouteDrafts {
    private var drafts: [String: AgentConfig] = [:]
    private var baselines: [String: AgentConfig] = [:]
    func value(for saved: AgentConfig) -> AgentConfig { drafts[saved.id] ?? saved }
    func isDirty(_ saved: AgentConfig) -> Bool { value(for: saved) != saved }
    mutating func set(_ draft: AgentConfig) { drafts[draft.id] = draft }
    mutating func set(_ draft: AgentConfig, relativeTo saved: AgentConfig) {
        if baselines[saved.id] == nil { baselines[saved.id] = saved }
        set(draft)
    }
    func conflicts(with saved: AgentConfig) -> Bool { baselines[saved.id].map { $0 != saved } ?? false }
    mutating func cancel(_ id: String) { drafts.removeValue(forKey: id); baselines.removeValue(forKey: id) }
}
