// swift-tools-version: 5.9
import PackageDescription

var targets: [Target] = [
    .target(name: "DrillCore"),
    .testTarget(name: "DrillCoreTests", dependencies: ["DrillCore"])
]
#if os(macOS)
targets.append(.executableTarget(name: "AlcaServer", dependencies: ["DrillCore"]))
#endif
let package = Package(name: "AlcaServer", platforms: [.macOS(.v13)], targets: targets)
