import XCTest
@testable import AgentProxy
final class KernelPresentationTests: XCTestCase {
    struct Case: Decodable { let name:String;let data:ConnectionEngineStatus;let status:String;let primary:String?;let notice:String?;let integrity:Bool }
    func testSharedStatesDoNotDuplicateOrClaimFreshnessWithoutProof() throws {
        var root=URL(fileURLWithPath:#filePath)
        for _ in 0..<4 { root.deleteLastPathComponent() }
        let rows=try JSONDecoder().decode([Case].self,from:Data(contentsOf:root.appendingPathComponent("scripts/fixtures/kernel-panel-states.json")))
        for row in rows {
            let panel=KernelPresentation(row.data)
            XCTAssertEqual(panel.status,row.status,row.name);XCTAssertEqual(panel.primary,row.primary,row.name);XCTAssertEqual(panel.notice,row.notice,row.name);XCTAssertEqual(panel.showIntegrity,row.integrity,row.name)
            XCTAssertFalse(panel.status.contains("Проверка завершена"))
        }
        XCTAssertNil(KernelPresentation(nil).primary)
    }
}
