package arcships.rcp.host

import arcships.rutis.Plugin
import arcships.rutis.RutisApp

internal fun probeApp(probe: Plugin, link: RcpHostLink, peer: String, id: String) =
    RutisApp(plugins = listOf(probe), link = link, id = id, servicesOnly = peer != "go", log = { println(it) })
