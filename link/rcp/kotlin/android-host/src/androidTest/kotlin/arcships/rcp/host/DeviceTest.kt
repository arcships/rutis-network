package arcships.rcp.host

import androidx.test.platform.app.InstrumentationRegistry
import java.io.File
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import org.junit.Test

class DeviceTest {
    @Test fun exchangeWithPeer() = runBlocking {
        val id = requireNotNull(InstrumentationRegistry.getArguments().getString("case"))
        require(id.matches(Regex("rcp-sdk-[0-9]+")))
        val dir = File(InstrumentationRegistry.getInstrumentation().targetContext.cacheDir, id)
        val sibling = File(dir, "sibling")
        if (File(sibling, "fixture.json").isFile) launch { exchangeIn(sibling) }
        exchangeIn(dir)
    }

    private suspend fun exchangeIn(dir: File) {
        exchange(Json.parseToJsonElement(File(dir, "fixture.json").readText()).jsonObject, dir, android.os.Process.myPid().toLong())
    }
}
