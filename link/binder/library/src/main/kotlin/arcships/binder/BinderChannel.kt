package arcships.binder

import android.os.Bundle
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Message
import android.os.Messenger
import android.os.RemoteException
import arcships.rutis.RutisChannel
import arcships.rutis.RutisChannelException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.selects.select

internal const val OPEN = 1
internal const val OFFER = 2
internal const val CONFIRM = 3
internal const val DATA = 4
internal const val ACK = 5
internal const val CLOSE = 6
internal const val TIMEOUT_MS = 10_000L

internal fun packet(kind: Int, sender: Messenger, sequence: Int = 0, bytes: ByteArray? = null) =
    Message.obtain(null, kind, sequence, 1).apply {
        replyTo = sender
        if (bytes != null) data = Bundle().apply { putByteArray("frame", bytes) }
    }

internal fun Message.control(kind: Int) =
    what == kind && arg1 == 0 && arg2 == 1 && obj == null && peekData() == null

/**
 * Both ends use a fresh Messenger per attempt. The service only offers a channel
 * on the public Binder. CONFIRM must come back on the private endpoint under
 * the same UID before we hand a channel to the service.
 */
internal class BinderChannel(
    private val uid: Int,
    private val permitted: () -> Boolean,
    private val connected: (BinderChannel) -> Unit,
    private val disconnected: () -> Unit,
) : RutisChannel {
    override val maxMessage = 32 * 1024
    private val incoming = Channel<ByteArray>(1)
    private val ended = CompletableDeferred<String?>()
    val closed get() = ended.isCompleted

    // The main looper serializes the handshake, sequence numbers and both credits.
    private val handler = Handler(Looper.getMainLooper()) { message ->
        if (!closed && message.sendingUid == uid) {
            try {
                if (!permitted()) finish("binder-denied") else handle(message)
            } catch (_: RuntimeException) {
                // A malformed parcel must never take down the service's looper.
                finish("binder-protocol")
            }
        }
        true
    }
    private val local = Messenger(handler)
    private val death = IBinder.DeathRecipient { finish("binder-dead", notify = false) }
    private val timeout = Runnable { finish("binder-timeout") }
    private var peer: Messenger? = null
    private var admitted = false
    private var received = false
    private var nextRead = 1
    private var nextWrite = 1
    private var receipt: CompletableDeferred<Unit>? = null

    fun open(service: Messenger) = post(service, packet(OPEN, local))

    fun offer(client: Messenger) {
        if (!watch(client)) return
        handler.postDelayed(timeout, TIMEOUT_MS)
        post(client, packet(OFFER, local))
    }

    private fun watch(remote: Messenger): Boolean {
        try {
            remote.binder.linkToDeath(death, 0)
        } catch (_: RemoteException) {
            finish("binder-dead", notify = false)
            return false
        }
        peer = remote
        return true
    }

    private fun handle(message: Message) {
        val remote = message.replyTo ?: return finish("binder-protocol")
        if (peer != null && remote != peer) return
        if (message.control(CLOSE)) return finish(null, notify = false)
        if (!admitted) {
            if (peer == null) {
                if (!message.control(OFFER)) return finish("binder-protocol")
                if (!watch(remote) || !post(remote, packet(CONFIRM, local))) return
            } else if (!message.control(CONFIRM)) {
                return finish("binder-protocol")
            }
            handler.removeCallbacks(timeout)
            admitted = true
            connected(this)
            return
        }
        if (message.arg2 != 1 || message.obj != null) return finish("binder-protocol")
        when (message.what) {
            DATA -> {
                if (received || message.arg1 != nextRead) return finish("binder-protocol")
                val data = message.peekData() ?: return finish("binder-protocol")
                val bytes = data.getByteArray("frame") ?: return finish("binder-protocol")
                if (data.size() != 1 || bytes.size > maxMessage || !incoming.trySend(bytes).isSuccess) {
                    return finish("binder-protocol")
                }
                received = true
            }
            ACK -> {
                val pending = receipt ?: return finish("binder-protocol")
                if (message.arg1 != nextWrite || message.peekData() != null) return finish("binder-protocol")
                nextWrite++
                receipt = null
                pending.complete(Unit)
            }
            else -> finish("binder-protocol")
        }
    }

    private fun post(to: Messenger, message: Message): Boolean {
        try {
            if (message.what == DATA && !permitted()) {
                finish("binder-denied")
                return false
            }
            to.send(message)
            return true
        } catch (_: RemoteException) {
            finish("binder-dead", notify = false)
        } catch (_: RuntimeException) {
            finish("binder-send", notify = false)
        }
        return false
    }

    override suspend fun send(message: ByteArray) {
        if (message.size > maxMessage) finish("binder-frame-too-large")
        if (closed) throw RutisChannelException(ended.await() ?: "binder-closed")
        val pending = CompletableDeferred<Unit>()
        handler.post {
            if (!closed) {
                if (receipt != null) return@post finish("binder-protocol")
                receipt = pending
                post(checkNotNull(peer), packet(DATA, local, nextWrite, message))
            }
        }
        try {
            select<Unit> {
                pending.onAwait { }
                ended.onAwait { throw RutisChannelException(it ?: "binder-closed") }
            }
        } finally {
            if (!pending.isCompleted) close()
        }
    }

    override suspend fun receive(): ByteArray? {
        val bytes = incoming.receiveCatching().getOrNull()
        if (bytes == null || closed) {
            ended.await()?.let { throw RutisChannelException(it) }
            return null
        }
        handler.post {
            if (!closed) {
                received = false
                post(checkNotNull(peer), packet(ACK, local, nextRead++))
            }
        }
        return bytes
    }

    fun onClose(callback: () -> Unit) {
        ended.invokeOnCompletion { handler.post { callback() } }
    }

    override fun close() = finish(null)

    private fun finish(reason: String?, notify: Boolean = true) {
        if (!ended.complete(reason)) return
        incoming.cancel()
        handler.post {
            handler.removeCallbacks(timeout)
            receipt = null
            peer?.let {
                if (notify) post(it, packet(CLOSE, local))
                runCatching { it.binder.unlinkToDeath(death, 0) }
            }
            peer = null
            disconnected()
        }
    }
}
