package arcships.binder.client

import android.content.ComponentName
import android.os.ParcelFileDescriptor
import android.os.Process
import androidx.test.platform.app.InstrumentationRegistry
import arcships.binder.BinderLink
import arcships.rutis.RutisLinkException
import arcships.rutis.RutisState
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.*
import org.junit.Test

class ServiceTest {
    private val instrumentation = InstrumentationRegistry.getInstrumentation()
    private val context = instrumentation.targetContext

    private fun shell(command: String): String =
        ParcelFileDescriptor.AutoCloseInputStream(instrumentation.uiAutomation.executeShellCommand(command))
            .bufferedReader().use { it.readText().trim() }

    private suspend fun Client.connected(name: String): Echo {
        // Observe the unsolicited event before making the first RPC.
        val event = ready.filterNotNull().first()
        val service = remote.filterNotNull().first()
        assertEquals(event, service.instance())
        assertNotEquals(Process.myPid(), service.pid())
        assertNotEquals(Process.myUid(), service.uid())
        assertEquals("$name/回声", service.roundTrip("回声"))
        assertTrue(state.value is RutisState.Connected)
        return service
    }

    @Test
    fun admissionFailureIsDistinctFromAnUnavailableService() = runBlocking {
        val pkg = "arcships.binder.demo.server"
        val service = ComponentName(pkg, "arcships.binder.server.EchoService")
        val denied = BinderLink(context, service, "$pkg.WRONG")
        denied.use {
            val error = runCatching { it.connect() }.exceptionOrNull()
            assertTrue(error is RutisLinkException.Refused)
            assertEquals("binder-denied", error?.message)
        }
        denied.close()
        val closed = runCatching { denied.connect() }.exceptionOrNull()
        assertTrue(closed is RutisLinkException.Refused)
        assertEquals("binder-closed", closed?.message)
        BinderLink(context, ComponentName(pkg, "$pkg.Absent"), "$pkg.BIND").use {
            val error = runCatching { it.connect() }.exceptionOrNull()
            assertTrue(error is RutisLinkException.Retry)
            assertEquals("binder-unavailable", error?.message)
        }
    }

    @Test
    fun lateClientUnbindDoesNotReplaceSibling() = runBlocking {
        withTimeout(45_000) {
            Client(context, "first").use { first ->
                first.start()
                val survivor = first.connected("first")
                val instance = survivor.instance()
                // Much larger than a single Binder frame. The SDK chunks and reassembles the RPC.
                val payload = ByteArray(512 * 1024) { (it * 31).toByte() }
                assertArrayEquals(payload, survivor.echo(payload))

                val late = Client(context, "late")
                val old = late.use {
                    it.start()
                    it.connected("late").also { other ->
                        assertNotEquals(instance, other.instance())
                        assertEquals(survivor.pid(), other.pid())
                    }
                }
                late.state.first { it is RutisState.Stopped }
                assertNull(late.remote.value)
                assertTrue(runCatching { old.roundTrip("late") }.isFailure)
                assertSame(survivor, first.remote.value)
                assertEquals(instance, survivor.instance())
                assertEquals("first/live", survivor.roundTrip("live"))
            }
        }
    }

    @Test
    fun serviceProcessDeathRebindsAndFencesOldHandle() = runBlocking {
        withTimeout(60_000) {
            Client(context, "recovery").use { client ->
                client.start()
                val old = client.connected("recovery")
                val instance = old.instance()
                val pid = old.pid()
                // Only the debuggable example APK can signal its own process.
                val server = "arcships.binder.demo.server"
                assertEquals(pid.toString(), shell("pidof $server"))
                assertEquals("", shell("run-as $server kill -9 $pid"))
                client.ready.first { it != null && it != instance }
                val fresh = client.connected("recovery")
                assertNotSame(old, fresh)
                assertNotEquals(pid, fresh.pid())
                assertTrue(runCatching { old.instance() }.isFailure)
                assertEquals("recovery/again", fresh.roundTrip("again"))
            }
        }
    }
}
