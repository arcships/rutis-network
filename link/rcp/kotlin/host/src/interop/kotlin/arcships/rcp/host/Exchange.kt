package arcships.rcp.host

import arcships.rcp.*
import arcships.rutis.*
import io.ktor.server.application.install
import io.ktor.server.cio.CIO
import io.ktor.server.engine.*
import io.ktor.server.routing.routing
import io.ktor.server.websocket.*
import io.ktor.websocket.*
import java.io.File
import java.util.Base64
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.first
import kotlinx.serialization.json.*

@RutisService
class HostProbe {
    private val calls = AtomicInteger()
    fun reflect(value: String): String { calls.incrementAndGet(); return value }
    fun count(): Int = calls.get()
}

@RutisClient
interface ProbeClient {
    suspend fun reflect(value: String): String
    suspend fun count(): Int
}

// Ktor reads ahead, so its parser keeps the configured maximum. Apply the
// current RCP limit when the protocol consumes each buffered message.
internal fun probeSocket(session: DefaultWebSocketServerSession): BinarySocket = object : BinarySocket {
    private var limit = 128
    override fun setReadLimit(bytes: Int) { limit = bytes }
    override suspend fun read(): ByteArray {
        val data = (session.incoming.receive() as? Frame.Binary)?.data ?: throw RcpException(Reason.FRAME)
        if (data.size > limit) throw RcpException(Reason.SIZE)
        return data
    }
    override suspend fun write(bytes: ByteArray) {
        session.send(Frame.Binary(true, bytes))
        session.flush()
    }
    override fun abort() { session.cancel() }
}

internal suspend fun exchange(config: JsonObject, dir: File) {
    fun field(key: String) = config.getValue(key).jsonPrimitive.content
    fun key(name: String) = Base64.getDecoder().decode(field(name))
    val peer = field("peer")
    val id = config["id"]?.jsonPrimitive?.content ?: "kotlin"
    val service = config["peerService"]?.jsonPrimitive?.content ?: peer
    val role = if (field("role") == "client") Role.CLIENT else Role.DAEMON
    val grant = Grant(field("address"), role, key("privateKey"), key("peerKey"), key("binding"),
        System.currentTimeMillis() + 300_000)
    val attempts = AtomicInteger()
    val cleanups = AtomicInteger()
    val limits = Limits(1 shl 20, 10_000)
    val row = RcpRow("host-test")
    val accepted = CompletableDeferred<BinarySocket>()
    val server = if (field("mode") == "listen") embeddedServer(CIO, host = "127.0.0.1", port = 0) {
        install(WebSockets) { maxFrameSize = limits.maxMessage.toLong() + 33 }
        routing { webSocket("/pair") {
            if (!accepted.complete(probeSocket(this))) return@webSocket
            awaitCancellation()
        } }
    }.start(wait = false) else null
    val link = if (server != null) {
        File(dir, "address").writeText("ws://127.0.0.1:" + server.engine.resolvedConnectors().single().port + "/pair")
        RcpHostLink.accepting { open ->
            attempts.incrementAndGet()
            row.serve(accepted.await(), grant, limits, open)
        }
    } else RcpHostLink(limits, row) { attempts.incrementAndGet(); grant }
    val installed = CompletableDeferred<Ctx>()
    val unloaded = CompletableDeferred<Unit>()
    val probe = Rutis.define<Rutis.NoConfig>(name = "probe", optional = listOf(service)) { ctx, _ ->
        ctx.provide(id, HostProbe())
        ctx.effect { cleanups.incrementAndGet(); unloaded.complete(Unit) }
        File(dir, "kotlin.installed").writeText("ok")
        installed.complete(ctx)
    }
    val app = probeApp(probe, link, peer, id)
    try {
        app.start()
        withTimeout(150_000) {
            app.state.first { it is RutisState.Connected }
            File(dir, "kotlin.connected").writeText("ok")
            if (peer != "go") while (!installed.isCompleted) {
                if (File(dir, "stop").exists()) return@withTimeout
                delay(25)
            }
            val ctx = installed.await()
            var remote = ctx.get(service, ProbeClient::class.java)
            while (remote == null) { delay(25); remote = ctx.get(service, ProbeClient::class.java) }
            if (role == Role.DAEMON) while (!File(dir, "turn").exists()) delay(25)
            val pattern = "visible-only-at-the-rutis-endpoints-kotlin/"
            val size = 17 shl 20
            val value = pattern.repeat(size / pattern.length + 1).take(size)
            check(remote.reflect(value) == value)
            check(remote.count() == 1)
            check(attempts.get() == 1)
            File(dir, "kotlin.done").writeText("ok")
            while (!File(dir, "stop").exists()) {
                if (File(dir, "revoke-A").exists() && !File(dir, "A-ended").exists()) {
                    val before = row.events()
                    val active = checkNotNull(before.active)
                    row.setGrant(before.cursor.instance, before.revision, false)
                    val after = row.events(before.cursor)
                    check(after.active == null && after.events.count { it.connection == active && it.stage == "ended" && it.reason == "revoked" } == 1)
                    check(attempts.get() == 1)
                    File(dir, "A-ended").writeText("ok")
                }
                if (File(dir, "check-B").exists() && !File(dir, "B-passed").exists()) {
                    check(remote.reflect("sibling-after-revoke") == "sibling-after-revoke")
                    check(remote.count() == 2 && attempts.get() == 1 && row.events().active != null)
                    File(dir, "B-passed").writeText("ok")
                }
                delay(25)
            }
        }
    } finally {
        app.stop()
        server?.stop(0, 1000)
    }
    if (installed.isCompleted) {
        withTimeout(5000) { unloaded.await() }
        check(cleanups.get() == 1)
    }
    withTimeout(12_000) { app.state.first { it is RutisState.Stopped } }
    check(attempts.get() == 1)
}
