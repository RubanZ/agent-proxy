import XCTest
@testable import AgentProxy

final class ProfileRecoveryTests: XCTestCase {
    @MainActor func testRefreshAfterReceiptLossLoadsCurrentConfigWithoutReposting() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("profile-recovery-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let helper = root.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: root))
        try await model.fetch()
        let saved = await model.saveProfile(ProxyProfile(id: "original", name: "Draft", endpoint: "http://draft.invalid:9"), updateCredentials: true, username: "synthetic", password: "fixture-only")
        XCTAssertFalse(saved)
        XCTAssertNotNil(model.pendingProfileOperation)
        try Data().write(to: root.appendingPathComponent("external"))
        await model.refresh()
        XCTAssertEqual(model.config.profiles.first?.name, "External", "Receipt loss must not prevent current-state refresh")
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "1")
        XCTAssertNotNil(model.pendingProfileOperation, "Refreshing is not proof of failure or permission to replay")
    }

    @MainActor func testUnknownRecoveryPreservesDraftAndRequiresExplicitRebase() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("profile-rebase-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let helper = root.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: root))
        try await model.fetch()
        let draft = ProxyProfile(id: "original", name: "Draft", endpoint: "http://draft.invalid:9")
        _ = await model.saveProfile(draft, updateCredentials: true, username: "synthetic", password: "fixture-only")
        try Data().write(to: root.appendingPathComponent("external"))
        let prepared = try await model.prepareProfileRecovery()
        let recovery = try XCTUnwrap(prepared)
        XCTAssertEqual(recovery.currentProfile?.name, "External")
        XCTAssertEqual(model.pendingProfileDraft?.profile, draft)
        XCTAssertEqual(model.pendingProfileDraft?.credentials?.password, "fixture-only")
        XCTAssertNotNil(model.pendingProfileOperation)
        XCTAssertNil(model.notice, "Unknown is never a confirmed save, even after a core restart")
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "1")
        let revision = try model.acceptProfileRecovery(recovery)
        XCTAssertEqual(revision, 3)
        XCTAssertNil(model.pendingProfileOperation)
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "1", "Accepting a comparison must not replay POST")
        // CAS still protects the newly based editor from later external writes.
        let stale = await model.saveProfile(draft, updateCredentials: false, username: "", password: "", expectedRevision: 1)
        XCTAssertFalse(stale)
        XCTAssertNil(model.pendingProfileOperation)
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "1")
    }

    @MainActor func testPendingOperationCannotBeAbandonedAsUnknown() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("profile-pending-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let helper = root.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        try Data().write(to: root.appendingPathComponent("pending"))
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: root))
        try await model.fetch()
        _ = await model.saveProfile(ProxyProfile(id: "original", name: "Draft", endpoint: "http://draft.invalid:9"), updateCredentials: false, username: "", password: "")
        do { _ = try await model.prepareProfileRecovery(); XCTFail("Pending operation was discarded") } catch { }
        XCTAssertNotNil(model.pendingProfileOperation)
        XCTAssertEqual(try String(contentsOf: root.appendingPathComponent("posts"), encoding: .utf8), "1")
    }

    static let fixture = #"""
#!/usr/bin/env python3
import json,pathlib,sys
p=pathlib.Path(sys.argv[2]); a=sys.argv[3:]
external=(p/'external').exists()
c={'version':1,'profiles':[{'id':'original','name':'External' if external else 'Original','endpoint':'http://current.invalid:9'}],'agents':[]}
if a[0]=='start': print('{}')
elif a[0]=='status': print(json.dumps({'running':True,'protocolVersion':2,'profileSaveVersion':2,'configRevision':3 if external else 1,'config':c,'sessions':[],'usage':[],'strictAvailable':False,'protection':'synthetic'}))
elif a[0]=='profile-save':
 request=json.load(sys.stdin)
 if request['expectedRevision'] != (3 if external else 1): print('PROFILE_SAVE_REJECTED: conflict',file=sys.stderr);sys.exit(1)
 f=p/'posts';f.write_text(str(int(f.read_text())+1 if f.exists() else 1));print('PROFILE_RESULT_UNKNOWN',file=sys.stderr);sys.exit(1)
elif a[0]=='profile-save-result':
 c['profiles'][0]['name']='Original'
 print(json.dumps({'operationVersion':2,'operationState':'pending' if (p/'pending').exists() else 'unknown','configRevision':3 if external else 1,'config':c}))
else: sys.exit(1)
"""#
}
