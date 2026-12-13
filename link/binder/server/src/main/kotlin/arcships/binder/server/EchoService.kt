package arcships.binder.server

import android.app.Service
import android.content.Intent
import android.os.Process
import arcships.binder.BinderEndpoint
import arcships.rutis.Rutis
import arcships.rutis.RutisApp
import arcships.rutis.RutisClient
import arcships.rutis.RutisService
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

@RutisClient
interface Feedback {
    suspend fun identify(value: String): String
    suspend fun onReady(instance: String)
}

@RutisService
class Echo(private val client: Feedback, private val instance: String) {
    fun instance(): String = instance
    fun pid(): Int = Process.myPid()
    fun uid(): Int = Process.myUid()
    fun echo(bytes: ByteArray): ByteArray = bytes
    suspend fun roundTrip(value: String): String = client.identify(value)
}

class EchoService : Service() {
    private lateinit var endpoint: BinderEndpoint

    override fun onCreate() {
        super.onCreate()
        endpoint = BinderEndpoint(this, "arcships.binder.demo.server.BIND") { peer ->
            // Each binding has its own SDK runtime. A second client cannot replace the first.
            val plugin = Rutis.define<Rutis.NoConfig>("echo", inject = listOf("feedback")) { ctx, _ ->
                val client = ctx.use<Feedback>("feedback")
                val instance = UUID.randomUUID().toString()
                ctx.provide("echo", Echo(client, instance))
                // A server-initiated business event, independent of any client request.
                ctx.launch {
                    try {
                        client.onReady(instance)
                    } catch (cancel: CancellationException) {
                        throw cancel
                    } catch (_: Exception) {
                        peer.close()
                    }
                }
            }
            val app = RutisApp(plugins = listOf(plugin), link = peer, id = "server", servicesOnly = true)
            peer.onClose { app.stop() }
            app.start()
        }
    }

    override fun onBind(intent: Intent) = endpoint.binder

    override fun onDestroy() {
        endpoint.close()
        super.onDestroy()
    }
}
