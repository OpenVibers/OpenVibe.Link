package network.openvibe.link.data

/**
 * A `device.notify` approval: an agent asks to tell the person something on this phone (Actor's `notify_phone` at
 * `ask`). Approved, the notice lands in the person's Action Center, and this phone raises it as a notification only
 * from the Stay connected service (StayConnectedService.pollNotices). With Stay connected off, or Android blocking this
 * app's notifications, it shows in Activity and on the web only. The card says which, before the person answers
 * (plan 2026-10-22: "notifications only during Keep connected"; the switch is called Stay connected in this app).
 *
 * Plain Kotlin with no Android types, so the words and the match are unit tested on their own.
 */
object NotifyReach {
    /**
     * Actor's plain words for the kind (OpenVibe.Actor server/agents/kinds.js, LABELS['device.notify']). The Action
     * Center item of an approval has no kind field of its own, so its summary leads with these words, alone or
     * followed by " · " and the thread it came from (server/actions/items.js approvalItem).
     */
    const val LABEL = "notifying your phone"

    /** True for Actor's approval to notify this phone, and for nothing else. */
    fun isRequest(service: String, kind: String, summary: String?): Boolean {
        if (service != "actor" || kind != "approval" || summary == null) return false
        val text = summary.trim()
        return text.equals(LABEL, ignoreCase = true) || text.startsWith("$LABEL · ", ignoreCase = true)
    }

    /** Whether an approved notice would reach this phone as a notification now, and the sentence that says so. */
    data class Reach(val reaches: Boolean, val line: String)

    /**
     * Whether Android lets the notice out: the app's notifications are on and the "Your agents" channel
     * (StayConnectedService.AGENTS_CHANNEL) is not turned off. A channel at IMPORTANCE_NONE (0) drops the notice even
     * while the app's notifications are on. No channel yet counts as allowed: Stay connected makes it, at the default
     * importance, when it starts.
     */
    fun androidAllows(appEnabled: Boolean, agentsChannelImportance: Int?): Boolean =
        appEnabled && agentsChannelImportance != IMPORTANCE_NONE

    /** android.app.NotificationManager.IMPORTANCE_NONE, kept here so this file has no Android types. */
    const val IMPORTANCE_NONE = 0

    /**
     * [unpaired]: the link reports this phone unpaired (LinkController.state "revoked"). The Stay connected service
     * then stops its loop (StayConnectedService.watch), so it no longer checks for notices, even with the switch on.
     */
    fun reach(stayConnected: Boolean, unpaired: Boolean, androidAllows: Boolean): Reach = when {
        !stayConnected -> Reach(false,
            "Stay connected is off, so this will not pop up on this phone. It shows in Activity. " +
                "Turn on Stay connected on This phone to get it as a notification.")
        unpaired -> Reach(false,
            "This phone was unpaired, so this will not pop up on this phone. It shows in Activity. " +
                "Pair this phone again to get it as a notification.")
        !androidAllows -> Reach(false,
            "Android blocks this app's notifications, so this will not pop up on this phone. It shows in Activity. " +
                "Allow them, and Your agents, in Android's settings.")
        else -> Reach(true,
            "Stay connected is on, so this will pop up on this phone. " +
                "Phone notifications come only while Stay connected is on.")
    }
}
