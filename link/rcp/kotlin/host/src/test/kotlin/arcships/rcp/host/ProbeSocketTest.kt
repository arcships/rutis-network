package arcships.rcp.host

import arcships.rcp.Reason
import arcships.rcp.RcpException
import io.ktor.server.application.install
import io.ktor.server.cio.CIO
import io.ktor.server.engine.embeddedServer
import io.ktor.server.routing.routing
import io.ktor.server.websocket.WebSockets
import io.ktor.server.websocket.webSocket
import java.net.URI
import java.net.http.HttpClient
import java.net.http.WebSocket
import java.nio.ByteBuffer
import kotlin.test.Test
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.future.await
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

class ProbeSocketTest {
    @Test fun appliesThePhaseLimitWhenConsumingBufferedFrames() = runBlocking {
        val ready = CompletableDeferred<Unit>()
        val pong = CompletableDeferred<Unit>()
        val checked = CompletableDeferred<Unit>()
        val handshake = ByteArray(33) { 1 }
        val greeting = ByteArray(361) { 2 }
        val server = embeddedServer(CIO, host = "127.0.0.1", port = 0) {
            install(WebSockets) { maxFrameSize = 512 }
            routing { webSocket("/pair") {
                val socket = probeSocket(this)
                socket.setReadLimit(128)
                ready.complete(Unit)
                try {
                    // A pong proves Ktor has parsed the messages preceding the ping.
                    pong.await()
                    assertContentEquals(handshake, socket.read())
                    socket.setReadLimit(512)
                    assertContentEquals(greeting, socket.read())
                    socket.setReadLimit(128)
                    assertEquals(Reason.SIZE, assertFailsWith<RcpException> { socket.read() }.reason)
                    checked.complete(Unit)
                } catch (e: Throwable) {
                    checked.completeExceptionally(e)
                }
            } }
        }.start(wait = false)
        try {
            val port = server.engine.resolvedConnectors().single().port
            val client = withTimeout(10_000) {
                HttpClient.newHttpClient().newWebSocketBuilder().buildAsync(
                    URI("ws://127.0.0.1:$port/pair"), object : WebSocket.Listener {
                        override fun onPong(webSocket: WebSocket, message: ByteBuffer) =
                            super.onPong(webSocket, message).also { pong.complete(Unit) }
                    }
                ).await()
            }
            try {
                withTimeout(10_000) {
                    ready.await()
                    for (bytes in listOf(handshake, greeting, ByteArray(129))) {
                        client.sendBinary(ByteBuffer.wrap(bytes), true).await()
                    }
                    client.sendPing(ByteBuffer.wrap(byteArrayOf(1))).await()
                    checked.await()
                }
            } finally { client.abort() }
        } finally { server.stop(0, 1000) }
    }
}
