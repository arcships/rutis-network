package arcships.binder

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.content.pm.PackageManager
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Messenger
import arcships.rutis.RutisChannel
import arcships.rutis.RutisLink
import arcships.rutis.RutisLinkException.Refused
import arcships.rutis.RutisLinkException.Retry
import java.io.Closeable
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.withTimeoutOrNull

/**
 * An explicit service binding for one RutisApp. A lost channel can be dialed
 * again. [close] cancels any attempt and permanently disables this link.
 */
class BinderLink(
    context: Context,
    private val component: ComponentName,
    private val permission: String,
) : RutisLink, Closeable {
    override val description = "binder"
    private val app = context.applicationContext
    private val main = Handler(Looper.getMainLooper())
    private val closed = AtomicBoolean()
    private var current: Attempt? = null

    override suspend fun connect(): RutisChannel {
        val attempt = Attempt()
        main.post { attempt.bind() }
        try {
            return withTimeoutOrNull(TIMEOUT_MS) { attempt.ready.await() } ?: throw Retry("binder-timeout")
        } catch (error: Exception) {
            main.post { attempt.release(error) }
            throw error
        }
    }

    override fun close() {
        if (closed.compareAndSet(false, true)) main.post { current?.release(Refused("binder-closed")) }
    }

    // Only the main looper owns a binding, including cancellation and late callbacks.
    private inner class Attempt : ServiceConnection {
        val ready = CompletableDeferred<RutisChannel>()
        private var bound = false
        private var uid = -1
        private var channel: BinderChannel? = null

        @Suppress("DEPRECATION")
        fun bind() {
            if (closed.get()) return release(Refused("binder-closed"))
            if (current != null) return release(Refused("binder-busy"))
            current = this
            try {
                val service = app.packageManager.getServiceInfo(component, 0)
                if (!service.exported || service.permission != permission ||
                    !app.ownsPermission(component.packageName, permission) ||
                    app.checkSelfPermission(permission) != PackageManager.PERMISSION_GRANTED
                ) return release(Refused("binder-denied"))
                uid = service.applicationInfo.uid
                // Android requires an unbind even for a false result or SecurityException.
                bound = true
                if (!app.bindService(Intent().setComponent(component), this, Context.BIND_AUTO_CREATE)) {
                    release(Retry("binder-unavailable"))
                }
            } catch (_: PackageManager.NameNotFoundException) {
                release(Retry("binder-unavailable"))
            } catch (_: SecurityException) {
                release(Refused("binder-denied"))
            } catch (_: RuntimeException) {
                release(Retry("binder-unavailable"))
            }
        }

        override fun onServiceConnected(name: ComponentName, service: IBinder) {
            if (current !== this || closed.get() || channel != null) return
            if (name != component) return release(Refused("binder-denied"))
            channel = BinderChannel(
                uid, { app.checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED },
                connected = { ready.complete(it) },
                disconnected = { release(Retry("binder-disconnected")) },
            ).also { it.open(Messenger(service)) }
        }

        override fun onServiceDisconnected(name: ComponentName) = release(Retry("binder-disconnected"))
        override fun onBindingDied(name: ComponentName) = release(Retry("binder-dead"))
        override fun onNullBinding(name: ComponentName) = release(Refused("binder-rejected"))

        fun release(reason: Exception) {
            if (current === this) current = null
            ready.completeExceptionally(reason)
            channel?.close()
            channel = null
            if (bound) {
                bound = false
                runCatching { app.unbindService(this) }
            }
        }
    }
}
