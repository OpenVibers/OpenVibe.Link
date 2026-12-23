package network.openvibe.link.data

/**
 * What agents can use on this phone, in the words "This phone" shows, and how the person takes location back. Plain
 * Kotlin with no Android calls, so the unit tests hold the rules: the camera is never held (a photo request opens the
 * system camera for one picture), location is answered once and approximate unless precise is chosen, and agent
 * notifications come only while Stay connected is on, the person is signed in and Android lets them through.
 */
object DeviceAccess {
    /** Android 13 added Context.revokeSelfPermissionsOnKill: from there the app can give location back by itself. */
    const val SELF_REVOKE_SDK = 33

    /**
     * OFF: Android does not allow it. TURNED_OFF: the person turned it off; Android may still list the grant until the
     * app closes (13+) or until they finish in Android's settings (before 13), but this app no longer reads it.
     * ENDING: handed back after a prompt; Android removes it when the app closes. APPROXIMATE/PRECISE: still allowed.
     */
    enum class Location { OFF, APPROXIMATE, PRECISE, ENDING, TURNED_OFF }

    /** How "Turn off" works: the app gives the permission back itself, or Android's settings page does it. */
    enum class Revoke { SELF, SETTINGS }

    const val CAMERA_LINE = "Not held by this app. A photo request opens your camera app for one picture you take."

    fun location(coarse: Boolean, fine: Boolean, handedBack: Boolean, turnedOff: Boolean): Location = when {
        !coarse && !fine -> Location.OFF
        turnedOff -> Location.TURNED_OFF
        handedBack -> Location.ENDING
        fine -> Location.PRECISE
        else -> Location.APPROXIMATE
    }

    fun locationLine(state: Location, stayConnected: Boolean, sdk: Int): String = when (state) {
        Location.OFF -> "Off. Each request asks you, shares once and is approximate unless you choose precise."
        Location.APPROXIMATE -> "Android still allows approximate location. Turn it off when you are done."
        Location.PRECISE -> "Android still allows precise location. Turn it off when you are done."
        Location.ENDING -> "Given back after sharing. Android removes it when you close the app" +
            (if (stayConnected) " and Stay connected is off." else ".") + " Each request still asks you."
        Location.TURNED_OFF -> if (revokeRoute(sdk) == Revoke.SELF) {
            "Off. This app no longer reads your location; Android removes the permission when you close the app" +
                (if (stayConnected) " and Stay connected is off." else ".")
        } else {
            "Off in this app. Android still allows it: finish in Android's settings."
        }
    }

    /** The button "This phone" shows for location, or null when there is nothing left to take back. */
    fun locationAction(state: Location, sdk: Int): String? = when (state) {
        Location.OFF -> null
        Location.TURNED_OFF -> if (revokeRoute(sdk) == Revoke.SETTINGS) "Turn off in Android settings" else null
        else -> if (revokeRoute(sdk) == Revoke.SELF) "Turn off location" else "Turn off in Android settings"
    }

    fun revokeRoute(sdk: Int): Revoke = if (sdk >= SELF_REVOKE_SDK) Revoke.SELF else Revoke.SETTINGS

    /**
     * After Android's location prompt, whatever came of it (allowed, precise refused but approximate allowed, the
     * request lost to a recreated screen, the share failing or never starting), any grant is handed back where Android
     * lets the app do so. It is asked for at once, before the share: Android only removes it when the app closes.
     */
    fun handsBackAfterPrompt(sdk: Int, coarse: Boolean, fine: Boolean): Boolean =
        revokeRoute(sdk) == Revoke.SELF && (coarse || fine)

    /** What to tell the person when a prompt left a grant Android will not let the app give back (before 13). */
    fun stillAllowedNotice(sdk: Int, coarse: Boolean, fine: Boolean): String? =
        if (revokeRoute(sdk) == Revoke.SETTINGS && (coarse || fine))
            "Android still allows location for this app. Turn it off in This phone when you are done."
        else null

    /** What a tap on "Share … once" says while the person's "Turn off location" waits for Android to finish. */
    fun refusedWhileOff(sdk: Int): String = if (revokeRoute(sdk) == Revoke.SELF)
        "You turned location off. It stays off until Android removes it when you close the app; then a request asks you again."
    else "You turned location off. Finish in Android's settings; then a request asks you again."

    /**
     * What the gate keeps across the app's process: the person's Off and a hand-back still owed. A reading's ticket is
     * deliberately not kept: consent is one tap in one running app, and a new process asks again.
     */
    interface Kept {
        var turnedOff: Boolean
        var handedBack: Boolean
    }

    class KeptInMemory : Kept {
        override var turnedOff = false
        override var handedBack = false
    }

    /**
     * The app's own switch on reading location, so "Turn off" holds at once while Android's removal waits for the app
     * to close. A read needs a ticket from the person's tap on "Share … once"; turning location off voids every ticket,
     * including one whose reading is under way, and refuses new ones until Android no longer allows location. The Off
     * and the hand-back are kept (on the phone, [Kept] is the app's preferences), so a restarted app still refuses and
     * asks Android again to remove what it still lists.
     */
    class LocationGate(private val kept: Kept = KeptInMemory()) {
        private var issued = 0L
        private var live: Long? = null

        val turnedOff: Boolean
            @Synchronized get() = kept.turnedOff
        val handedBack: Boolean
            @Synchronized get() = kept.handedBack

        /** The person's tap: a ticket for one reading, or null while their "Turn off" still waits for Android. */
        @Synchronized
        fun begin(held: Boolean): Long? {
            if (!held) released()
            if (kept.turnedOff) return null
            issued++
            live = issued
            return issued
        }

        @Synchronized
        fun allows(ticket: Long): Boolean = !kept.turnedOff && live == ticket

        @Synchronized
        fun finish(ticket: Long) {
            if (live == ticket) live = null
        }

        /**
         * A prompt answer or a screen that no longer knows which request it was for: whatever ticket is out is void,
         * so nothing is read on an answer the person can no longer see.
         */
        @Synchronized
        fun abandon() {
            live = null
        }

        @Synchronized
        fun handBack() {
            kept.handedBack = true
        }

        @Synchronized
        fun turnOff() {
            kept.turnedOff = true
            live = null
        }

        /** Android no longer allows location (or never did): nothing is pending any more. */
        @Synchronized
        fun released() {
            if (kept.turnedOff) kept.turnedOff = false
            if (kept.handedBack) kept.handedBack = false
        }

        /**
         * When the app starts again with Android still listing the grant: true when it must ask Android again to remove
         * it (13+), because the person turned it off or it was handed back before the app closed.
         */
        @Synchronized
        fun handBackOwed(sdk: Int, held: Boolean): Boolean =
            held && revokeRoute(sdk) == Revoke.SELF && (kept.turnedOff || kept.handedBack)
    }

    /**
     * Photos taken for a request whose screen was lost before the camera came back (the app was recreated or its
     * process ended): never shared, so they are deleted. Returns how many were.
     */
    fun discardPhotos(folder: java.io.File): Int =
        folder.listFiles()?.count { it.isFile && it.name.endsWith(".jpg") && it.delete() } ?: 0

    /** NotificationManager.IMPORTANCE_NONE: the person blocked the channel in Android's settings. */
    const val CHANNEL_BLOCKED = 0

    /**
     * Whether Android lets the "Your agents" channel through: there are no channels before Android 8 (26); from there
     * a channel that is missing (deleted) or set to IMPORTANCE_NONE shows nothing, whatever the app-wide switch says.
     */
    fun channelAllowed(sdk: Int, importance: Int?): Boolean = sdk < 26 || (importance != null && importance != CHANNEL_BLOCKED)

    /**
     * The notifications line from what Android has now, read each time "This phone" shows it or Stay connected or the
     * sign-in changes: the "Your agents" channel is made sure of before it is read (as the service does when it
     * starts), so turning Stay connected on for the first time on this screen reads the channel Android holds, never a
     * channel that was not created yet.
     */
    fun currentNotificationsLine(
        stayConnected: Boolean,
        signedIn: Boolean,
        linkRevoked: Boolean,
        sdk: Int,
        appAllowed: () -> Boolean,
        ensureChannel: () -> Unit,
        channelImportance: () -> Int?,
    ): String {
        if (!stayConnected || !signedIn || linkRevoked) {
            return notificationsLine(stayConnected, signedIn, linkRevoked, appAllowed = true, channelAllowed = true)
        }
        ensureChannel()
        return notificationsLine(true, true, linkRevoked = false, appAllowed = appAllowed(), channelAllowed = channelAllowed(sdk, channelImportance()))
    }

    /**
     * Agent notices are polled with the person's session while Stay connected runs, and posted on the "Your agents"
     * channel: each of those has to hold, or the line says which one does not. Stay connected's poll also ends once
     * OpenVibe.Bot refuses this phone's pairing (the link is "revoked"), so no notice comes until the phone is paired again.
     */
    fun notificationsLine(
        stayConnected: Boolean,
        signedIn: Boolean,
        linkRevoked: Boolean,
        appAllowed: Boolean,
        channelAllowed: Boolean,
    ): String = when {
        !stayConnected -> "Off. Your agents' notifications come only while Stay connected is on."
        linkRevoked -> "Off. This phone was unpaired: pair it again to get your agents' notifications."
        !signedIn -> "Off. Sign in to your OpenVibe account to get your agents' notifications."
        !appAllowed -> "Android blocks this app's notifications. Allow them in Android's settings to see your agents' notices."
        !channelAllowed -> "Android blocks the \"Your agents\" notifications. Allow them in Android's settings to see your agents' notices."
        else -> "On while Stay connected is on. Turn Stay connected off to stop them."
    }
}
