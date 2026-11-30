import CryptoKit
import Rutis
@testable import RutisRCP
@testable import RutisRCPHost
import XCTest

final class LinkTests: XCTestCase {
    func testChannelCloseDiscardsPendingDelivery() async throws {
        struct UnusedSocket: RCPBinarySocket {
            func setReadLimit(_ bytes: Int) {}
            func abort() {}
            func read() async throws -> Data { throw RCPError.transport }
            func write(_ bytes: Data) async throws { throw RCPError.transport }
        }

        let sender = RCPSender(Direction(key: SymmetricKey(size: .bits256), limit: 1024), .standard, UnusedSocket())
        let inbox = HostInbox()
        let channel = HostChannel(sender: sender, inbox: inbox, worker: Task {})
        let receipt = try inbox.offer(Data([1]))
        channel.close()
        channel.close()
        let value = try await channel.receive()
        XCTAssertNil(value)
        for await _ in receipt {}
        XCTAssertThrowsError(try inbox.offer(Data([2])))
    }

    func testTerminalReasonSurvivesDiscardAndCleanup() async throws {
        let inbox = HostInbox()
        _ = try inbox.offer(Data([1]))
        inbox.finish(.revoked)
        inbox.finish()
        do {
            _ = try await inbox.receive()
            XCTFail("expected revocation")
        } catch let error as RutisChannelError {
            XCTAssertEqual(error.reason, RCPError.revoked.rawValue)
        }
    }

    func testRefreshOncePerRun() async throws {
        let link = RCPHostLink { _ in throw RCPError.expired }
        for shouldRetry in [true, false, true] {
            do {
                _ = try await link.connect()
                XCTFail("expired credentials admitted")
            } catch RutisLinkError.retry(let reason) {
                XCTAssertTrue(shouldRetry)
                XCTAssertEqual(reason, RCPError.expired.rawValue)
            } catch RutisLinkError.refused(let reason) {
                XCTAssertFalse(shouldRetry)
                XCTAssertEqual(reason, RCPError.expired.rawValue)
            }
        }
    }

    func testStopCancelsAdmission() async throws {
        let (entered, start) = AsyncStream<Void>.makeStream()
        let (ended, stop) = AsyncStream<Void>.makeStream()
        let link = RCPHostLink { _ in
            start.finish()
            defer { stop.finish() }
            try await Task.sleep(for: .seconds(5))
            XCTFail("admission survived cancellation")
        }
        let pending = Task { try await link.connect() }
        for await _ in entered {}
        pending.cancel()
        do {
            _ = try await pending.value
            XCTFail("cancelled connection admitted")
        } catch is CancellationError {}
        for await _ in ended {}
    }
}
