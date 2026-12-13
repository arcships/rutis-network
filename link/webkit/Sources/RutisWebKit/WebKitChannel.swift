import Foundation
import Rutis

/// A single document's rendezvous with the SDK's reader and writer. Neither
/// direction has a queue. Only the corresponding consumer may acknowledge.
@MainActor
final class WebKitChannel: RutisChannel, RutisLink {
    nonisolated static let limit = 16 << 20
    nonisolated let maxMessage = limit
    nonisolated let description = "webkit"

    typealias Acknowledge = @MainActor (Bool) -> Void
    typealias Deliver = (String, @escaping Acknowledge) -> Void

    let id: String
    private let timeout: Duration
    private let deliver: Deliver
    private let ended: (WebKitChannel) -> Void
    private var connected = false
    private var closed = false
    private var reader: CheckedContinuation<[UInt8]?, Never>?
    private var incoming: (bytes: [UInt8], reply: Acknowledge)?
    private var writer: CheckedContinuation<Void, Error>?
    private var readTimer: Task<Void, Never>?
    private var writeTimer: Task<Void, Never>?

    init(id: String, timeout: Duration, deliver: @escaping Deliver, ended: @escaping (WebKitChannel) -> Void) {
        self.id = id
        self.timeout = timeout
        self.deliver = deliver
        self.ended = ended
    }

    func connect() async throws -> any RutisChannel {
        guard !connected, !closed else { throw RutisLinkError.refused(reason: "document ended") }
        connected = true
        return self
    }

    func accept(_ encoded: String, reply: @escaping Acknowledge) {
        guard !closed, incoming == nil, !encoded.isEmpty,
              encoded.utf8.count <= 4 * ((maxMessage + 2) / 3),
              let bytes = Data(base64Encoded: encoded), bytes.count <= maxMessage,
              bytes.base64EncodedString() == encoded else {
            finish()
            reply(false)
            return
        }
        if let reader {
            self.reader = nil
            reader.resume(returning: Array(bytes))
            reply(true)
        } else {
            incoming = (Array(bytes), reply)
            readTimer = deadline()
        }
    }

    func receive() async throws -> [UInt8]? {
        guard !closed else { return nil }
        if let incoming {
            self.incoming = nil
            readTimer?.cancel()
            incoming.reply(true)
            return incoming.bytes
        }
        guard reader == nil else {
            finish()
            throw RutisChannelError("concurrent read")
        }
        return await withCheckedContinuation { reader = $0 }
    }

    func send(_ message: [UInt8]) async throws {
        guard !closed, writer == nil, !message.isEmpty, message.count <= maxMessage else {
            finish()
            throw RutisChannelError("WebKit cannot send frame")
        }
        try await withCheckedThrowingContinuation { continuation in
            writer = continuation
            writeTimer = deadline()
            deliver(Data(message).base64EncodedString()) { [weak self] ok in
                guard let self, let writer = self.writer else { return }
                guard ok else { return self.finish() }
                self.writer = nil
                self.writeTimer?.cancel()
                writer.resume()
            }
        }
    }

    private func deadline() -> Task<Void, Never> {
        Task { [weak self, timeout] in
            do { try await Task.sleep(for: timeout) } catch { return }
            self?.finish()
        }
    }

    nonisolated func close() {
        Task { @MainActor in finish() }
    }

    func finish() {
        guard !closed else { return }
        closed = true
        readTimer?.cancel()
        writeTimer?.cancel()
        reader?.resume(returning: nil)
        reader = nil
        writer?.resume(throwing: RutisChannelError("WebKit document closed"))
        writer = nil
        incoming?.reply(false)
        incoming = nil
        ended(self)
    }
}
