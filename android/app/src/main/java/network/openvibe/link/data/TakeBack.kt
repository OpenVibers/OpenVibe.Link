package network.openvibe.link.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.IOException

/**
 * Taking back a one-time photo or location (plan item 166): Actor deletes the photo from Media or erases the
 * location, and tells the asking run. The same action as "Take it back" on openvibe.actor/me/approvals/<id>
 * (`POST /api/v1/me/approvals/:id/revoke`).
 *
 * Plain JVM code (no Android types), so a test can run it against a stub Actor.
 */
object TakeBack {
    /** Actor's approval ids. The id goes into a URL path, so anything else is never sent. */
    private val APPROVAL_ID = Regex("apr_[0-9A-HJKMNP-TV-Z]{26}")
    private val json = Json { ignoreUnknownKeys = true }

    /** What the phone knows about one answered request. */
    sealed interface Status {
        /** Actor says it is still shared: the button is shown. */
        data object Shared : Status
        /** Actor says it was taken back (here, in a browser or earlier): no button. */
        data object TakenBack : Status
        /** This Actor cannot take it back, or the request is not an answered one of yours: no card. */
        data object NotOffered : Status
        /** The check failed. The button stays, because taking back is safe to try and to repeat. */
        data object Unknown : Status
    }

    sealed interface Outcome {
        data class Done(val runTold: Boolean) : Outcome
        data class Failed(val message: String) : Outcome
    }

    /**
     * What a card that was taken back says. Actor's confirmed `revoked_at` is the deletion; that the agent was told is
     * said only when Actor confirmed it (`run_told: true` on this phone's take-back). One taken back in a browser,
     * earlier, or with `run_told: false` says the notice was not confirmed instead of claiming it.
     */
    fun receipt(runTold: Boolean): String =
        if (runTold) "You took this back. It is removed, and your agent was told not to use it."
        else "You took this back. It is removed. Actor did not confirm that your agent was told."

    /** An answered photo or location request of Actor's, with an id that can be sent. */
    fun offered(item: ActionItem): Boolean =
        item.service == "actor" && item.isApproval && item.deviceKind != null && item.state == "approved" &&
            APPROVAL_ID.matches(item.id)

    /**
     * What Approvals may offer to take back, newest first, at most [max]. Actor's Action Center (the Dock's answer)
     * lists only the requests that still wait, so an answered photo or location is gone from it the moment it is
     * answered: the ones this phone answered ([TakeBackLedger.answered]) are what is left to offer. An answered one the
     * Dock does list (a later Actor) counts once. Each is still shown only after Actor says where it stands ([check]).
     */
    fun sharedFrom(dock: List<ActionItem>, answered: List<ActionItem>, max: Int = 10): List<ActionItem> =
        (dock.filter { offered(it) } + answered.filter { offered(it) })
            .sortedByDescending { it.updatedAt ?: it.createdAt }.distinctBy { it.id }.take(max)

    /** `GET /api/v1/me/approvals/:id`. An Actor without `revoked_at` in its answer cannot take things back yet. */
    fun check(client: OkHttpClient, actor: String, token: String, item: ActionItem): Status {
        if (!offered(item)) return Status.NotOffered
        val request = Request.Builder().url("$actor/api/v1/me/approvals/${item.id}")
            .header("Authorization", "Bearer $token").header("Accept", "application/json").get().build()
        return try {
            client.newCall(request).execute().use { response ->
                val body = response.body?.string().orEmpty()
                when {
                    response.code == 404 -> Status.NotOffered
                    !response.isSuccessful -> Status.Unknown
                    else -> {
                        val doc = parse(body) ?: return Status.Unknown
                        if (doc["id"] != JsonPrimitive(item.id)) return Status.Unknown
                        val revoked = doc["revoked_at"] ?: return Status.NotOffered
                        when {
                            revoked is JsonPrimitive && revoked.isString && revoked.content.isNotEmpty() -> Status.TakenBack
                            revoked != JsonNull -> Status.Unknown
                            doc["state"] == JsonPrimitive("approved") -> Status.Shared
                            else -> Status.NotOffered
                        }
                    }
                }
            }
        } catch (e: IOException) {
            Status.Unknown
        }
    }

    /**
     * `POST /api/v1/me/approvals/:id/revoke`. Only a 200 that names a time it was taken back counts as done: an error,
     * a lost answer or an unreadable one never says "taken back". Actor makes a repeat a no-op, so trying again is safe.
     */
    fun revoke(client: OkHttpClient, actor: String, token: String, item: ActionItem): Outcome {
        if (!offered(item)) return Outcome.Failed("Only a shared photo or location can be taken back.")
        val request = Request.Builder().url("$actor/api/v1/me/approvals/${item.id}/revoke")
            .header("Authorization", "Bearer $token").header("Accept", "application/json")
            .post("{}".toRequestBody("application/json; charset=utf-8".toMediaType())).build()
        return try {
            client.newCall(request).execute().use { response ->
                val body = response.body?.string().orEmpty()
                val doc = parse(body)
                val detail = (doc?.get("detail") as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf { it.isNotBlank() }
                when (response.code) {
                    200 -> {
                        val at = doc?.get("revoked_at") as? JsonPrimitive
                        if (doc?.get("id") == JsonPrimitive(item.id) && at != null && at.isString && at.content.isNotEmpty()) {
                            Outcome.Done(runTold = doc["run_told"] == JsonPrimitive(true))
                        } else Outcome.Failed("Actor did not confirm it. Try again.")
                    }
                    401 -> Outcome.Failed("Your session ended. Sign in again, then try again.")
                    404 -> Outcome.Failed(detail ?: "Actor cannot take this back here. Open it in a browser.")
                    409 -> Outcome.Failed(detail ?: "Nothing was shared for this request.")
                    503 -> Outcome.Failed(detail ?: "It could not be deleted just now. Nothing changed. Try again.")
                    else -> Outcome.Failed(detail ?: "Actor answered ${response.code}. Try again.")
                }
            }
        } catch (e: IOException) {
            Outcome.Failed("No answer from Actor. It may be taken back already: try again to be sure.")
        }
    }

    private fun parse(text: String): JsonObject? = try {
        json.parseToJsonElement(text) as? JsonObject
    } catch (e: Exception) {
        null
    }
}

/**
 * What the phone knows per request, and the one take-back on its way for each. A second tap while one is on its way
 * sends nothing; a check that started before a take-back never shows it as shared again; after sign-out ([clear]) a
 * late answer for the old account is dropped. `statuses` and `answers` are Compose state in the app and plain
 * collections in tests.
 */
class TakeBackLedger(
    private val statuses: MutableMap<String, TakeBack.Status> = HashMap(),
    private val answers: MutableList<ActionItem> = ArrayList(),
    /** The take-backs Actor confirmed it told the asking run about (`run_told: true`); nothing else counts as told. */
    private val told: MutableMap<String, Boolean> = HashMap(),
) {
    private val sending = HashSet<String>()
    private var epoch = 0

    /**
     * A photo or location this phone is about to answer, kept for this session because the Dock stops listing it once
     * it is answered. Kept before the answer is sent, so an answer whose reply was lost can still be taken back;
     * Actor's check shows nothing for one it never recorded (still pending there). Dropped after sign-out ([clear]).
     */
    @Synchronized fun remember(item: ActionItem, at: Int, now: String) {
        if (at != epoch) return
        val answered = item.copy(bucket = "done", state = "approved", updatedAt = now, actions = listOf("open"))
        if (!TakeBack.offered(answered)) return
        answers.removeAll { it.id == item.id }
        answers.add(0, answered)
        while (answers.size > ANSWERS_MAX) answers.removeAt(answers.size - 1)
    }

    @Synchronized fun answered(): List<ActionItem> = answers.toList()

    @Synchronized fun status(id: String): TakeBack.Status? = statuses[id]

    @Synchronized fun sending(id: String): Boolean = id in sending

    /** Whether Actor confirmed the agent was told this one was taken back ([TakeBack.receipt]). */
    @Synchronized fun told(id: String): Boolean = told[id] == true

    /** The epoch to hand back to [checked] or [finish]. */
    @Synchronized fun epoch(): Int = epoch

    @Synchronized fun checked(id: String, at: Int, status: TakeBack.Status) {
        if (at != epoch || statuses[id] == TakeBack.Status.TakenBack) return
        statuses[id] = status
    }

    /** Starts one take-back: null when it is taken back already or one is on its way. */
    @Synchronized fun begin(id: String): Int? {
        if (statuses[id] == TakeBack.Status.TakenBack || !sending.add(id)) return null
        return epoch
    }

    @Synchronized fun finish(id: String, at: Int, outcome: TakeBack.Outcome) {
        if (at != epoch) return
        sending.remove(id)
        if (outcome is TakeBack.Outcome.Done) {
            statuses[id] = TakeBack.Status.TakenBack
            if (outcome.runTold) told[id] = true
        }
    }

    @Synchronized fun clear() {
        epoch++
        sending.clear()
        statuses.clear()
        answers.clear()
        told.clear()
    }

    private companion object {
        const val ANSWERS_MAX = 10
    }
}
