import Foundation
import NetworkExtension

// Deliberately not embedded, signed with NE entitlements, registered or activated by this build.
// A real extension requires audit-token identity, descendant tracking and authenticated policy IPC.
final class FilterDataProvider: NEFilterDataProvider {
    override func startFilter(completionHandler: @escaping (Error?) -> Void) {
        // Refuse to start until an authenticated, attested policy loader is implemented.
        completionHandler(NSError(domain: "dev.agentproxy.strict", code: 1,
            userInfo: [NSLocalizedDescriptionKey: "Verified process registry and signed policy are unavailable"]))
    }
    override func handleNewFlow(_ flow: NEFilterFlow) -> NEFilterNewFlowVerdict {
        // No permissive default is possible while the policy is unavailable.
        return .drop()
    }
}
