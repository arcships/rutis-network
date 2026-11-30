import Rutis
import RutisRCP
import RutisRCPHost
import XCTest

final class LinkTests: XCTestCase {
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
