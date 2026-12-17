// swift-tools-version: 5.9
import PackageDescription

var targets: [Target] = [
    .target(name: "HostPolicy"),
    .executableTarget(name: "PinOrigin", dependencies: ["HostPolicy"]),
    .testTarget(name: "HostPolicyTests", dependencies: ["HostPolicy"])
]
#if os(macOS)
targets.append(.executableTarget(name: "Alca", dependencies: ["HostPolicy"]))
#endif
let package = Package(name: "Alca", platforms: [.macOS(.v13)], targets: targets)
