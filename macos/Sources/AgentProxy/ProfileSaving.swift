import Foundation

struct ProfileSaveCapabilities: Decodable {
    let profileSaveVersion: Int?
    let configRevision: UInt64?
}
struct ProfileSaveRequest: Encodable {
    let operationVersion = 2
    let operationID: String
    let expectedRevision: UInt64
    let profile: ProxyProfile
    let credentials: ProxyCredentials?
}
struct ProfileSaveResult: Decodable {
    let operationVersion: Int
    let configRevision: UInt64
    let config: Configuration
    let operationState: String
    let errorCode: String?
}

// Kept only in this application's memory until acknowledgement or reconciliation.
struct ProfileEditorDraft {
    let profile: ProxyProfile
    let credentials: ProxyCredentials?
    let revision: UInt64
}
struct ProfileEditorRecovery {
    let operationID: String
    let revision: UInt64
    let currentProfile: ProxyProfile?
    // An absent profile has no stored secret to preserve: keep the user's
    // explicit authorization choice. Existing secrets still require opt-in.
    func updateCredentialsAfterRecovery(_ currentChoice: Bool) -> Bool { currentProfile == nil && currentChoice }
}
