import Rutis
import RutisWebKit
import WebKit

@RutisService
private final class Echo: Sendable {
    func echo(_ value: String) -> String { "swift/" + value }
}

/// Keep one instance per view. Install the bridge before loading the page.
@MainActor
final class Example {
    private(set) var context: Rutis.Ctx?

    func attach(to view: WKWebView, origin: URL) throws -> WebKitBridge {
        try WebKitBridge(webView: view, origin: origin, id: "swift", peer: "page", plugins: [plugin()])
    }

    private nonisolated func plugin() -> Rutis.Definition {
        Rutis.define(Plugin(name: "example", optional: ["page", "updates"]) { [weak self] ctx in
            ctx.provide("swift", Echo())
            await self?.installed(ctx)
            ctx.effect { [weak self] in await self?.unloaded(ctx) }
        })
    }

    private func installed(_ ctx: Rutis.Ctx) { context = ctx }
    private func unloaded(_ ctx: Rutis.Ctx) {
        if context === ctx { context = nil }
    }

    /// Call from a native event even when the page has no request in flight.
    func publish(_ value: String) async throws -> Bool {
        guard let updates = try context?.get("updates") else { return false }
        return try await updates.call("publish", values: [value], as: Bool.self)
    }
}
