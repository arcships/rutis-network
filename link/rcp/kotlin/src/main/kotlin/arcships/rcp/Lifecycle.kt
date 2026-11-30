package arcships.rcp

import java.util.UUID
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first

data class RcpCursor(val instance: String, val sequence: Long)
data class RcpEvent(val sequence: Long, val connection: Long, val stage: String, val reason: String)
data class RcpEvents(val cursor: RcpCursor, val revision: Long, val gap: Boolean, val active: Long?,
                     val events: List<RcpEvent>, val ended: Boolean)

/** One grant per device row. Keep the row across ordinary reconnects. */
class RcpRow(val grantId: String) {
    init { require(grantId.isNotBlank()) }
    private val instance = UUID.randomUUID().toString()
    private val changes = MutableStateFlow(0L)
    private val history = ArrayDeque<RcpEvent>()
    private var revision = 1L
    private var next = 0L
    private var denied = false
    private var ended = false
    private var active: Job? = null
    private var closing: String? = null

    private fun record(stage: String, reason: String = "") {
        val seq = changes.value + 1
        if (history.size == 128) history.removeFirst()
        history.addLast(RcpEvent(seq, next, stage, reason))
        changes.value = seq
    }
    @Synchronized fun events(cursor: RcpCursor? = null): RcpEvents {
        val seq = changes.value
        val gap = cursor == null || cursor.instance != instance || cursor.sequence > seq ||
            cursor.sequence < (history.firstOrNull()?.sequence ?: 1) - 1
        return RcpEvents(RcpCursor(instance, seq), revision, gap, active?.let { next },
            if (gap) emptyList() else history.filter { it.sequence > cursor!!.sequence }, ended && active == null)
    }
    suspend fun waitEvents(cursor: RcpCursor): RcpEvents {
        val snapshot = events(cursor)
        if (!snapshot.gap && !snapshot.ended && snapshot.cursor == cursor) changes.first { it != cursor.sequence }
        return events(cursor)
    }
    suspend fun setGrant(expectedInstance: String, expectedRevision: Long, allow: Boolean) {
        val victim = synchronized(this) {
            check(expectedInstance == instance && expectedRevision == revision && !ended) { "revision-conflict" }
            denied = !allow
            revision++
            record("policy", if (allow) "authorized" else "revoked")
            if (denied) active.also { if (it != null && closing == null) closing = "revoked" } else null
        }
        victim?.cancelAndJoin()
    }
    suspend fun close(cursor: RcpCursor, connection: Long) {
        val victim = synchronized(this) {
            check(cursor.instance == instance) { "stale-instance" }
            active.takeIf { next == connection }?.also { if (closing == null) closing = "closed" }
        }
        victim?.cancelAndJoin()
    }
    suspend fun unload() {
        val victim = synchronized(this) {
            ended = true
            if (closing == null) closing = "stopped"
            record("unload")
            active
        }
        victim?.cancelAndJoin()
    }
    @Synchronized internal fun attached() {
        if (denied || ended || closing != null) return
        record("attached")
    }
    internal suspend fun attempt(block: suspend () -> Unit) = coroutineScope {
        val job = currentCoroutineContext().job
        synchronized(this@RcpRow) {
            if (denied || ended) fail(Reason.REVOKED)
            check(active == null) { "busy" }
            active = job; closing = null; next++; record("attempt")
        }
        var reason = "closed"
        try { block() }
        catch (e: Exception) {
            reason = (e as? RcpException)?.reason?.code ?: if (e is CancellationException) "stopped" else "transport-error"
            throw e
        } finally {
            synchronized(this@RcpRow) { active = null; record("ended", closing ?: reason) }
        }
    }
}
