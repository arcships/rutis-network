package arcships.binder.client

import android.app.Activity
import android.os.Bundle
import android.widget.TextView
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.launch

/** Install the service APK first, then open this app. */
class ClientActivity : Activity() {
    private val scope = CoroutineScope(Dispatchers.Main)
    private lateinit var client: Client

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val status = TextView(this).also { setContentView(it) }
        client = Client(this, "panel")
        scope.launch {
            combine(client.state, client.ready, client.remote) { state, event, echo ->
                Triple(state, event, echo)
            }.collectLatest { (state, event, echo) ->
                status.text = state.toString()
                if (event != null && echo != null) {
                    try {
                        val answer = echo.roundTrip("hello")
                        status.text = "Ready $event\n$answer"
                    } catch (cancel: CancellationException) {
                        throw cancel
                    } catch (_: Exception) {
                        status.text = "Call failed"
                    }
                }
            }
        }
        client.start()
    }

    override fun onDestroy() {
        scope.cancel()
        client.close()
        super.onDestroy()
    }
}
