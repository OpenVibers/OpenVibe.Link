package network.openvibe.link.data

/**
 * What agents can use on this phone, in the words "This phone" shows, and how the person takes location back. Plain
 * Kotlin with no Android calls, so the unit tests hold the rules: the camera is never held (a photo request opens the
 * system camera for one picture), location is answered once and approximate unless precise is chosen, and agent
 * notifications come only while Stay connected is on.
 */
object DeviceAccess {
    /** Android 13 added Context.revokeSelfPermissionsOnKill: from there the app can give location back by itself. */
    const val SELF_REVOKE_SDK = 33

    enum class Location { OFF, APPROXIMATE, PRECISE, ENDING }

    /** How "Turn off" works: the app gives the permission back itself, or Android's settings page does it. */
    enum class Revoke { SELF, SETTINGS }

    const val CAMERA_LINE = "Not held by this app. A photo request opens your camera app for one picture you take."

    fun location(coarse: Boolean, fine: Boolean, ending: Boolean): Location = when {
        !coarse && !fine -> Location.OFF
        ending -> Location.ENDING
        fine -> Location.PRECISE
        else -> Location.APPROXIMATE
    }

    fun locationLine(state: Location, stayConnected: Boolean): String = when (state) {
        Location.OFF -> "Off. Each request asks you, shares once and is approximate unless you choose precise."
        Location.APPROXIMATE -> "Android still allows approximate location. Turn it off when you are done."
        Location.PRECISE -> "Android still allows precise location. Turn it off when you are done."
        Location.ENDING -> if (stayConnected) "Turns off when you close the app and Stay connected is off."
            else "Turns off when you close the app."
    }

    /** The button "This phone" shows for location, or null when there is nothing to take back. */
    fun locationAction(state: Location, sdk: Int): String? = when (state) {
        Location.OFF, Location.ENDING -> null
        else -> if (revokeRoute(sdk) == Revoke.SELF) "Turn off location" else "Turn off in Android settings"
    }

    fun revokeRoute(sdk: Int): Revoke = if (sdk >= SELF_REVOKE_SDK) Revoke.SELF else Revoke.SETTINGS

    /** After a one-time share the app gives location back where Android lets it, so it is never left allowed. */
    fun givesBackAfterShare(sdk: Int): Boolean = revokeRoute(sdk) == Revoke.SELF

    fun notificationsLine(stayConnected: Boolean, allowed: Boolean): String = when {
        !stayConnected -> "Off. Your agents' notifications come only while Stay connected is on."
        !allowed -> "Android blocks this app's notifications. Allow them in Android's settings to see your agents' notices."
        else -> "On while Stay connected is on. Turn Stay connected off to stop them."
    }
}
