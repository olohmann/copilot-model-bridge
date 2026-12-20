// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "GHCPCore",
    platforms: [.macOS("27.0")],
    products: [
        .library(name: "GHCPCore", targets: ["GHCPCore"]),
    ],
    targets: [
        .target(name: "GHCPCore"),
        .testTarget(name: "GHCPCoreTests", dependencies: ["GHCPCore"]),
    ]
)
