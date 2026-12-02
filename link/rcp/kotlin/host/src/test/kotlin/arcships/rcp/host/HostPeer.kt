package arcships.rcp.host

import java.io.File
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*

fun main() = runBlocking {
    val config = Json.parseToJsonElement(File(System.getenv("RCP_FIXTURE")).readText()).jsonObject
    exchange(config, File(config.getValue("readyFile").jsonPrimitive.content), ProcessHandle.current().pid())
}
