package arcships.messageport

import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.webkit.WebView
import androidx.webkit.WebMessageCompat
import androidx.webkit.WebMessagePortCompat
import androidx.webkit.WebViewCompat
import androidx.webkit.WebViewFeature
import arcships.rutis.RutisChannel
import arcships.rutis.RutisChannelException
import arcships.rutis.RutisLink
import arcships.rutis.RutisLinkException
import java.io.Closeable
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.selects.select

/** A single approved document. Close on navigation or renderer loss and create a fresh link. */
class WebViewPortLink private constructor(private val channel: PortChannel) : RutisLink, Closeable {
    private val claimed = AtomicBoolean()
    override val description = "webview-messageport"

    override suspend fun connect(): RutisChannel {
        if (!claimed.compareAndSet(false, true) || channel.closed) {
            throw RutisLinkException.Refused("port-closed")
        }
        return channel
    }

    override fun close() = channel.close()

    companion object {
        fun supported() = listOf(
            WebViewFeature.CREATE_WEB_MESSAGE_CHANNEL,
            WebViewFeature.POST_WEB_MESSAGE,
            WebViewFeature.WEB_MESSAGE_PORT_POST_MESSAGE,
            WebViewFeature.WEB_MESSAGE_PORT_CLOSE,
            WebViewFeature.WEB_MESSAGE_PORT_SET_MESSAGE_CALLBACK,
            WebViewFeature.WEB_MESSAGE_CALLBACK_ON_MESSAGE,
            WebViewFeature.WEB_MESSAGE_ARRAY_BUFFER,
        ).all { WebViewFeature.isFeatureSupported(it) }

        /** Call on the UI thread after approving the main document and installing its message listener. */
        fun open(view: WebView, origin: Uri): WebViewPortLink {
            check(Looper.myLooper() === Looper.getMainLooper())
            val document = Uri.parse(requireNotNull(view.url))
            require(origin.scheme == "https" && !origin.host.isNullOrEmpty() && origin.userInfo == null &&
                origin.encodedPath.isNullOrEmpty() && origin.query == null && origin.fragment == null &&
                origin.scheme == document.scheme && origin.encodedAuthority == document.encodedAuthority
            ) { "expected the approved HTTPS origin" }
            check(supported()) { "WebView does not support binary message ports" }
            val (local, page) = WebViewCompat.createWebMessageChannel(view)
            try {
                val link = WebViewPortLink(PortChannel(local))
                WebViewCompat.postWebMessage(view, WebMessageCompat("rutis-port/1", arrayOf(page)), origin)
                return link
            } catch (error: Exception) {
                runCatching { local.close() }
                runCatching { page.close() }
                throw error
            }
        }
    }
}

private const val ACK = "rutis-port/1:ack"
private const val CLOSE = "rutis-port/1:close"

private class PortChannel(private val port: WebMessagePortCompat) : RutisChannel {
    override val maxMessage = 16 shl 20
    private val ended = CompletableDeferred<Unit>()
    val closed get() = ended.isCompleted
    private val main = Handler(Looper.getMainLooper())
    private val incoming = Channel<ByteArray>(1)
    // Only the UI looper touches the port, the receive credit and the pending receipt.
    private var received = false
    private var receipt: CompletableDeferred<Unit>? = null

    init {
        port.setWebMessageCallback(object : WebMessagePortCompat.WebMessageCallbackCompat() {
            override fun onMessage(port: WebMessagePortCompat, message: WebMessageCompat?) {
                if (closed) return
                if (message == null) return close()
                if (!message.ports.isNullOrEmpty()) {
                    message.ports?.forEach { it.close() }
                    return close()
                }
                when (message.type) {
                    WebMessageCompat.TYPE_ARRAY_BUFFER -> {
                        val bytes = message.arrayBuffer
                        if (received || bytes.size > maxMessage || !incoming.trySend(bytes).isSuccess) return close()
                        received = true
                    }
                    WebMessageCompat.TYPE_STRING -> when (message.data) {
                        ACK -> {
                            val pending = receipt ?: return close()
                            receipt = null
                            pending.complete(Unit)
                        }
                        CLOSE -> finish(false)
                        else -> close()
                    }
                    else -> close()
                }
            }
        })
    }

    private fun post(message: WebMessageCompat) {
        try {
            port.postMessage(message)
        } catch (_: RuntimeException) {
            finish(false)
        }
    }

    override suspend fun send(message: ByteArray) {
        if (message.size > maxMessage || closed) {
            close()
            throw RutisChannelException("port-closed")
        }
        val pending = CompletableDeferred<Unit>()
        main.post {
            if (closed || receipt != null) {
                close()
            } else {
                receipt = pending
                post(WebMessageCompat(message))
            }
        }
        try {
            // Closing from a background thread must wake the writer even
            // when the UI looper has not yet processed the port cleanup.
            select<Unit> {
                pending.onAwait { }
                ended.onAwait { throw RutisChannelException("port-closed") }
            }
        } finally {
            if (!pending.isCompleted) close()
        }
    }

    override suspend fun receive(): ByteArray? {
        val bytes = incoming.receiveCatching().getOrNull() ?: return null
        if (closed) return null
        main.post {
            if (!closed) {
                received = false
                post(WebMessageCompat(ACK))
            }
        }
        return bytes
    }

    override fun close() = finish(true)

    private fun finish(notify: Boolean) {
        if (!ended.complete(Unit)) return
        incoming.cancel()
        main.post {
            receipt = null
            if (notify) runCatching { port.postMessage(WebMessageCompat(CLOSE)) }
            runCatching { port.close() }
        }
    }
}
