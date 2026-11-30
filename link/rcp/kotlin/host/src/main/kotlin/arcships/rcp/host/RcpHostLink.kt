package arcships.rcp.host

import arcships.rcp.*
import arcships.rutis.RutisChannel
import arcships.rutis.RutisChannelException
import arcships.rutis.RutisLink
import arcships.rutis.RutisLinkException
import kotlinx.coroutines.*
import kotlinx.coroutines.channels.Channel

/** A single RCP attempt per SDK connect. Use [accepting] for accepted sockets. */
class RcpHostLink private constructor(private val attempt: suspend (suspend (Sender) -> Receiver) -> Unit) : RutisLink {
    constructor(limits: Limits = Limits(), row: RcpRow? = null, provider: suspend () -> Grant) :
        this({ open -> connectRcp(limits, provider, row, open) })

    companion object {
        fun accepting(accept: suspend (suspend (Sender) -> Receiver) -> Unit): RcpHostLink =
            RcpHostLink(attempt = accept)
    }

    override val description = "rcp"
    private var refreshing = false
    private var terminal: Reason? = null

    @Synchronized private fun admitted() { refreshing = false }
    @Synchronized private fun failure(reason: Reason, connected: Boolean): RutisLinkException {
        val retry = when (reason) {
            Reason.CREDENTIAL, Reason.EXPIRED -> {
                refreshing = !refreshing
                refreshing
            }
            Reason.TRANSPORT, Reason.OFFLINE, Reason.PROVIDER, Reason.UNAVAILABLE,
            Reason.SIZE, Reason.RESTARTED, Reason.PEER_CLOSED -> true
            else -> false
        }
        if (!retry) {
            refreshing = false
            if (connected) terminal = reason
        }
        return if (retry) RutisLinkException.Retry(reason.code) else RutisLinkException.Refused(reason.code)
    }

    override suspend fun connect(): RutisChannel {
        synchronized(this) { terminal?.let { terminal = null; throw RutisLinkException.Refused(it.code) } }
        val ready = CompletableDeferred<RutisChannel>()
        val incoming = Channel<ByteArray>(Channel.RENDEZVOUS)
        // Ownership transfers from the connecting coroutine to the returned channel.
        val worker = CoroutineScope(Dispatchers.IO).launch {
            val owner = coroutineContext.job
            var connected = false
            try {
                attempt { sender ->
                    ensureActive()
                    admitted()
                    connected = true
                    ready.complete(object : RutisChannel {
                        override val maxMessage = sender.limits.maxMessage
                        override suspend fun send(message: ByteArray) {
                            owner.ensureActive()
                            try { sender.send(message) }
                            catch (e: CancellationException) { throw e }
                            catch (e: Exception) {
                                throw RutisChannelException(((e as? RcpException)?.reason ?: Reason.TRANSPORT).code)
                            }
                        }
                        override suspend fun receive(): ByteArray? = incoming.receiveCatching().let {
                            it.exceptionOrNull()?.let { error -> throw error }
                            it.getOrNull()
                        }
                        override fun close() { owner.cancel() }
                    })
                    object : Receiver {
                        override suspend fun receive(message: ByteArray) { incoming.send(message) }
                    }
                }
            } catch (e: CancellationException) {
                ready.cancel(e)
            } catch (e: Exception) {
                val reason = (e as? RcpException)?.reason ?: Reason.TRANSPORT
                val result = failure(reason, connected)
                ready.completeExceptionally(result)
                if (reason != Reason.PEER_CLOSED) incoming.close(RutisChannelException(reason.code))
            } finally {
                ready.completeExceptionally(RutisLinkException.Retry(Reason.TRANSPORT.code))
                incoming.close()
            }
        }
        return try { ready.await() } catch (e: Throwable) { worker.cancel(); throw e }
    }
}
