package network.openvibe.link.data

/**
 * The phone's lasting Stop ("Stop agents on this phone", off until the person turns it on). While it is on, this app
 * sends no camera or location answer to any agent; declining still goes, because a no shares nothing. It is saved with
 * the app's settings (Store), so closing the app, a crash or a reboot leaves it on: only the person resumes.
 *
 * The same request can always be handed over to Actor's own approval page in a browser ([browserPage]), which the
 * person may use from another device or on purpose from this one.
 */
object PhoneStop {
    const val REFUSED = "Agents are stopped on this phone. Turn the stop off on This phone, or answer in a browser."

    /** Null when the answer may be sent; otherwise the reason it is refused. */
    fun refusal(stopped: Boolean, item: ActionItem, decision: String?): String? =
        if (stopped && item.deviceKind != null && decision != "decline") REFUSED else null

    /**
     * Runs [send] with the token only if [allowed] still holds once the token is in hand; null when it does not. Reading
     * the token can wait many seconds on a refresh, and the person may turn the stop on meanwhile, so [allowed] is asked
     * before the token and again right before [send]: nothing leaves the phone once the stop is on.
     */
    inline fun <T> whileAllowed(allowed: () -> Boolean, token: () -> String, send: (String) -> T): T? {
        if (!allowed()) return null
        val held = token()
        if (!allowed()) return null
        return send(held)
    }

    /** Actor's approval page for one camera or location request, built from the app's own constant, never an href. */
    fun browserPage(item: ActionItem): String? {
        if (item.service != "actor" || item.deviceKind == null || !ID.matches(item.id)) return null
        return "${Api.ACTOR}/me/approvals/${item.id}"
    }

    /**
     * Turns the stop on or off. [save] writes it to disk and says whether that worked; only then does [show] change what
     * the app enforces and shows. A write that fails changes nothing, so a switch that says "on" is on after a restart
     * too, and a resume that could not be saved leaves the stop on.
     */
    fun turn(on: Boolean, save: (Boolean) -> Boolean, show: (Boolean) -> Unit): Boolean {
        if (!save(on)) return false
        show(on)
        return true
    }

    /**
     * Whether this phone tells Actor it is online. Actor sends a camera or location request to a named phone only while
     * it hears from it, so a stopped phone stays silent: Actor then tells the agent the phone is not there, instead of
     * parking the agent for hours on a request this app will refuse.
     */
    fun sendsPresence(stopped: Boolean, deviceId: String): Boolean = !stopped && DEVICE.matches(deviceId)

    private val ID = Regex("[A-Za-z0-9_-]{1,80}")
    private val DEVICE = Regex("dev_[0-9A-HJKMNP-TV-Z]{26}")
}
