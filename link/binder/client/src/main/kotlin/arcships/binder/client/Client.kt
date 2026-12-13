package arcships.binder.client

import android.content.ComponentName
import android.content.Context
import arcships.binder.BinderLink
import arcships.rutis.Rutis
import arcships.rutis.RutisApp
import arcships.rutis.RutisClient
import arcships.rutis.RutisService
import java.io.Closeable
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow

@RutisClient
interface Echo {
    suspend fun instance(): String
    suspend fun pid(): Int
    suspend fun uid(): Int
    suspend fun echo(bytes: ByteArray): ByteArray
    suspend fun roundTrip(value: String): String
}

@RutisService
class Feedback(private val name: String, private val ready: (String) -> Unit) {
    fun identify(value: String) = "$name/$value"
    fun onReady(instance: String) = ready(instance)
}

class Client(context: Context, name: String) : Closeable {
    private val link = BinderLink(
        context,
        ComponentName("arcships.binder.demo.server", "arcships.binder.server.EchoService"),
        "arcships.binder.demo.server.BIND",
    )
    private val handle = MutableStateFlow<Echo?>(null)
    private val notice = MutableStateFlow<String?>(null)
    val remote = handle.asStateFlow()
    val ready = notice.asStateFlow()

    private val feedback = Rutis.define<Rutis.NoConfig>("feedback") { ctx, _ ->
        ctx.provide("feedback", Feedback(name) { notice.value = it })
        ctx.effect { notice.value = null }
    }
    private val consumer = Rutis.define<Rutis.NoConfig>("consumer", inject = listOf("echo")) { ctx, _ ->
        handle.value = ctx.use<Echo>("echo")
        ctx.effect { handle.value = null }
    }
    private val app = RutisApp(
        plugins = listOf(feedback, consumer), link = link, id = name, servicesOnly = true,
    )
    val state = app.state

    fun start() = app.start()

    override fun close() {
        app.stop()
        link.close()
    }
}
