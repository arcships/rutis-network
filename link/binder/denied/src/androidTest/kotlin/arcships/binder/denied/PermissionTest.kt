package arcships.binder.denied

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.content.pm.PackageManager
import android.os.IBinder
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Assert.fail
import org.junit.Test

class PermissionTest {
    @Test
    fun callerWithoutPermissionIsRejectedByAndroid() {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val permission = "arcships.binder.demo.server.BIND"
        val component = ComponentName("arcships.binder.demo.server", "arcships.binder.server.EchoService")
        assertEquals(permission, context.packageManager.getServiceInfo(component, 0).permission)
        assertEquals(PackageManager.PERMISSION_DENIED, context.checkSelfPermission(permission))
        val connection = object : ServiceConnection {
            override fun onServiceConnected(name: ComponentName, service: IBinder) {}
            override fun onServiceDisconnected(name: ComponentName) {}
        }
        try {
            context.bindService(Intent().setComponent(component), connection, Context.BIND_AUTO_CREATE)
            fail("Expected the platform to reject this caller before service admission")
        } catch (_: SecurityException) {
            // Intentionally bypass the client adapter to check the exported service boundary.
        } finally {
            try {
                context.unbindService(connection)
            } catch (_: IllegalArgumentException) {
                // The failed bind registered no dispatcher on this platform.
            }
        }
    }
}
