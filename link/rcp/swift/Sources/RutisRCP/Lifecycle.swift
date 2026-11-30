import Foundation

public struct RCPCursor: Sendable, Equatable {
    public let instance: UUID
    public let sequence: UInt64
    public init(instance: UUID, sequence: UInt64) { self.instance = instance; self.sequence = sequence }
}
public struct RCPEvent: Sendable {
    public let sequence, connection: UInt64
    public let stage, reason: String
}
public struct RCPEvents: Sendable {
    public let cursor: RCPCursor
    public let revision: UInt64
    public let active: UInt64?
    public let gap, ended: Bool
    public let events: [RCPEvent]
}

/// Owns one device grant across direct and relay reconnections.
public actor RCPRow {
    public let grantID: String
    private let instance = UUID()
    private var sequence: UInt64 = 0, revision: UInt64 = 1, connection: UInt64 = 0
    private var denied = false, ended = false
    private var history: [RCPEvent] = []
    private var worker: Task<Void, Error>?
    private var closing: String?
    private var observers: [UUID: AsyncStream<Void>.Continuation] = [:]
    public init(grantID: String) { self.grantID = grantID }
    private func record(_ stage: String, _ reason: String = "") {
        sequence += 1
        if history.count == 128 { history.removeFirst() }
        history.append(.init(sequence: sequence, connection: connection, stage: stage, reason: reason))
        for observer in observers.values { observer.yield(()) }
    }
    public func events(after cursor: RCPCursor? = nil) -> RCPEvents {
        let seq = cursor?.sequence ?? 0
        let gap = cursor?.instance != instance || seq > sequence || seq < (history.first?.sequence ?? 1) - 1
        return .init(cursor: .init(instance: instance, sequence: sequence), revision: revision,
                     active: worker == nil ? nil : connection, gap: gap, ended: ended && worker == nil,
                     events: gap ? [] : history.filter { $0.sequence > seq })
    }
    public func waitEvents(after cursor: RCPCursor) async throws -> RCPEvents {
        let initial = events(after: cursor)
        if initial.gap || initial.ended || initial.cursor != cursor { return initial }
        let id = UUID()
        let stream = AsyncStream<Void>(bufferingPolicy: .bufferingNewest(1)) { observers[id] = $0 }
        defer { observers.removeValue(forKey: id)?.finish() }
        for await _ in stream { break }
        try Task.checkCancellation()
        return events(after: cursor)
    }
    public func setGrant(instance id: UUID, revision expected: UInt64, allow: Bool) async throws {
        guard id == instance && revision == expected && !ended else { throw RCPError.revisionConflict }
        denied = !allow; revision += 1; record("policy", allow ? "authorized" : "revoked")
        if !allow { await stop("revoked") }
    }
    public func close(instance id: UUID, connection target: UInt64) async throws {
        guard id == instance else { throw RCPError.revisionConflict }
        if connection == target { await stop("closed") }
    }
    public func unload() async { ended = true; record("unload"); await stop("stopped") }
    private func stop(_ reason: String) async {
        guard let task = worker else { return }
        if closing == nil { closing = reason }
        task.cancel()
        _ = await task.result
    }
    func attached() { if !ended && !denied && closing == nil { record("attached") } }
    func attempt(_ block: @escaping @Sendable () async throws -> Void) async throws {
        guard !ended && !denied else { throw RCPError.revoked }
        guard worker == nil else { throw RCPError.unavailable }
        closing = nil; connection += 1; record("attempt")
        let task = Task {
            do { try Task.checkCancellation(); try await block(); finish("closed") }
            catch { finish((error as? RCPError)?.rawValue ?? (Task.isCancelled ? "stopped" : "transport-error")); throw error }
        }
        worker = task
        try await withTaskCancellationHandler { try await task.value } onCancel: { task.cancel() }
    }
    private func finish(_ reason: String) { worker = nil; record("ended", closing ?? reason) }
}
