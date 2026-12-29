import XCTest
@testable import AgentProxy

final class ProfileSaveTests: XCTestCase {
    @MainActor func testLostAcknowledgementRecoversWithoutSecondWrite() async throws {
        let directory=FileManager.default.temporaryDirectory.appendingPathComponent("profile-lost-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at:directory,withIntermediateDirectories:true)
        defer{try? FileManager.default.removeItem(at:directory)}
        let helper=directory.appendingPathComponent("fixture")
        try Self.fixture.write(to:helper,atomically:true,encoding:.utf8);try FileManager.default.setAttributes([.posixPermissions:0o700],ofItemAtPath:helper.path)
        try Data().write(to:directory.appendingPathComponent("allow-save"));try Data().write(to:directory.appendingPathComponent("lose-ack"))
        let model=AppModel(bridge:CLIBridge(executable:helper,dataDirectory:directory));try await model.fetch()
        let saved=await model.saveProfile(ProxyProfile(id:"original",name:"Edited",endpoint:"https://new.invalid:443"),updateCredentials:true,username:"fixture",password:"fixture-only")
        XCTAssertTrue(saved);XCTAssertNil(model.pendingProfileOperation)
        XCTAssertEqual(model.config.profiles.first?.endpoint,"https://new.invalid:443")
        XCTAssertEqual(try String(contentsOf:directory.appendingPathComponent("writes"),encoding:.utf8),"1")
    }
    @MainActor func testUnknownResultDoesNotResubmitDraft() async throws {
        let directory=FileManager.default.temporaryDirectory.appendingPathComponent("profile-unknown-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at:directory,withIntermediateDirectories:true)
        defer{try? FileManager.default.removeItem(at:directory)}
        let helper=directory.appendingPathComponent("fixture")
        try Self.fixture.write(to:helper,atomically:true,encoding:.utf8);try FileManager.default.setAttributes([.posixPermissions:0o700],ofItemAtPath:helper.path)
        try Data().write(to:directory.appendingPathComponent("allow-save"));try Data().write(to:directory.appendingPathComponent("unknown"))
        let model=AppModel(bridge:CLIBridge(executable:helper,dataDirectory:directory));try await model.fetch()
        let draft=ProxyProfile(id:"original",name:"Edited",endpoint:"https://new.invalid:443")
        let first=await model.saveProfile(draft,updateCredentials:true,username:"fixture",password:"fixture-only")
        let second=await model.saveProfile(draft,updateCredentials:true,username:"fixture",password:"fixture-only")
        XCTAssertFalse(first);XCTAssertFalse(second);XCTAssertNotNil(model.pendingProfileOperation)
        XCTAssertTrue(model.error?.contains("неизвестен")==true)
        XCTAssertEqual(try String(contentsOf:directory.appendingPathComponent("writes"),encoding:.utf8),"1")
    }
    @MainActor func testOldCoreDoesNotFallBackToSeparateWrites() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("profile-old-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let helper = directory.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        try Data().write(to: directory.appendingPathComponent("old-core"))
        try Data().write(to: directory.appendingPathComponent("allow-save"))
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: directory))
        try await model.fetch()
        let saved = await model.saveProfile(ProxyProfile(id: "original", name: "Edited", endpoint: "https://new.invalid:443"), updateCredentials: true, username: "synthetic", password: "fixture-only")
        XCTAssertFalse(saved)
        XCTAssertFalse(FileManager.default.fileExists(atPath: directory.appendingPathComponent("state").path), "Old-core rejection must happen before any config write")
        XCTAssertFalse(FileManager.default.fileExists(atPath: directory.appendingPathComponent("secret").path))
    }

    @MainActor func testStaleEditorRevisionKeepsDraftAndDoesNotOverwriteProfile() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("profile-stale-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let helper = directory.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        try Data().write(to: directory.appendingPathComponent("allow-save"))
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: directory))
        try await model.fetch()
        let editorRevision = model.profileRevision
        try "1".write(to: directory.appendingPathComponent("revision"), atomically: true, encoding: .utf8)
        try await model.fetch() // Polling must not silently advance the editor's expected revision.
        let draft = ProxyProfile(id: "original", name: "Edited", endpoint: "https://new.invalid:443")
        let saved = await model.saveProfile(draft, updateCredentials: true, username: "synthetic", password: "fixture-only", expectedRevision: editorRevision)
        XCTAssertFalse(saved)
        XCTAssertEqual(model.config.profiles.first?.endpoint, "socks5://old.invalid:1080")
        XCTAssertEqual(draft.endpoint, "https://new.invalid:443")
    }
    // The real AppModel and CLIBridge run against a file-backed CLI fixture. No OS secrets.
    @MainActor func testCredentialFailurePreservesProfileAndAllowsRetry() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("profile-save-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let helper = directory.appendingPathComponent("fixture")
        try Self.fixture.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        let bridge = CLIBridge(executable: helper, dataDirectory: directory)
        let model = AppModel(bridge: bridge)
        try await model.fetch()
        let draft = ProxyProfile(id: "original", name: "Edited", endpoint: "https://new.invalid:443")
        let failed = await model.saveProfile(draft, updateCredentials: true, username: "synthetic", password: "fixture-only")
        XCTAssertFalse(failed)
        try await model.fetch()
        XCTAssertEqual(model.config.profiles.first?.endpoint, "socks5://old.invalid:1080", "A failed credential write must preserve the previous endpoint")
        try Data().write(to: directory.appendingPathComponent("allow-save"))
        let retried = await model.saveProfile(draft, updateCredentials: true, username: "synthetic", password: "fixture-only")
        XCTAssertTrue(retried)
        let reopened = AppModel(bridge: bridge)
        try await reopened.fetch()
        XCTAssertEqual(reopened.config.profiles.first?.endpoint, "https://new.invalid:443")
        let secret = try await bridge.call(["secret", "get", "original"])
        let credentials = try JSONDecoder().decode(ProxyCredentials.self, from: secret)
        XCTAssertEqual(credentials.password, "fixture-only")
    }

    private static let fixture = #"""
#!/usr/bin/env python3
import json,pathlib,sys
d=pathlib.Path(sys.argv[2]); a=sys.argv[3:]; f=d/'state'; r=d/'revision'
c=json.loads(f.read_text()) if f.exists() else {'version':1,'profiles':[{'id':'original','name':'Original','endpoint':'socks5://old.invalid:1080'}],'agents':[{'id':i,'name':i,'profileID':'original','mode':'api','executable':''} for i in ['codex','claude','agy']]}
revision=int(r.read_text()) if r.exists() else 0
if a[0]=='status': print(json.dumps({'running':True,'protocolVersion':2,'profileSaveVersion':None if (d/'old-core').exists() else 2,'configRevision':revision,'config':c,'sessions':[],'usage':[],'strictAvailable':False,'protection':'synthetic'}))
elif a==['config','set']:
 f.write_text(sys.stdin.read());r.write_text(str(revision+1));print('{}')
elif a[0]=='profile-save':
 request=json.load(sys.stdin)
 if not (d/'allow-save').exists(): print('PROFILE_SAVE_REJECTED: Synthetic storage failure',file=sys.stderr);sys.exit(1)
 if request['operationVersion']!=2 or request['expectedRevision']!=revision: print('PROFILE_SAVE_REJECTED: conflict',file=sys.stderr);sys.exit(1)
 writes=d/'writes';writes.write_text(str(int(writes.read_text())+1 if writes.exists() else 1))
 if (d/'unknown').exists(): print('PROFILE_RESULT_UNKNOWN',file=sys.stderr);sys.exit(1)
 c['profiles']=[request['profile']];f.write_text(json.dumps(c));r.write_text(str(revision+1));(d/'secret').write_text(json.dumps(request['credentials']))
 (d/'operation').write_text(request['operationID'])
 if (d/'lose-ack').exists(): print('PROFILE_RESULT_UNKNOWN',file=sys.stderr);sys.exit(1)
 print(json.dumps({'operationVersion':2,'operationState':'committed','configRevision':revision+1,'config':c}))
elif a[0]=='profile-save-result': print(json.dumps({'operationVersion':2,'operationState':'committed' if (d/'operation').exists() else 'pending','configRevision':revision,'config':c}))
elif a[:2]==['secret','set']:
 value=sys.stdin.read()
 if not (d/'allow-save').exists(): print('Synthetic storage failure',file=sys.stderr);sys.exit(1)
 (d/'secret').write_text(value);print('{}')
elif a[:2]==['secret','get']: print((d/'secret').read_text())
else: sys.exit(1)
"""#
}
