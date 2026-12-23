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

    /** Actor's approval page for one camera or location request, built from the app's own constant, never an href. */
    fun browserPage(item: ActionItem): String? {
        if (item.service != "actor" || item.deviceKind == null || !ID.matches(item.id)) return null
        return "${Api.ACTOR}/me/approvals/${item.id}"
    }

    private val ID = Regex("[A-Za-z0-9_-]{1,80}")
}
