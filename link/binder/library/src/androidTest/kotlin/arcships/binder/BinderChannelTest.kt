package arcships.binder

import android.os.Handler
import android.os.Looper
import android.os.Message
import android.os.Messenger
import android.os.Process
import androidx.test.platform.app.InstrumentationRegistry
import arcships.rutis.RutisChannel
import arcships.rutis.RutisChannelException
import arcships.rutis.RutisLinkException
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.*
import org.junit.Test

/** Speak Messenger directly so malformed frames cannot be normalized by an SDK. */
class BinderChannelTest {
    private val instrumentation = InstrumentationRegistry.getInstrumentation()
    private val messages = Channel<Message>(8)
    private val client = Messenger(Handler(Looper.getMainLooper()) {
        messages.trySend(Message.obtain(it)).isSuccess
    })

    private fun session(block: suspend (Messenger, RutisChannel) -> Unit) = runBlocking {
        withTimeout(5_000) {
            val accepted = CompletableDeferred<BinderPeer>()
            BinderEndpoint(instrumentation.targetContext, "arcships.binder.test.BIND") {
                assertTrue(Looper.myLooper() === Looper.getMainLooper())
                accepted.complete(it)
            }.use { endpoint ->
                Messenger(endpoint.binder).send(packet(OPEN, client))
                val offer = messages.receive()
                assertTrue(offer.control(OFFER))
                val remote = checkNotNull(offer.replyTo)
                assertFalse(accepted.isCompleted)
                remote.send(packet(CONFIRM, client))
                val peer = accepted.await()
                val channel = peer.connect()
                assertTrue(runCatching { peer.connect() }.exceptionOrNull() is RutisLinkException.Refused)
                val closed = CompletableDeferred<Unit>()
                peer.onClose { closed.complete(Unit) }
                block(remote, channel)
                peer.close()
                closed.await()
            }
        }
    }

    @Test
    fun onlyTheOpeningUidCanConfirmAndPermissionIsRechecked() = runBlocking {
        withTimeout(5_000) {
            val granted = AtomicBoolean(true)
            fun offer(uid: Int, accepted: CompletableDeferred<Unit>) =
                BinderChannel(uid, granted::get, { accepted.complete(Unit) }, {}).also {
                    instrumentation.runOnMainSync { it.offer(client) }
                }

            val accepted = CompletableDeferred<Unit>()
            val wrong = offer(Process.myUid() + 1, accepted)
            messages.receive().replyTo.send(packet(CONFIRM, client))
            instrumentation.waitForIdleSync()
            assertFalse(accepted.isCompleted)
            wrong.close()
            assertTrue(messages.receive().control(CLOSE))

            for (sending in listOf(true, false)) {
                granted.set(true)
                val ready = CompletableDeferred<Unit>()
                val channel = offer(Process.myUid(), ready)
                val remote = messages.receive().replyTo
                remote.send(packet(CONFIRM, client))
                ready.await()
                granted.set(false)
                val error = runCatching {
                    if (sending) {
                        channel.send(byteArrayOf(1))
                    } else {
                        remote.send(packet(DATA, client, 1, byteArrayOf(1)))
                        channel.receive()
                    }
                }.exceptionOrNull()
                assertTrue(messages.receive().control(CLOSE))
                assertEquals("binder-denied", (error as RutisChannelException).reason)
            }
        }
    }

    @Test
    fun independentCreditsAndOrderedFrames() = session { remote, channel ->
        coroutineScope {
            val full = ByteArray(channel.maxMessage) { it.toByte() }
            val pending = async { channel.send(full) }
            val sent = messages.receive()
            assertEquals(DATA, sent.what)
            assertArrayEquals(full, sent.data.getByteArray("frame"))
            // The wrong return Binder (even with this UID) cannot release our writer.
            remote.send(packet(ACK, remote, sent.arg1))
            remote.send(packet(DATA, client, 1, full))
            instrumentation.waitForIdleSync()
            assertFalse(pending.isCompleted)
            assertTrue(messages.tryReceive().isFailure)
            assertArrayEquals(full, channel.receive())
            val receipt = messages.receive()
            assertEquals(ACK, receipt.what)
            assertEquals(1, receipt.arg1)
            remote.send(packet(ACK, client, sent.arg1))
            pending.await()
            remote.send(packet(DATA, client, 2, byteArrayOf(5)))
            assertArrayEquals(byteArrayOf(5), channel.receive())
            assertEquals(2, messages.receive().arg1)
        }
    }

    @Test
    fun closingWakesBlockedReaderAndWriter() = session { remote, channel ->
        coroutineScope {
            val reader = async(start = CoroutineStart.UNDISPATCHED) { channel.receive() }
            val writer = async { runCatching { channel.send(byteArrayOf(1)) } }
            assertEquals(DATA, messages.receive().what)
            remote.send(packet(CLOSE, client))
            assertNull(reader.await())
            assertTrue(writer.await().exceptionOrNull() is RutisChannelException)
            channel.close()
            instrumentation.waitForIdleSync()
            assertTrue(messages.tryReceive().isFailure)
        }
    }

    @Test
    fun malformedReplayAndExcessInputEndOnlyTheirChannel() {
        val data = packet(DATA, client, 1, byteArrayOf(1))
        for (invalid in listOf(
            listOf(packet(DATA, client, 1)),
            listOf(packet(DATA, client, 1, ByteArray(32 * 1024 + 1))),
            listOf(packet(DATA, client, 2, byteArrayOf(2))),
            listOf(packet(ACK, client, 1)),
            listOf(Message.obtain(data), Message.obtain(data)),
            listOf(Message.obtain(data), packet(DATA, client, 2, byteArrayOf(2))),
        )) {
            session { remote, channel ->
                invalid.forEach { remote.send(it) }
                assertTrue(messages.receive().control(CLOSE))
                val error = runCatching { channel.receive() }.exceptionOrNull()
                assertEquals("binder-protocol", (error as RutisChannelException).reason)
            }
        }
    }

    @Test
    fun oversizedSendClosesBeforeWriting() = session { _, channel ->
        val error = runCatching { channel.send(ByteArray(channel.maxMessage + 1)) }.exceptionOrNull()
        assertEquals("binder-frame-too-large", (error as RutisChannelException).reason)
        assertTrue(messages.receive().control(CLOSE))
    }
}
