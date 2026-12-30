import XCTest
@testable import AgentProxy

final class SharedAddonPreviewTests: XCTestCase {
    func testActualCorePreviewCommandAndFileOnlyDifferences() throws {
        let path = URL(fileURLWithPath: #filePath).deletingLastPathComponent().appendingPathComponent("../../../scripts/fixtures/native-ui.json").standardized
        let json = try JSONSerialization.jsonObject(with: Data(contentsOf: path)) as! [String: Any]
        func decode<T: Decodable>(_ key: String, _ type: T.Type) throws -> T { try JSONDecoder().decode(type, from: JSONSerialization.data(withJSONObject: json[key]!)) }
        let old = try decode("addon", Addon.self), changed = try decode("preview", AddonPreview.self), files = try decode("fileOnlyPreview", AddonPreview.self)
        XCTAssertEqual(changed.previousCommit, old.commit)
        XCTAssertTrue(changed.commandsChanged(from: old))
        XCTAssertTrue(changed.was(old).contains { $0.detail?.contains("@fixture/helper@1") == true })
        XCTAssertTrue(changed.becomes.contains { $0.detail?.contains("@fixture/helper@2") == true })
        XCTAssertTrue(changed.files?.contains("~ .mcp.json") == true)
        var installed = old; installed.components = changed.components; installed.commit = changed.commit
        XCTAssertEqual(files.previousCommit, changed.commit)
        XCTAssertFalse(files.commandsChanged(from: installed))
        XCTAssertTrue((files.added ?? []).isEmpty && (files.removed ?? []).isEmpty)
        XCTAssertTrue(files.files?.contains("~ hooks/start.sh") == true)
        XCTAssertTrue(files.components.contains { $0.detail?.contains("@fixture/helper@2") == true })
        var malformed = changed; malformed.added = nil; malformed.removed = nil
        XCTAssertTrue(malformed.commandsChanged(from: old), "Missing diff metadata must not claim identical commands")
    }
}
