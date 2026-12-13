package arcships.messageport

import android.graphics.Bitmap
import android.net.Uri
import android.util.Log
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.test.platform.app.InstrumentationRegistry
import arcships.rutis.*
import java.util.concurrent.FutureTask
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.first
import org.junit.Assert.*
import org.junit.Test

@RutisService
class NativeEcho(private val label: String) {
    fun echo(value: String) = "$label/$value"
}

@RutisClient
interface Page {
    suspend fun echo(value: String): String
    suspend fun roundTrip(peer: String, value: String): String
    suspend fun knows(name: String): Boolean
}

@RutisClient
interface Updates {
    suspend fun publish(value: String): String
}

private val instrumentation get() = InstrumentationRegistry.getInstrumentation()
private val origin = Uri.parse("https://appassets.androidplatform.net")
private fun <T> ui(action: () -> T): T {
    val task = FutureTask(action)
    instrumentation.runOnMainSync(task)
    return task.get()
}

private class Document {
    private var active: WebViewPortLink? = null
    private var loaded = CompletableDeferred<Unit>()
    private val view = ui {
        WebView(instrumentation.targetContext).apply {
            settings.javaScriptEnabled = true
            settings.allowFileAccess = false
            settings.blockNetworkLoads = true
            webViewClient = object : WebViewClient() {
                override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest): WebResourceResponse {
                    val url = request.url
                    val name = url.lastPathSegment
                    if (url.scheme != origin.scheme || url.authority != origin.authority ||
                        name !in setOf("index.html", "peer.mjs", "services.mjs", "port.mjs", "endpoint.mjs")
                    ) return WebResourceResponse("text/plain", "utf-8", null)
                    val type = if (name == "index.html") "text/html" else "application/javascript"
                    return WebResourceResponse(type, "utf-8", instrumentation.context.assets.open(name!!))
                }

                override fun onPageStarted(view: WebView, url: String, icon: Bitmap?) {
                    active?.close()
                    active = null
                }

                override fun onPageFinished(view: WebView, url: String) {
                    loaded.complete(Unit)
                }
            }
        }
    }

    suspend fun evaluate(expression: String): String {
        val result = CompletableDeferred<String>()
        ui { view.evaluateJavascript(expression) { result.complete(it) } }
        return result.await()
    }

    suspend fun load(suffix: String = "") {
        val ready = CompletableDeferred<Unit>()
        ui {
            loaded = ready
            view.loadUrl("$origin/index.html$suffix")
        }
        ready.await()
        assertEquals("true", evaluate("window.ready"))
    }

    fun attach(): WebViewPortLink = ui {
        check(active == null)
        val denied = runCatching { WebViewPortLink.open(view, Uri.parse("https://wrong.example")) }
        check(denied.exceptionOrNull() is IllegalArgumentException)
        WebViewPortLink.open(view, origin).also { active = it }
    }

    fun destroy() = ui {
        active?.close()
        view.destroy()
    }
}

private class Peer(link: WebViewPortLink, label: String) {
    private val installed = CompletableDeferred<Ctx>()
    private val plugin = Rutis.define<Rutis.NoConfig>(
        name = "probe", optional = listOf("page", "updates")
    ) { ctx, _ ->
        ctx.provide("native", NativeEcho(label))
        installed.complete(ctx)
    }
    val app = RutisApp(
        plugins = listOf(plugin), link = link, id = label, servicesOnly = true,
        log = { Log.d("WebViewPortTest", it) }
    ).also { it.start() }

    suspend fun <T : Any> service(name: String, type: Class<T>): T {
        val ctx = installed.await()
        while (true) {
            ctx.get(name, type)?.let { return it }
            delay(20)
        }
    }

    suspend fun checkBothWays(label: String): Page {
        val page = service("page", Page::class.java)
        while (!page.knows("native")) delay(20)
        assertEquals("page/hello", page.echo("hello"))
        assertEquals("$label/回声", page.roundTrip("native", "回声"))
        return page
    }
}

class WebViewPortTest {
    @Test
    fun pageCallsKotlinAndReceivesIndependentPushAcrossNavigation() = runBlocking {
        withTimeout(45_000) {
            val a = Document()
            val b = Document()
            val peers = mutableListOf<Peer>()
            fun Document.start(label: String) = Peer(attach(), label).also { peers.add(it) }
            try {
                a.load()
                b.load()
                val first = a.start("first")
                val second = b.start("second")
                val oldPage = first.checkBothWays("first")
                val sibling = second.checkBothWays("second")
                val updates = first.service("updates", Updates::class.java)
                assertEquals("delivered", updates.publish("event-1"))
                assertEquals("\"event-1\"", a.evaluate("window.latest"))

                a.load("?new")
                first.app.state.first { it is RutisState.Stopped }
                val fresh = a.start("fresh")
                fresh.checkBothWays("fresh")
                assertTrue(runCatching { oldPage.echo("late") }.isFailure)
                assertTrue(runCatching { updates.publish("late") }.isFailure)
                assertEquals("true", a.evaluate("window.latest === undefined"))
                assertEquals("second/live", sibling.roundTrip("native", "live"))
            } finally {
                peers.forEach { it.app.stop() }
                a.destroy()
                b.destroy()
            }
        }
    }

    @Test
    fun duplicateAckEndsTheChannel() = runBlocking {
        withTimeout(15_000) {
            val document = Document()
            try {
                document.load("#invalid")
                val channel = document.attach().connect()
                channel.send(byteArrayOf(1))
                assertNull(channel.receive())
                assertTrue(runCatching { channel.send(byteArrayOf(1)) }.exceptionOrNull() is RutisChannelException)
            } finally {
                document.destroy()
            }
        }
    }

    @Test
    fun closingDuringBackpressureWakesTheWriterAndReader() = runBlocking {
        withTimeout(15_000) {
            val document = Document()
            try {
                document.load("#slow")
                val link = document.attach()
                val channel = link.connect()
                val writer = async { runCatching { channel.send(byteArrayOf(1, 2, 3)) } }
                val reader = async { channel.receive() }
                while (document.evaluate("window.received") != "3") delay(20)
                assertFalse(writer.isCompleted)
                link.close()
                link.close()
                assertTrue(writer.await().exceptionOrNull() is RutisChannelException)
                assertNull(reader.await())
                assertTrue(runCatching { link.connect() }.exceptionOrNull() is RutisLinkException.Refused)
            } finally {
                document.destroy()
            }
        }
    }
}
