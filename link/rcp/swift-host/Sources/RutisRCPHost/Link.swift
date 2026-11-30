import Foundation
import Rutis
import RutisRCP

/// A single RCP attempt per SDK connect. Supply an attempt for an accepted socket.
public actor RCPHostLink: RutisLink {
    public typealias Attempt = @Sendable (@escaping RCPLink.Open) async throws -> Void
    public nonisolated let description = "rcp"
    private let attempt: Attempt
    private var refreshing = false
    private var terminal: RCPError?

    public init(attempt: @escaping Attempt) { self.attempt = attempt }
    public init(limits: RCPLimits = .standard, row: RCPRow? = nil,
                provider: @escaping @Sendable () async throws -> RCPGrant) {
        attempt = { open in
            try await RCPLink.connect(limits: limits, provider: provider, row: row, open: open)
        }
    }

    private func admitted() { refreshing = false }
    private func classify(_ reason: RCPError) -> RutisLinkError {
        switch reason {
        case .credential, .expired:
            if refreshing { refreshing = false; return .refused(reason: reason.rawValue) }
            refreshing = true
            return .retry(reason: reason.rawValue)
        case .transport, .offline, .provider, .unavailable, .size, .restarted, .peerClosed:
            return .retry(reason: reason.rawValue)
        default: refreshing = false; return .refused(reason: reason.rawValue)
        }
    }

    private func ended(_ reason: RCPError) {
        switch reason {
        case .refused, .replaced, .revoked, .onlineExpired, .frame, .version: terminal = reason
        default: break
        }
    }

    public func connect() async throws -> any RutisChannel {
        if let reason = terminal {
            terminal = nil
            throw RutisLinkError.refused(reason: reason.rawValue)
        }
        let (admission, ready) = AsyncThrowingStream<RCPSender, Error>.makeStream()
        let (incoming, inbox) = AsyncThrowingStream<Delivery, Error>.makeStream(bufferingPolicy: .bufferingOldest(1))
        let worker = Task {
            defer { ready.finish(); inbox.finish() }
            do {
                try await attempt { sender in
                    try Task.checkCancellation()
                    await self.admitted()
                    ready.yield(sender)
                    ready.finish()
                    return RCPReceiver(receive: { bytes in
                        let (receipt, ack) = AsyncStream<Void>.makeStream()
                        guard case .enqueued = inbox.yield(Delivery(bytes: bytes, ack: ack)) else { throw CancellationError() }
                        // Do not read another RCP record until the SDK takes this one.
                        for await _ in receipt {}
                        try Task.checkCancellation()
                    }, ended: { reason in await self.ended(reason) })
                }
            } catch {
                if Task.isCancelled { ready.finish(throwing: CancellationError()); return }
                let reason = error as? RCPError ?? .transport
                ready.finish(throwing: classify(reason))
                if reason != .peerClosed { inbox.finish(throwing: RutisChannelError(reason.rawValue)) }
            }
        }
        do {
            return try await withTaskCancellationHandler {
                var iterator = admission.makeAsyncIterator()
                let sender = try await iterator.next()
                try Task.checkCancellation()
                guard let sender else { throw RutisLinkError.retry(reason: RCPError.transport.rawValue) }
                return HostChannel(sender: sender, incoming: incoming, worker: worker)
            } onCancel: { worker.cancel() }
        } catch { worker.cancel(); throw error }
    }
}

private struct Delivery: Sendable {
    let bytes: Data
    let ack: AsyncStream<Void>.Continuation
}

private final class HostChannel: RutisChannel {
    let sender: RCPSender
    let incoming: AsyncThrowingStream<Delivery, Error>
    let worker: Task<Void, Never>
    init(sender: RCPSender, incoming: AsyncThrowingStream<Delivery, Error>, worker: Task<Void, Never>) {
        self.sender = sender
        self.incoming = incoming
        self.worker = worker
    }
    var maxMessage: Int { sender.limits.maxMessage }
    func send(_ message: [UInt8]) async throws {
        guard !worker.isCancelled else { throw RutisChannelError(RCPError.done.rawValue) }
        do { try await sender.send(Data(message)) }
        catch is CancellationError { throw CancellationError() }
        catch { throw RutisChannelError((error as? RCPError ?? .transport).rawValue) }
    }
    func receive() async throws -> [UInt8]? {
        var iterator = incoming.makeAsyncIterator()
        guard let message = try await iterator.next() else { return nil }
        message.ack.finish()
        return Array(message.bytes)
    }
    func close() { worker.cancel() }
}
