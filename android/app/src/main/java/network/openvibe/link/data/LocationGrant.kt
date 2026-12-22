package network.openvibe.link.data

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat

/** Android's location grant for this app: read it, gate the app's own reads, give it back (DeviceAccess holds the rules). */
object LocationGrant {
    private val PERMISSIONS = listOf(Manifest.permission.ACCESS_COARSE_LOCATION, Manifest.permission.ACCESS_FINE_LOCATION)

    /** Process memory is right: once the app closes, Android's grant is gone and so is anything pending here. */
    private val gate = DeviceAccess.LocationGate()

    /** Bumped on every change of the gate, so "This phone" reads the state again. */
    var changes: Int by mutableIntStateOf(0)
        private set

    fun state(context: Context): DeviceAccess.Location {
        val coarse = granted(context, Manifest.permission.ACCESS_COARSE_LOCATION)
        val fine = granted(context, Manifest.permission.ACCESS_FINE_LOCATION)
        if (!coarse && !fine) gate.released()
        return DeviceAccess.location(coarse, fine, handedBack = gate.handedBack, turnedOff = gate.turnedOff)
    }

    /** The person tapped "Share … once": a ticket for one reading, or null while their "Turn off" still holds. */
    fun begin(context: Context): Long? = gate.begin(held = PERMISSIONS.any { granted(context, it) })

    /** False once the person turned location off, even for a reading already under way: nothing is sent then. */
    fun allows(ticket: Long): Boolean = gate.allows(ticket)

    fun finish(ticket: Long) = gate.finish(ticket)

    /**
     * Right after Android's prompt answers, whatever it answered and before any reading: on Android 13+ any grant is
     * handed back so it ends when the app closes. Before 13 the app cannot, and the returned line says so.
     */
    fun afterPrompt(context: Context): String? {
        val coarse = granted(context, Manifest.permission.ACCESS_COARSE_LOCATION)
        val fine = granted(context, Manifest.permission.ACCESS_FINE_LOCATION)
        if (DeviceAccess.handsBackAfterPrompt(Build.VERSION.SDK_INT, coarse, fine)) giveBack(context)
        return DeviceAccess.stillAllowedNotice(Build.VERSION.SDK_INT, coarse, fine)
    }

    /**
     * "Turn off location": from this moment the app reads no location (a reading under way is not sent), then the app
     * gives the grant back on Android 13+ or opens Android's page for this app before that.
     */
    fun turnOff(context: Context) {
        gate.turnOff()
        changes++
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
        gate.handBack()
        changes++
    }

    private fun granted(context: Context, permission: String) =
        ContextCompat.checkSelfPermission(context, permission) == PackageManager.PERMISSION_GRANTED
}
