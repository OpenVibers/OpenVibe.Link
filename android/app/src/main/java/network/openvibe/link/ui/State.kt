package network.openvibe.link.ui

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import network.openvibe.link.data.ActionItem
import network.openvibe.link.data.ActionsDoc
import network.openvibe.link.data.Api
import network.openvibe.link.data.Session
import network.openvibe.link.data.Store
import network.openvibe.link.data.LinkController
import network.openvibe.link.data.TakeBack
import network.openvibe.link.data.TakeBackLedger
import kotlinx.coroutines.CancellationException
import org.json.JSONObject

/** Intents the activity received, for the Compose tree to read (a deep link can arrive while it is already drawn). */
object Incoming {
    var pairCode: String? by mutableStateOf(null)
    /** The server a refused pair link named, so the pair screen can say it instead of pairing with it. */
    var pairRefused: String? by mutableStateOf(null)
    var authUri: String? by mutableStateOf(null)
}

/** One short line for the person: a toast, then cleared. */
object Messages {
    var text: String? by mutableStateOf(null)

    fun show(message: String?) {
        if (!message.isNullOrBlank()) text = message
    }
}

/**
 * The person's Action Center, the same answer the Dock's activity tab and the bell read. It is cached in memory only
 * for the life of the process; every screen that needs it asks for a refresh.
 */
object ActionsRepo {
    var doc: ActionsDoc? by mutableStateOf(null)
        private set
    var loading: Boolean by mutableStateOf(false)
        private set
    var error: String? by mutableStateOf(null)
        private set

    val approvals: List<ActionItem>
        get() = doc?.buckets?.values?.flatten()?.filter { it.isApproval && it.isPending }?.sortedByDescending { it.createdAt }.orEmpty()

    /** Whether each answered photo or location is still shared, the ones this phone answered, and each take-back. */
    val shares = TakeBackLedger(mutableStateMapOf(), mutableStateListOf(), mutableStateMapOf())

    /**
     * Answered photo and location requests, newest first: what Approvals may offer to take back. The Dock lists only
     * what still waits, so these are mostly the ones this phone answered in this session (TakeBack.sharedFrom).
     */
    val shared: List<ActionItem>
        get() = TakeBack.sharedFrom(doc?.buckets?.values?.flatten().orEmpty(), shares.answered())

    val activity: List<ActionItem>
        get() = doc?.buckets?.values?.flatten()?.sortedByDescending { it.updatedAt ?: it.createdAt }.orEmpty()

    suspend fun refresh() {
        if (!Store.signedIn) return
        if (!Session.hasSession()) return
        loading = true
        error = null
        try {
            if (LinkController.connected) {
                val id = LinkController.info()?.let { JSONObject(it).optString("device_id") }
                if (!id.isNullOrBlank()) runCatching { Api.devicePresence(id) }
            }
            val at = shares.epoch()
            doc = Api.actions()
            // Asked again on every refresh: it may have been taken back in a browser since.
            for (item in shared) {
                if (shares.status(item.id) == TakeBack.Status.TakenBack) continue
                val status = try { Api.sharedStatus(item) } catch (e: CancellationException) { throw e } catch (e: Exception) { TakeBack.Status.Unknown }
                shares.checked(item.id, at, status)
            }
        } catch (e: Exception) {
            error = e.message ?: "Could not read your activity."
        } finally {
            loading = false
        }
    }

    suspend fun decide(item: ActionItem, approve: Boolean) {
        Api.decide(item, approve)
        refresh()
    }

    /**
     * Take back one shared photo or location. null when it is taken back already or a take-back for it is on its way,
     * so a double tap sends one request. An answer that was not read (the screen left first) is never "taken back".
     */
    suspend fun takeBack(item: ActionItem): TakeBack.Outcome? {
        val at = shares.begin(item.id) ?: return null
        var outcome: TakeBack.Outcome = TakeBack.Outcome.Failed("No answer was read. Try again to be sure.")
        try {
            outcome = try { Api.takeBack(item) } catch (e: CancellationException) { throw e }
                catch (e: Exception) { TakeBack.Outcome.Failed(e.message ?: "It was not taken back.") }
        } finally {
            shares.finish(item.id, at, outcome)
        }
        return outcome
    }

    /**
     * Right before a photo or location answer is sent: keep it to offer "Take it back", for the account that was
     * signed in when the answer began ([at] is [TakeBackLedger.epoch] then; after a sign-out it is dropped).
     */
    fun answering(item: ActionItem, at: Int) = shares.remember(item, at, java.time.Instant.now().toString())

    fun clear() {
        shares.clear()
        doc = null
        error = null
    }
}
