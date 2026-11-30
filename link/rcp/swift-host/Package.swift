// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "RutisRCPHost",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [.library(name: "RutisRCPHost", targets: ["RutisRCPHost"])],
    dependencies: [
        .package(name: "RCPTransport", path: "../swift"),
        .package(url: "https://github.com/arcships/rutis.git", exact: "0.25.0"),
    ],
    targets: [
        .target(name: "RutisRCPHost", dependencies: [
            .product(name: "RutisRCP", package: "RCPTransport"),
            .product(name: "Rutis", package: "rutis"),
        ]),
        .testTarget(name: "RutisRCPHostTests", dependencies: ["RutisRCPHost"]),
    ])
