// swift-tools-version: 6.0
import PackageDescription
import Foundation

// Only the matrix stages this local checkout beside a disposable copy of the package.
let candidate = FileManager.default.fileExists(atPath: Context.packageDirectory + "/../candidate-sdk/Package.swift")

let package = Package(
    name: "RutisRCPHost",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [.library(name: "RutisRCPHost", targets: ["RutisRCPHost"])],
    dependencies: [
        .package(name: "RCPTransport", path: "../swift"),
        candidate ? .package(name: "rutis", path: "../candidate-sdk")
                  : .package(url: "https://github.com/arcships/rutis.git", exact: "0.25.0"),
    ],
    targets: [
        .target(name: "RutisRCPHost", dependencies: [
            .product(name: "RutisRCP", package: "RCPTransport"),
            .product(name: "Rutis", package: "rutis"),
        ]),
        .testTarget(name: "RutisRCPHostTests", dependencies: ["RutisRCPHost"],
                    swiftSettings: candidate ? [.define("RCP_CANDIDATE")] : []),
    ])
