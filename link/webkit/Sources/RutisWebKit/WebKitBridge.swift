import Foundation
import Rutis
import WebKit

/// Install before the first load, with a dedicated user content controller.
/// Only the main frame of the configured origin can start a services-only app.
@MainActor
public final class WebKitBridge: NSObject, WKNavigationDelegate, WKScriptMessageHandlerWithReply {
    public enum InstallationError: Error {
        case invalidOrigin, navigationDelegateInUse, invalidTimeout
    }

    private weak var view: WKWebView?
    private let origin: URL
    private let id: String
    private let peer: String
    private let plugins: [Rutis.Definition]
    private let timeout: Duration
    private var committed = false
    private var opening: (ticket: UUID, token: String, reply: WebKitChannel.Acknowledge, timer: Task<Void, Never>)?
    private var channel: WebKitChannel?
    private var app: RutisApp?
    private var retiring: Task<Void, Never>?

    public init(webView: WKWebView, origin: URL, id: String, peer: String,
                plugins: [Rutis.Definition], frameTimeout: Duration = .seconds(30)) throws {
        guard let scheme = origin.scheme, !scheme.isEmpty,
              let host = origin.host, !host.isEmpty, origin.user == nil, origin.password == nil,
              origin.path.isEmpty || origin.path == "/", origin.query == nil, origin.fragment == nil,
              !origin.isFileURL, origin.port != 0 else { throw InstallationError.invalidOrigin }
        guard webView.navigationDelegate == nil else { throw InstallationError.navigationDelegateInUse }
        guard frameTimeout > .zero else { throw InstallationError.invalidTimeout }
        self.view = webView
        self.origin = origin
        self.id = id
        self.peer = peer
        self.plugins = plugins
        self.timeout = frameTimeout
        super.init()
        webView.navigationDelegate = self
        webView.configuration.userContentController.addScriptMessageHandler(self, contentWorld: .page, name: "rutis")
    }

    deinit {
        channel?.close()
        if let app { Task { await app.stop() } }
    }

    /// Unregister the handler, close the active document and await plugin cleanup.
    public func close() async {
        if let view {
            view.configuration.userContentController.removeScriptMessageHandler(forName: "rutis", contentWorld: .page)
            if view.navigationDelegate === self { view.navigationDelegate = nil }
        }
        invalidate()
        view = nil
        await retiring?.value
    }

    public func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        if webView === view { invalidate() }
    }

    public func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        guard webView === view else { return }
        invalidate()
        committed = true
    }

    public func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        if webView === view { invalidate() }
    }

    private func invalidate() {
        committed = false
        cancelOpening()
        channel?.finish()
    }

    private func admits(_ frame: WKFrameInfo) -> Bool {
        guard frame.isMainFrame, frame.webView === view else { return false }
        let actual = frame.securityOrigin
        guard actual.protocol == origin.scheme?.lowercased(),
              actual.host == origin.host?.lowercased() else { return false }
        // WebKit reports zero when the URL uses the scheme's default port.
        guard frame.request.url?.port != 0 else { return false }
        let standard = ["http": 80, "https": 443][actual.protocol] ?? 0
        return (actual.port == 0 ? standard : actual.port) == (origin.port ?? standard)
    }

    public func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage,
                                      replyHandler: @escaping @MainActor (Any?, String?) -> Void) {
        guard let view, message.webView === view, committed, admits(message.frameInfo),
              let body = message.body as? [String: String], let kind = body["kind"],
              let token = body["id"], token.utf8.count == 32,
              token.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) })
        else { return replyHandler(false, nil) }

        if kind == "open", body.count == 2, channel == nil, opening == nil {
            admit(token, frame: message.frameInfo) { replyHandler($0, nil) }
            return
        }
        if kind == "close", body.count == 2, token == opening?.token {
            cancelOpening()
            return replyHandler(true, nil)
        }
        guard let channel, token == channel.id else { return replyHandler(false, nil) }
        switch kind {
        case "data":
            guard body.count == 3, let encoded = body["data"] else {
                channel.finish()
                return replyHandler(false, nil)
            }
            channel.accept(encoded) { replyHandler($0, nil) }
        case "close" where body.count == 2:
            channel.finish()
            replyHandler(true, nil)
        default:
            replyHandler(false, nil)
        }
    }

    private func cancelOpening() {
        let pending = opening
        opening = nil
        pending?.timer.cancel()
        pending?.reply(false)
    }

    private func admit(_ token: String, frame: WKFrameInfo, reply: @escaping WebKitChannel.Acknowledge) {
        let ticket = UUID()
        let timer = Task { [weak self, timeout] in
            do { try await Task.sleep(for: timeout) } catch { return }
            if self?.opening?.ticket == ticket { self?.cancelOpening() }
        }
        opening = (ticket, token, reply, timer)
        Task { [weak self, retiring] in
            // Never overlap plugin installations. Navigation revokes the ticket
            // even if the old app is stopping or WebKit is still evaluating JS.
            await retiring?.value
            guard self?.opening?.ticket == ticket else { return }
            let current = try? await self?.view?.callAsyncJavaScript(
                "return globalThis.__rutisWebKitReceive?.id === id",
                arguments: ["id": token], in: frame, contentWorld: .page)
            guard let self, let attempt = self.opening, attempt.ticket == ticket else { return }
            self.opening = nil
            attempt.timer.cancel()
            guard current as? Bool == true, self.channel == nil else { return attempt.reply(false) }
            let opened = await self.open(token, frame: frame)
            attempt.reply(opened)
        }
    }

    private func open(_ token: String, frame: WKFrameInfo) async -> Bool {
        let link = WebKitChannel(id: token, timeout: timeout) { [weak self] data, reply in
            guard let self else { return reply(false) }
            self.send(["kind": "data", "id": token, "data": data], to: frame, reply: reply)
        } ended: { [weak self] link in
            guard let self, self.channel === link else { return }
            self.send(["kind": "close", "id": token], to: frame) { _ in }
            self.channel = nil
            self.retiring = Task { [app = self.app] in await app?.stop() }
            self.app = nil
        }
        do {
            let app = try RutisApp(plugins: plugins, link: link, id: id, servicesOnly: true, peer: peer)
            self.channel = link
            self.app = app
            try await app.start()
            return channel === link
        } catch {
            link.finish()
            return false
        }
    }

    private func send(_ message: [String: String], to frame: WKFrameInfo,
                      reply: @escaping WebKitChannel.Acknowledge) {
        guard let view else { return reply(false) }
        // Bind arguments, never interpolate page-controlled strings into source.
        view.callAsyncJavaScript("""
            const receive = globalThis.__rutisWebKitReceive;
            return receive?.id === message.id && (await receive(message)) === true;
            """, arguments: ["message": message], in: frame, in: .page) { result in
            reply((try? result.get()) as? Bool == true)
        }
    }
}
