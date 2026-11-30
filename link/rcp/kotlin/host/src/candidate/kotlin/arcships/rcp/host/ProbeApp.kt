package arcships.rcp.host

import arcships.rutis.Plugin
import arcships.rutis.RutisApp

internal fun probeApp(probe: Plugin, link: RcpHostLink, peer: String) =
    RutisApp(plugins = listOf(probe), link = link, id = "kotlin", servicesOnly = peer != "go", log = { println(it) })
