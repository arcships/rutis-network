package arcships.rcp.host

import androidx.test.platform.app.InstrumentationRegistry
import java.io.File
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import org.junit.Test

class DeviceTest {
    @Test fun exchangeWithPeer() = runBlocking {
        val id = requireNotNull(InstrumentationRegistry.getArguments().getString("case"))
        require(id.matches(Regex("rcp-sdk-[0-9]+")))
        val dir = File(InstrumentationRegistry.getInstrumentation().targetContext.cacheDir, id)
        exchange(Json.parseToJsonElement(File(dir, "fixture.json").readText()).jsonObject, dir)
    }
}
