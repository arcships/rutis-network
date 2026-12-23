// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "RutisWebKit",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [.library(name: "RutisWebKit", targets: ["RutisWebKit"])],
    dependencies: [
        .package(url: "https://github.com/arcships/rutis.git", exact: "0.26.0"),
    ],
    targets: [
        .target(name: "RutisWebKit", dependencies: [.product(name: "Rutis", package: "rutis")]),
        .target(name: "WebKitExample", dependencies: ["RutisWebKit"], path: "Example"),
        .testTarget(name: "RutisWebKitTests", dependencies: ["RutisWebKit", "WebKitExample"]),
    ])
