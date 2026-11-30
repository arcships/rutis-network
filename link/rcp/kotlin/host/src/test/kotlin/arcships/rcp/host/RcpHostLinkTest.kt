package arcships.rcp.host

import arcships.rcp.*
import arcships.rutis.*
import kotlinx.coroutines.*
import kotlin.test.*

class RcpHostLinkTest {
    @Test fun refreshOncePerRun() = runBlocking {
        val link = RcpHostLink { _ -> throw RcpException(Reason.EXPIRED) }
        assertFailsWith<RutisLinkException.Retry> { link.connect() }
        assertFailsWith<RutisLinkException.Refused> { link.connect() }
        assertFailsWith<RutisLinkException.Retry> { link.connect() }
        Unit
    }

    @Test fun stopCancelsAdmission() = runBlocking {
        val entered = CompletableDeferred<Unit>()
        val stopped = CompletableDeferred<Unit>()
        val link = RcpHostLink { _ ->
            entered.complete(Unit)
            try { awaitCancellation() } finally { stopped.complete(Unit) }
        }
        withTimeout(5000) {
            val pending = launch { link.connect() }
            entered.await()
            pending.cancelAndJoin()
            stopped.await()
        }
    }

    @Test fun terminalCloseReachesHostBeforeRedial() = runBlocking {
        val end = CompletableDeferred<Unit>()
        var attempts = 0
        val link = RcpHostLink { open ->
            attempts++
            open(object : Sender {
                override val limits = Limits()
                override suspend fun send(message: ByteArray) {}
                override suspend fun close(reason: CloseReason) {}
            })
            end.await()
            throw RcpException(Reason.REPLACED)
        }
        withTimeout(5000) {
            val channel = link.connect()
            end.complete(Unit)
            val close = assertFailsWith<RutisChannelException> { channel.receive() }
            assertEquals(Reason.REPLACED.code, close.reason)
            val refusal = assertFailsWith<RutisLinkException.Refused> { link.connect() }
            assertEquals(Reason.REPLACED.code, refusal.reason)
            assertEquals(1, attempts)
            channel.close()
        }
    }
}
