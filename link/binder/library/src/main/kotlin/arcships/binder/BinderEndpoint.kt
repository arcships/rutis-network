package arcships.binder

import android.content.Context
import android.content.pm.PackageManager
import android.content.pm.PermissionInfo
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.Messenger
import arcships.rutis.RutisChannel
import arcships.rutis.RutisLink
import arcships.rutis.RutisLinkException
import java.io.Closeable
import java.util.concurrent.atomic.AtomicBoolean

/** One service-side session. Start its RutisApp in onConnect and stop it in [onClose]. */
class BinderPeer internal constructor(private val channel: BinderChannel) : RutisLink, Closeable {
    private val claimed = AtomicBoolean()
    override val description = "binder-peer"

    override suspend fun connect(): RutisChannel {
        if (!claimed.compareAndSet(false, true) || channel.closed) {
            throw RutisLinkException.Refused("binder-closed")
        }
        return channel
    }

    /** Runs once on the main looper, including when registered after disconnection. */
    fun onClose(callback: () -> Unit) = channel.onClose(callback)

    override fun close() = channel.close()
}

@Suppress("DEPRECATION")
internal fun Context.ownsPermission(owner: String, permission: String): Boolean {
    val info = packageManager.getPermissionInfo(permission, 0)
    return info.packageName == owner && info.protectionLevel == PermissionInfo.PROTECTION_SIGNATURE
}

/**
 * Create one per service. Return [binder] from onBind and [close] on destruction.
 * The service must declare the package's signature permission. [onConnect] runs
 * on the main looper after a round trip to the caller's private Messenger.
 */
class BinderEndpoint(
    context: Context,
    permission: String,
    onConnect: (BinderPeer) -> Unit,
) : Closeable {
    private val app = context.applicationContext
    private val closed = AtomicBoolean()
    private val clients = mutableMapOf<IBinder, BinderChannel>()

    init {
        require(app.ownsPermission(app.packageName, permission)) { "Expected a local signature permission" }
    }

    private val handler = Handler(Looper.getMainLooper()) { message ->
        val client = message.replyTo
        val uid = message.sendingUid
        fun permitted() = uid >= 0 && app.checkPermission(permission, -1, uid) == PackageManager.PERMISSION_GRANTED
        if (!closed.get() && message.control(OPEN) && client != null && permitted() &&
            client.binder !in clients && clients.size < 16
        ) {
            val channel = BinderChannel(
                uid, ::permitted,
                connected = { if (closed.get()) it.close() else onConnect(BinderPeer(it)) },
                disconnected = { clients.remove(client.binder) },
            )
            clients[client.binder] = channel
            channel.offer(client)
        }
        true
    }
    val binder: IBinder = Messenger(handler).binder

    override fun close() {
        if (closed.compareAndSet(false, true)) handler.post { clients.values.forEach { it.close() } }
    }
}
