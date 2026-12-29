import XCTest
@testable import AgentProxy

final class ProfileCredentialRecoveryTests: XCTestCase {
    @MainActor func testAbsentProfileRetainsEnteredCredentialsAfterComparison() async throws {
        try await exercise(existing: false, updateCredentials: true, username: "fixture", password: "fixture-only")
    }
    @MainActor func testAbsentProfileKeepsExplicitAnonymousChoiceEvenWithFilledFields() async throws {
        try await exercise(existing: false, updateCredentials: false, username: "fixture", password: "fixture-only")
    }
    @MainActor func testExistingProfileDoesNotImplicitlyOverwriteItsSecret() async throws {
        try await exercise(existing: true, updateCredentials: true, username: "fixture", password: "fixture-only")
    }
    @MainActor func testAbsentProfileKeepsExplicitEmptyAuthorization() async throws {
        try await exercise(existing: false, updateCredentials: true, username: "", password: "")
    }

    @MainActor private func exercise(existing: Bool, updateCredentials: Bool, username: String, password: String) async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("credential-choice-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        defer { try? FileManager.default.removeItem(at: root) }
        let helper = root.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        if existing { try Data().write(to: root.appendingPathComponent("existing")) }
        let bridge = CLIBridge(executable: helper, dataDirectory: root)
        let model = AppModel(bridge: bridge)
        try await model.fetch()
        let draft = ProxyProfile(id: "synthetic", name: "Retained draft", endpoint: "http://proxy.invalid:9")
        let first = await model.saveProfile(draft, updateCredentials: updateCredentials, username: username, password: password)
        XCTAssertFalse(first)
        XCTAssertEqual(model.pendingProfileDraft?.profile, draft)
        XCTAssertEqual(model.pendingProfileDraft?.credentials != nil, updateCredentials)
        let prepared = try await model.prepareProfileRecovery()
        let comparison = try XCTUnwrap(prepared)
        XCTAssertEqual(comparison.currentProfile != nil, existing)
        let nextChoice = comparison.updateCredentialsAfterRecovery(updateCredentials)
        XCTAssertEqual(nextChoice, !existing && updateCredentials, "Recovery must preserve the absent profile's explicit choice")
        let revision = try model.acceptProfileRecovery(comparison)
        XCTAssertNil(model.notice, "A comparison is not a successful save")
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "1", "Comparison must not replay POST")
        try Data().write(to: root.appendingPathComponent("allow-save"))
        let saved = await model.saveProfile(draft, updateCredentials: nextChoice, username: username, password: password, expectedRevision: revision)
        XCTAssertTrue(saved)
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "2", "Only the explicit save may submit again")
        let credentials = try JSONDecoder().decode(ProxyCredentials.self, from: try await bridge.call(["secret", "get", draft.id]))
        XCTAssertEqual(credentials.username, existing ? "previous-fixture" : (updateCredentials ? username : ""))
        XCTAssertEqual(credentials.password, existing ? "previous-fixture-only" : (updateCredentials ? password : ""))
        let reopened = AppModel(bridge: bridge)
        try await reopened.fetch()
        XCTAssertEqual(reopened.config.profiles, [draft], "The same profile ID must be retained without duplication")
    }

    private static let fixture = #"""
#!/usr/bin/env python3
import json,pathlib,sys
p=pathlib.Path(sys.argv[2]); a=sys.argv[3:]; state=p/'state'; rev=p/'revision'; old=(p/'existing').exists()
c=json.loads(state.read_text()) if state.exists() else {'version':1,'profiles':[{'id':'synthetic','name':'Previous','endpoint':'http://proxy.invalid:9'}] if old else [],'agents':[]}
r=int(rev.read_text()) if rev.exists() else 0
if a[0]=='start': print('{}')
elif a[0]=='status': print(json.dumps({'running':True,'protocolVersion':2,'profileSaveVersion':2,'configRevision':r,'config':c,'sessions':[],'usage':[],'strictAvailable':False,'protection':'synthetic'}))
elif a[0]=='profile-save':
 request=json.load(sys.stdin);f=p/'posts';f.write_text(str(int(f.read_text())+1 if f.exists() else 1))
 if not (p/'allow-save').exists(): print('PROFILE_RESULT_UNKNOWN',file=sys.stderr);sys.exit(1)
 if request['expectedRevision']!=r: print('PROFILE_SAVE_REJECTED: conflict',file=sys.stderr);sys.exit(1)
 c['profiles']=[request['profile']];state.write_text(json.dumps(c));rev.write_text(str(r+1))
 if request.get('credentials') is not None: (p/'secret').write_text(json.dumps(request['credentials']))
 print(json.dumps({'operationVersion':2,'operationState':'committed','configRevision':r+1,'config':c}))
elif a[0]=='profile-save-result': print(json.dumps({'operationVersion':2,'operationState':'unknown','configRevision':r,'config':c}))
elif a[:2]==['secret','get']: print((p/'secret').read_text() if (p/'secret').exists() else json.dumps({'username':'previous-fixture' if old else '', 'password':'previous-fixture-only' if old else ''}))
else: sys.exit(1)
"""#
}
