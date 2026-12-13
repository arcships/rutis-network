import Foundation
import Rutis
@testable import RutisWebKit
import XCTest

final class ChannelTests: XCTestCase {
    @MainActor
    func testReaderControlsAcknowledgementAndCloseWakesWaiters() async throws {
        var acknowledgements: [Bool] = []
        var ended = 0
        let link = WebKitChannel(id: "test", timeout: .seconds(1), deliver: { _, _ in XCTFail() },
                                 ended: { _ in ended += 1 })
        _ = try await link.connect()
        link.accept("AQID") { acknowledgements.append($0) }
        XCTAssertTrue(acknowledgements.isEmpty)
        let bytes = try await link.receive()
        XCTAssertEqual(bytes, [1, 2, 3])
        XCTAssertEqual(acknowledgements, [true])

        link.accept("AQ==") { acknowledgements.append($0) }
        link.accept("Ag==") { acknowledgements.append($0) }
        XCTAssertEqual(acknowledgements, [true, false, false])
        let end = try await link.receive()
        XCTAssertNil(end)
        link.finish()
        XCTAssertEqual(ended, 1)
        do {
            _ = try await link.connect()
            XCTFail("a closed document must not reconnect")
        } catch RutisLinkError.refused {}
    }

    @MainActor
    func testTimeoutUnblocksBothDirectionsAndIgnoresLateReply() async throws {
        var late: WebKitChannel.Acknowledge?
        var ended = 0
        let link = WebKitChannel(id: "test", timeout: .milliseconds(40)) { encoded, reply in
            XCTAssertEqual(encoded, "AP8=")
            late = reply
        } ended: { _ in ended += 1 }
        let reader = Task { try await link.receive() }
        do {
            try await link.send([0, 255])
            XCTFail("missing acknowledgement succeeded")
        } catch is RutisChannelError {}
        let end = try await reader.value
        XCTAssertNil(end)
        let reply = try XCTUnwrap(late)
        reply(true)
        XCTAssertEqual(ended, 1)
    }

    @MainActor
    func testRejectsInvalidAndOversizedFrames() async throws {
        // The largest permitted base64 length can decode to two extra bytes.
        let tooLarge = String(repeating: "A", count: 4 * ((WebKitChannel.limit + 2) / 3))
        for data in ["", "!!", "YQ==\n", "YR==", tooLarge] {
            let link = WebKitChannel(id: "test", timeout: .seconds(1), deliver: { _, _ in XCTFail() }, ended: { _ in })
            var accepted: Bool?
            link.accept(data) { accepted = $0 }
            XCTAssertEqual(accepted, false)
            let end = try await link.receive()
            XCTAssertNil(end)
        }
        let link = WebKitChannel(id: "test", timeout: .seconds(1), deliver: { _, _ in XCTFail() }, ended: { _ in })
        do {
            try await link.send([UInt8](repeating: 0, count: WebKitChannel.limit + 1))
            XCTFail("oversized frame was delivered")
        } catch is RutisChannelError {}
    }
}
