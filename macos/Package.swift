// swift-tools-version: 6.0
import PackageDescription
let package = Package(name: "AgentProxy", platforms: [.macOS(.v14)], products: [.executable(name: "AgentProxy", targets: ["AgentProxy"])], targets: [.executableTarget(name: "AgentProxy"), .testTarget(name: "AgentProxyTests", dependencies: ["AgentProxy"]), .target(name: "StrictPolicy", path: "NetworkExtension/Policy"), .testTarget(name: "StrictPolicyTests", dependencies: ["StrictPolicy"])])
