package network.openvibe.link.data

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat

/** Android's location grant for this app: read it, and give it back (DeviceAccess holds the rules). */
object LocationGrant {
    private val PERMISSIONS = listOf(Manifest.permission.ACCESS_COARSE_LOCATION, Manifest.permission.ACCESS_FINE_LOCATION)

    /** Given back and waiting for the app to close. Process memory is right: once it closes the grant is gone. */
    var ending: Boolean by mutableStateOf(false)
        private set

    fun state(context: Context): DeviceAccess.Location = DeviceAccess.location(
        coarse = granted(context, Manifest.permission.ACCESS_COARSE_LOCATION),
        fine = granted(context, Manifest.permission.ACCESS_FINE_LOCATION),
        ending = ending,
    )

    /** After a one-time share: on Android 13+ the permission ends when the app closes, whatever Android's prompt said. */
    fun afterShare(context: Context) {
        if (DeviceAccess.givesBackAfterShare(Build.VERSION.SDK_INT)) giveBack(context)
    }

    /** "Turn off location": the app gives it back on Android 13+, and opens Android's page for this app before that. */
    fun turnOff(context: Context) {
        when (DeviceAccess.revokeRoute(Build.VERSION.SDK_INT)) {
            DeviceAccess.Revoke.SELF -> giveBack(context)
            DeviceAccess.Revoke.SETTINGS -> context.startActivity(
                Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", context.packageName, null))
                    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
            )
        }
    }

    private fun giveBack(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
        if (PERMISSIONS.none { granted(context, it) }) return
        context.revokeSelfPermissionsOnKill(PERMISSIONS)
        ending = true
    }

    private fun granted(context: Context, permission: String) =
        ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED
}
