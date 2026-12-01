import Foundation
import Rutis
import RutisRCP
import RutisRCPHost
import XCTest

@RutisService
private final class HostProbe: @unchecked Sendable {
    private let lock = NSLock()
    private var calls = 0
    func reflect(_ value: String) -> String { lock.withLock { calls += 1 }; return value }
    func count() -> Int { lock.withLock { calls } }
}

private struct Fixture: Decodable {
    let address: URL
    let role, peer, readyFile: String
    let id, peerService: String?
    let privateKey, peerKey, binding: Data
}

private final class Attempts: @unchecked Sendable {
    private let lock = NSLock()
    private var value = 0
    func add() { lock.withLock { value += 1 } }
    var count: Int { lock.withLock { value } }
}

final class InteropTests: XCTestCase {
    func testHostPeer() async throws {
        guard let path = ProcessInfo.processInfo.environment["RCP_FIXTURE"] else { throw XCTSkip("run the RCP host matrix") }
        let f = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: URL(fileURLWithPath: path)))
        let dir = URL(fileURLWithPath: f.readyFile)
        let id = f.id ?? "swift"
        let service = f.peerService ?? f.peer
        let attempts = Attempts()
        let cleanups = Attempts()
        let grant = RCPGrant(address: f.address, role: f.role == "client" ? .client : .daemon,
                             privateKey: f.privateKey, peerKey: f.peerKey, binding: f.binding,
                             expiresAt: Date(timeIntervalSinceNow: 300))
        let row = RCPRow(grantID: "host-test")
        let link = RCPHostLink(limits: try RCPLimits(maxMessage: 1 << 20, heartbeatMillis: 10_000), row: row) { attempts.add(); return grant }
        let (installed, context) = AsyncStream<Rutis.Ctx>.makeStream()
        let (unloaded, cleanup) = AsyncStream<Void>.makeStream()
        let plugin = Rutis.define(Plugin(name: "probe", optional: [service]) { ctx in
            ctx.provide(id, HostProbe())
            ctx.effect { cleanups.add(); cleanup.finish() }
            context.yield(ctx)
            try Data("ok".utf8).write(to: dir.appendingPathComponent("swift.installed"))
        })
#if RCP_CANDIDATE
        let app = try RutisApp(plugins: [plugin], link: link, id: id, servicesOnly: f.peer != "go")
#else
        let app = try RutisApp(plugins: [plugin], link: link, id: id)
#endif
        try await app.start()
        do {
            for await state in app.states { if case .connected = state { break } }
            try Data("ok".utf8).write(to: dir.appendingPathComponent("swift.connected"))
            if f.peer != "go" {
                while !FileManager.default.fileExists(atPath: dir.appendingPathComponent("swift.installed").path) {
                    if FileManager.default.fileExists(atPath: dir.appendingPathComponent("stop").path) {
                        await app.stop()
                        XCTAssertEqual(attempts.count, 1)
                        return
                    }
                    try await Task.sleep(for: .milliseconds(25))
                }
            }
            var it = installed.makeAsyncIterator()
            let next = await it.next()
            let ctx = try XCTUnwrap(next)
            var remote = try ctx.get(service)
            while remote == nil { try await Task.sleep(for: .milliseconds(25)); remote = try ctx.get(service) }
            let client = try XCTUnwrap(remote)
            let pattern = "visible-only-at-the-rutis-endpoints-swift/"
            let size = 17 << 20
            let value = String(String(repeating: pattern, count: size / pattern.count + 1).prefix(size))
            let result = try await client.call("reflect", values: [value], as: String.self)
            XCTAssertTrue(result == value)
            let count = try await client.call("count", values: [], as: Int.self)
            XCTAssertEqual(count, 1)
            XCTAssertEqual(attempts.count, 1)
            try Data("ok".utf8).write(to: dir.appendingPathComponent("swift.done"))
            while !FileManager.default.fileExists(atPath: dir.appendingPathComponent("stop").path) {
                func flag(_ name: String) -> URL { dir.appendingPathComponent(name) }
                if FileManager.default.fileExists(atPath: flag("revoke-A").path) && !FileManager.default.fileExists(atPath: flag("A-ended").path) {
                    let before = await row.events()
                    let active = try XCTUnwrap(before.active)
                    try await row.setGrant(instance: before.cursor.instance, revision: before.revision, allow: false)
                    let after = await row.events(after: before.cursor)
                    XCTAssertNil(after.active)
                    XCTAssertEqual(after.events.filter { $0.connection == active && $0.stage == "ended" && $0.reason == "revoked" }.count, 1)
                    XCTAssertEqual(attempts.count, 1)
                    try Data().write(to: flag("A-ended"))
                }
                if FileManager.default.fileExists(atPath: flag("check-B").path) && !FileManager.default.fileExists(atPath: flag("B-passed").path) {
                    let echoed = try await client.call("reflect", values: ["sibling-after-revoke"], as: String.self)
                    let count = try await client.call("count", values: [], as: Int.self)
                    let current = await row.events()
                    XCTAssertEqual(echoed, "sibling-after-revoke")
                    XCTAssertEqual(count, 2)
                    XCTAssertNotNil(current.active)
                    XCTAssertEqual(attempts.count, 1)
                    try Data().write(to: flag("B-passed"))
                }
                try await Task.sleep(for: .milliseconds(25))
            }
        } catch { await app.stop(); throw error }
        await app.stop()
        for await _ in unloaded {}
        XCTAssertEqual(cleanups.count, 1)
        XCTAssertEqual(attempts.count, 1)
    }
}
