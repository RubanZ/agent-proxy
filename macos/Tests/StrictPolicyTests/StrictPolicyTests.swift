import XCTest
@testable import StrictPolicy
final class StrictPolicyTests: XCTestCase {
    let broker = StrictPolicy.Endpoint("127.0.0.1", 40001)
    let upstream = StrictPolicy.Endpoint("192.0.2.1", 1080)
    func testManagedTreeOnlyReachesBroker() {
        let policy = StrictPolicy(ownerUID: 501, broker: broker, upstreams: [upstream])
        XCTAssertEqual(policy.evaluate(role: .managed, uid: 501, tcp: true, destination: broker, attested: true), .allow)
        for destination in [upstream, .init("::1", 40001), .init("2001:db8::1", 443), .init("127.0.0.1", 53)] {
            XCTAssertEqual(policy.evaluate(role: .managed, uid: 501, tcp: true, destination: destination, attested: true), .drop)
        }
        XCTAssertEqual(policy.evaluate(role: .managed, uid: 501, tcp: false, destination: broker, attested: true), .drop)
        XCTAssertEqual(policy.evaluate(role: .managed, uid: 502, tcp: true, destination: broker, attested: true), .drop)
    }
    func testUnattestedIdentityAndBrokerCannotEscape() {
        let policy = StrictPolicy(ownerUID: 501, broker: broker, upstreams: [upstream])
        XCTAssertEqual(policy.evaluate(role: .broker, uid: 501, tcp: true, destination: upstream, attested: true), .allow)
        XCTAssertEqual(policy.evaluate(role: .broker, uid: 501, tcp: true, destination: .init("192.0.2.9", 443), attested: true), .drop)
        XCTAssertEqual(policy.evaluate(role: .unrelated, uid: 501, tcp: true, destination: upstream, attested: false), .drop)
        XCTAssertEqual(policy.evaluate(role: .unresolved, uid: 501, tcp: true, destination: broker, attested: true), .drop)
    }
}
