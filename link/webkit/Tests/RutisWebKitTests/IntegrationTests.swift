#if os(macOS)
import AppKit
import Rutis
import RutisWebKit
import WebKit
@testable import WebKitExample
import XCTest

@MainActor
private final class Assets: NSObject, WKURLSchemeHandler {
    let files: [String: Data]

    override init() {
        let base = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent()
        let assets = ProcessInfo.processInfo.environment["RUTIS_WEBKIT_ASSETS"].map { URL(fileURLWithPath: $0) }
        var modules = [String: Data]()
        for url in [(assets ?? base.appendingPathComponent("../page/dist")).appendingPathComponent("page.mjs"),
                    (assets ?? base.appendingPathComponent("web/dist")).appendingPathComponent("webkit.js"),
                    base.appendingPathComponent("web/example/example.mjs"),
                    base.appendingPathComponent("../messageport/test/browser/services.mjs")] {
            do { modules["/" + url.lastPathComponent] = try Data(contentsOf: url) }
            catch { XCTFail("Missing \(url). Build the web packages before running integration tests.") }
        }
        files = modules
    }

    func webView(_ webView: WKWebView, start task: any WKURLSchemeTask) {
        guard let url = task.request.url else { return }
        let html: String
        switch url.path {
        case "/parent":
            html = """
            <!doctype html><script>
            window.addEventListener('message', event => window.failure = event.data)
            </script><iframe src="/"></iframe>
            """
        case "/manual":
            html = "<!doctype html><body>Waiting for startup</body>"
        default:
            html = """
            <!doctype html><script type="module">
            try {
              await import('./example.mjs')
              await demo.ready
            } catch (e) {
              window.failure = String(e)
              if (parent !== window) parent.postMessage(window.failure, '*')
            }
            </script>
            """
        }
        let module = files[url.path]
        let data = module ?? Data(html.utf8)
        let type = module == nil ? "text/html" : "text/javascript"
        task.didReceive(URLResponse(url: url, mimeType: type, expectedContentLength: data.count,
                                    textEncodingName: "utf-8"))
        task.didReceive(data)
        task.didFinish()
    }
    func webView(_ webView: WKWebView, stop task: any WKURLSchemeTask) {}
}

@MainActor
private final class Fixture {
    let view: WKWebView
    let example = Example()
    let bridge: WebKitBridge
    let url = URL(string: "rutis://app/")!

    init() throws {
        _ = NSApplication.shared
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.setURLSchemeHandler(Assets(), forURLScheme: "rutis")
        view = WKWebView(frame: .zero, configuration: config)
        bridge = try example.attach(to: view, origin: url)
    }

    func js(_ body: String, _ arguments: [String: Any] = [:]) async throws -> Any? {
        try await view.callAsyncJavaScript(body, arguments: arguments, contentWorld: .page)
    }

    func until(_ description: String, _ condition: () async throws -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(10)
        while ContinuousClock.now < deadline {
            if try await condition() { return }
            try await Task.sleep(for: .milliseconds(20))
        }
        throw RutisChannelError("timed out waiting for " + description)
    }

    func ready(after oldID: String? = nil) async throws {
        try await until("services") {
            guard !view.isLoading, view.url != nil else { return false }
            if let error = try await js("return window.failure") as? String { throw RutisChannelError(error) }
            guard let current = try await js("return window.demo?.link.id") as? String,
                  current != oldID, try example.context?.get("updates") != nil else { return false }
            return try await js("return demo.endpoint.remoteServices().includes('swift')") as? Bool == true
        }
    }

    func holdUpdate() async throws -> Task<Bool, Error> {
        _ = try await js("demo.pause()")
        let task = Task { try await example.publish("held") }
        try await until("page backpressure") {
            try await js("return demo.waiting") as? Bool == true
        }
        return task
    }
}

final class IntegrationTests: XCTestCase {
    @MainActor
    func testBidirectionalRPCAndNativePush() async throws {
        let f = try Fixture()
        f.view.load(URLRequest(url: f.url))
        try await f.ready()
        let result = try await f.js("return await demo.endpoint.call('swift','echo','hello')")
        XCTAssertEqual(result as? String, "swift/hello")
        let page = try XCTUnwrap(f.example.context?.get("page"))
        let echo = try await page.call("echo", values: ["hello"], as: String.self)
        XCTAssertEqual(echo, "page/hello")
        let nested = try await page.call("roundTrip", values: ["swift", "nested"], as: String.self)
        XCTAssertEqual(nested, "swift/nested")

        // No JS request is pending when a native event arrives.
        let sent = try await f.example.publish("event")
        XCTAssertTrue(sent)
        let held = try await f.holdUpdate()
        var updates = try await f.js("return demo.updates")
        XCTAssertEqual(updates as? [String], ["event"])
        _ = try await f.js("demo.resume()")
        let delivered = try await held.value
        XCTAssertTrue(delivered)
        updates = try await f.js("return demo.updates")
        XCTAssertEqual(updates as? [String], ["event", "held"])
        await f.bridge.close()
        XCTAssertNil(f.example.context)
    }

    @MainActor
    func testReloadAndUnloadIsolateTwoViews() async throws {
        let a = try Fixture()
        let b = try Fixture()
        a.view.load(URLRequest(url: a.url))
        b.view.load(URLRequest(url: b.url))
        try await a.ready()
        try await b.ready()
        let original = try await a.js("return demo.link.id")
        let oldID = try XCTUnwrap(original as? String)
        let oldPage = try XCTUnwrap(a.example.context?.get("page"))
        let sibling = try XCTUnwrap(b.example.context)
        let held = try await a.holdUpdate()
        a.view.reload()
        try await a.ready(after: oldID)
        do {
            _ = try await held.value
            XCTFail("reload did not cancel the pending update")
        } catch {}
        do {
            _ = try await oldPage.call("echo", values: ["stale"], as: String.self)
            XCTFail("the prior document retained a usable client")
        } catch {}
        let stale = try await a.js("""
            const late = {kind: 'close', id: old}
            return [await webkit.messageHandlers.rutis.postMessage(late),
                    await __rutisWebKitReceive(late)]
            """, ["old": oldID])
        XCTAssertEqual(stale as? [Bool], [false, false])
        let delivered = try await a.example.publish("fresh")
        XCTAssertTrue(delivered)
        let values = try await a.js("return demo.updates")
        XCTAssertEqual(values as? [String], ["fresh"])

        let blocked = try await a.holdUpdate()
        await a.bridge.close()
        await a.bridge.close()
        do {
            _ = try await blocked.value
            XCTFail("unload did not cancel the pending update")
        } catch {}
        XCTAssertNil(a.example.context)
        XCTAssertNil(a.view.navigationDelegate)
        try await a.until("handler removal") {
            try await a.js("return !window.__rutisWebKitReceive && !window.webkit?.messageHandlers?.rutis") as? Bool == true
        }
        XCTAssertTrue(b.example.context === sibling)
        let response = try await b.js("return await demo.endpoint.call('swift', 'echo', 'sibling')")
        XCTAssertEqual(response as? String, "swift/sibling")
        let siblingPush = try await b.example.publish("only-b")
        XCTAssertTrue(siblingPush)
        let siblingUpdates = try await b.js("return demo.updates")
        XCTAssertEqual(siblingUpdates as? [String], ["only-b"])
        await b.bridge.close()
    }

    @MainActor
    func testWrongOriginAndSameOriginChildCannotConnect() async throws {
        for address in ["rutis://other/", "rutis://app:99/", "rutis://app/parent"] {
            let f = try Fixture()
            f.view.load(URLRequest(url: try XCTUnwrap(URL(string: address))))
            try await f.until("admission refusal at " + address) {
                guard !f.view.isLoading, f.view.url != nil else { return false }
                return try await f.js("return window.failure") as? String == "Error: WebKit admission refused"
            }
            XCTAssertNil(f.example.context)
            await f.bridge.close()
        }
    }

    @MainActor
    func testDelayedStartupAndProcessTerminationCallback() async throws {
        let f = try Fixture()
        f.view.load(URLRequest(url: f.url.appendingPathComponent("manual")))
        try await f.until("blank page") { !f.view.isLoading && f.view.url != nil }
        XCTAssertNil(f.example.context)
        _ = try await f.js("await import('./example.mjs'); await demo.ready")
        try await f.ready()
        let held = try await f.holdUpdate()
        _ = try await f.js("""
            demo.endpoint.call('swift', 'echo', 'waiting')
                .then(() => window.outcome = 'resolved', () => window.outcome = 'rejected')
            """)
        // Exercise the public delegate hook without using private WebKit SPI.
        f.bridge.webViewWebContentProcessDidTerminate(f.view)
        try await f.until("plugin unload") { f.example.context == nil }
        try await f.until("rejected JS request") { try await f.js("return window.outcome") as? String == "rejected" }
        do {
            _ = try await held.value
            XCTFail("process termination did not cancel the pending update")
        } catch {}
        f.view.load(URLRequest(url: f.url))
        try await f.ready()
        _ = try await f.js("await demo.close()")
        try await f.until("page close") { f.example.context == nil }
        await f.bridge.close()
    }
}
#endif
