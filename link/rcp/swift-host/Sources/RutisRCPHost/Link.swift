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
        let inbox = HostInbox()
        let worker = Task {
            defer { ready.finish(); inbox.finish() }
            do {
                try await attempt { sender in
                    try Task.checkCancellation()
                    await self.admitted()
                    ready.yield(sender)
                    ready.finish()
                    return RCPReceiver(receive: { bytes in
                        let receipt = try inbox.offer(bytes)
                        for await _ in receipt {}
                        try Task.checkCancellation()
                    }, ended: { reason in
                        await self.ended(reason)
                        inbox.finish(reason)
                    })
                }
            } catch {
                if Task.isCancelled { ready.finish(throwing: CancellationError()); return }
                let reason = error as? RCPError ?? .transport
                ready.finish(throwing: classify(reason))
                inbox.finish(reason)
            }
        }
        do {
            return try await withTaskCancellationHandler {
                var iterator = admission.makeAsyncIterator()
                let sender = try await iterator.next()
                try Task.checkCancellation()
                guard let sender else { throw RutisLinkError.retry(reason: RCPError.transport.rawValue) }
                return HostChannel(sender: sender, inbox: inbox, worker: worker)
            } onCancel: { worker.cancel() }
        } catch { worker.cancel(); throw error }
    }
}

/// The stream signals availability. The bytes stay in a single slot until the SDK
/// takes them or shutdown discards them. Both decisions use the same lock.
final class HostInbox: @unchecked Sendable {
    private struct Delivery {
        let bytes: Data
        let ack: AsyncStream<Void>.Continuation
    }

    private let lock = NSLock()
    private var pending: Delivery?
    private let (arrivals, notify) = AsyncThrowingStream<Void, Error>.makeStream(bufferingPolicy: .bufferingOldest(1))

    func offer(_ bytes: Data) throws -> AsyncStream<Void> {
        let (receipt, ack) = AsyncStream<Void>.makeStream()
        try lock.withLock {
            guard pending == nil, case .enqueued = notify.yield(()) else { throw CancellationError() }
            pending = Delivery(bytes: bytes, ack: ack)
        }
        return receipt
    }

    func receive() async throws -> [UInt8]? {
        for try await _ in arrivals {
            let delivery = lock.withLock {
                defer { pending = nil }
                return pending
            }
            if let delivery {
                delivery.ack.finish()
                return Array(delivery.bytes)
            }
        }
        return nil
    }

    func finish(_ reason: RCPError = .done) {
        lock.withLock {
            pending?.ack.finish()
            pending = nil
            switch reason {
            case .done, .peerClosed: notify.finish()
            default: notify.finish(throwing: RutisChannelError(reason.rawValue))
            }
        }
    }
}

final class HostChannel: RutisChannel {
    private let sender: RCPSender
    private let inbox: HostInbox
    private let worker: Task<Void, Never>
    init(sender: RCPSender, inbox: HostInbox, worker: Task<Void, Never>) {
        self.sender = sender
        self.inbox = inbox
        self.worker = worker
    }
    var maxMessage: Int { sender.limits.maxMessage }
    func send(_ message: [UInt8]) async throws {
        guard !worker.isCancelled else { throw RutisChannelError(RCPError.done.rawValue) }
        do { try await sender.send(Data(message)) }
        catch is CancellationError { throw CancellationError() }
        catch { throw RutisChannelError((error as? RCPError ?? .transport).rawValue) }
    }
    func receive() async throws -> [UInt8]? { try await inbox.receive() }
    func close() {
        worker.cancel()
        inbox.finish()
    }
}
