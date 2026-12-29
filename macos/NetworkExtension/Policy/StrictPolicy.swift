import Foundation

// Pure rule evaluator for the future privileged extension. Input identity must come from
// verified audit tokens + a process-tree registry, never caller-provided PIDs or environment.
public struct StrictPolicy: Sendable {
    public enum Role: Sendable { case broker, managed, unrelated, unresolved }
    public enum Verdict: Sendable { case allow, drop }
    public struct Endpoint: Hashable, Sendable {
        public let address: String
        public let port: UInt16
        public init(_ address: String, _ port: UInt16) { self.address = address; self.port = port }
    }
    public let ownerUID: UInt32
    public let broker: Endpoint
    public let upstreams: Set<Endpoint>
    public init(ownerUID: UInt32, broker: Endpoint, upstreams: Set<Endpoint>) { self.ownerUID = ownerUID; self.broker = broker; self.upstreams = upstreams }
    public func evaluate(role: Role, uid: UInt32, tcp: Bool, destination: Endpoint, attested: Bool) -> Verdict {
        // Unrelated host applications are outside the managed policy; provider integration
        // must independently attest that a process is unrelated before returning this role.
        guard attested else { return .drop }
        if role == .unrelated { return .allow }
        guard uid == ownerUID, tcp else { return .drop }
        switch role {
        case .managed: return destination == broker ? .allow : .drop
        case .broker: return upstreams.contains(destination) ? .allow : .drop
        default: return .drop
        }
    }
}
