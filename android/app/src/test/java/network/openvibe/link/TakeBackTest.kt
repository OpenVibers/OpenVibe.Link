package network.openvibe.link

import network.openvibe.link.data.ActionItem
import network.openvibe.link.data.TakeBack
import network.openvibe.link.data.TakeBackLedger
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.SocketPolicy
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

/** "Take it back" on Approvals, against a stub Actor (plan item 166). */
class TakeBackTest {
    private lateinit var actor: MockWebServer
    private val client = OkHttpClient.Builder().readTimeout(1, TimeUnit.SECONDS).build()
    private val id = "apr_01J9Z8K4Q7X2M5N8P3R6T0VW1A"
    private val photo = ActionItem(service = "actor", id = id, kind = "approval", bucket = "done", state = "approved",
        title = "Take one photo for your agent", summary = "device.camera · Read the label")

    @Before fun start() { actor = MockWebServer().apply { start() } }
    @After fun stop() { actor.shutdown() }

    private val base get() = actor.url("/").toString().trimEnd('/')
    private fun reply(code: Int, body: String) = actor.enqueue(MockResponse().setResponseCode(code).setBody(body))
    private fun revoked(told: Boolean) = """{"id":"$id","state":"approved","revoked_at":"2026-12-23T10:00:00.000Z","run_told":$told}"""

    @Test fun onlyAnAnsweredPhotoOrLocationOfActorsIsOffered() {
        assertTrue(TakeBack.offered(photo))
        assertTrue(TakeBack.offered(photo.copy(summary = "device.location · Find a pharmacy")))
        assertFalse(TakeBack.offered(photo.copy(state = "pending", bucket = "waiting")))
        assertFalse(TakeBack.offered(photo.copy(state = "declined")))
        assertFalse(TakeBack.offered(photo.copy(service = "chat")))
        assertFalse(TakeBack.offered(photo.copy(summary = "Pay 12 EUR")))
        assertFalse(TakeBack.offered(photo.copy(id = "apr_1/../../tasks")))
    }

    @Test fun takeItBackPostsToActorsRevokeRouteAndOnlyAConfirmedAnswerCountsAsDone() {
        reply(200, revoked(true))
        assertEquals(TakeBack.Outcome.Done(runTold = true), TakeBack.revoke(client, base, "tok", photo))
        val sent = actor.takeRequest()
        assertEquals("POST", sent.method)
        assertEquals("/api/v1/me/approvals/$id/revoke", sent.path)
        assertEquals("Bearer tok", sent.getHeader("Authorization"))

        reply(200, """{"id":"$id","state":"approved","revoked_at":null}""")
        assertTrue(TakeBack.revoke(client, base, "tok", photo) is TakeBack.Outcome.Failed)
        reply(200, "<html>ok</html>")
        assertTrue(TakeBack.revoke(client, base, "tok", photo) is TakeBack.Outcome.Failed)
        reply(200, revoked(false).replace(id, "apr_01J9Z8K4Q7X2M5N8P3R6T0VW9Z"))
        assertTrue(TakeBack.revoke(client, base, "tok", photo) is TakeBack.Outcome.Failed)
    }

    @Test fun aPhotoMediaCouldNotDeleteStaysSharedAndCanBeTriedAgain() {
        val ledger = TakeBackLedger()
        reply(503, """{"detail":"The photo could not be deleted just now. Nothing changed. Try again."}""")
        val at = ledger.begin(id)!!
        val failed = TakeBack.revoke(client, base, "tok", photo)
        ledger.finish(id, at, failed)
        assertEquals(TakeBack.Outcome.Failed("The photo could not be deleted just now. Nothing changed. Try again."), failed)
        assertNull(ledger.status(id))
        assertFalse(ledger.sending(id))

        reply(200, revoked(false))
        val again = ledger.begin(id)!!
        ledger.finish(id, again, TakeBack.revoke(client, base, "tok", photo))
        assertEquals(TakeBack.Status.TakenBack, ledger.status(id))
        assertNull("taken back: nothing more is sent", ledger.begin(id))
    }

    /**
     * The card left after a take-back claims only what Actor confirmed: the deletion (`revoked_at`) always, the
     * agent's notice only with `run_told: true`. Taken back with `run_told: false`, or found taken back by the check
     * (a browser, earlier), it says the notice was not confirmed.
     */
    @Test fun unconfirmedNoticeCopy() {
        val ledger = TakeBackLedger()
        reply(200, revoked(false))
        val at = ledger.begin(id)!!
        val out = TakeBack.revoke(client, base, "tok", photo)
        assertEquals(TakeBack.Outcome.Done(runTold = false), out)
        ledger.finish(id, at, out)
        assertEquals(TakeBack.Status.TakenBack, ledger.status(id))
        assertFalse(ledger.told(id))
        val unconfirmed = TakeBack.receipt(ledger.told(id))
        assertTrue(unconfirmed.contains("It is removed."))
        assertFalse("no claim the agent was told", unconfirmed.contains("agent was told not") || unconfirmed.contains("agent is told"))
        assertTrue(unconfirmed.contains("did not confirm that your agent was told"))

        val other = "apr_01J9Z8K4Q7X2M5N8P3R6T0VW2B"
        ledger.checked(other, ledger.epoch(), TakeBack.Status.TakenBack)
        assertFalse("taken back in a browser: the notice is not known here", ledger.told(other))

        assertNull("already taken back: nothing is sent", ledger.begin(other))
        val third = "apr_01J9Z8K4Q7X2M5N8P3R6T0VW3C"
        reply(200, revoked(true).replace(id, third))
        val thirdAt = ledger.begin(third)!!
        ledger.finish(third, thirdAt, TakeBack.revoke(client, base, "tok", photo.copy(id = third)))
        assertTrue(ledger.told(third))
        assertEquals("You took this back. It is removed, and your agent was told not to use it.", TakeBack.receipt(ledger.told(third)))

        ledger.clear()
        assertFalse("signed out: nothing is kept for the next account", ledger.told(third))
    }

    @Test fun aLostAnswerIsNeverTakenBack() {
        actor.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
        val out = TakeBack.revoke(client, base, "tok", photo)
        assertTrue(out is TakeBack.Outcome.Failed)
        assertTrue((out as TakeBack.Outcome.Failed).message.contains("try again"))
    }

    @Test fun twoTapsAtOnceSendOneRequest() {
        val ledger = TakeBackLedger()
        actor.enqueue(MockResponse().setBody(revoked(true)).setBodyDelay(300, TimeUnit.MILLISECONDS))
        val go = CountDownLatch(1)
        val outcomes = java.util.Collections.synchronizedList(mutableListOf<TakeBack.Outcome?>())
        val taps = List(2) {
            thread {
                go.await()
                val at = ledger.begin(id)
                if (at == null) outcomes.add(null) else {
                    val out = TakeBack.revoke(client, base, "tok", photo)
                    ledger.finish(id, at, out)
                    outcomes.add(out)
                }
            }
        }
        go.countDown()
        taps.forEach { it.join(5_000) }
        assertEquals(1, actor.requestCount)
        assertEquals(1, outcomes.count { it == null })
        assertEquals(TakeBack.Status.TakenBack, ledger.status(id))
    }

    @Test fun theCheckSaysWhereItStandsAndAFailureIsNotShared() {
        reply(200, """{"id":"$id","kind":"device.camera","state":"approved","revoked_at":null}""")
        assertEquals(TakeBack.Status.Shared, TakeBack.check(client, base, "tok", photo))
        assertEquals("/api/v1/me/approvals/$id", actor.takeRequest().path)
        reply(200, """{"id":"$id","state":"approved","revoked_at":"2026-12-23T10:00:00.000Z"}""")
        assertEquals(TakeBack.Status.TakenBack, TakeBack.check(client, base, "tok", photo))
        // An Actor from before taking back existed answers without revoked_at: no button that would fail.
        reply(200, """{"id":"$id","state":"approved"}""")
        assertEquals(TakeBack.Status.NotOffered, TakeBack.check(client, base, "tok", photo))
        reply(404, """{"detail":"No such request of yours."}""")
        assertEquals(TakeBack.Status.NotOffered, TakeBack.check(client, base, "tok", photo))
        reply(500, "")
        assertEquals(TakeBack.Status.Unknown, TakeBack.check(client, base, "tok", photo))
        reply(200, "not json")
        assertEquals(TakeBack.Status.Unknown, TakeBack.check(client, base, "tok", photo))
        actor.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
        assertEquals(TakeBack.Status.Unknown, TakeBack.check(client, base, "tok", photo))
    }

    @Test fun aBadIdIsNeverSent() {
        val bad = photo.copy(id = "apr_1/../../tasks")
        assertTrue(TakeBack.revoke(client, base, "tok", bad) is TakeBack.Outcome.Failed)
        assertEquals(TakeBack.Status.NotOffered, TakeBack.check(client, base, "tok", bad))
        assertEquals(0, actor.requestCount)
    }

    /**
     * Actor's Action Center (GET /api/v1/actions, what the Dock's answer is made of) lists an approval only while it
     * waits: once the photo or location is answered it is gone from the Dock. What this phone answered is still offered.
     */
    @Test fun aPhotoOrLocationAnsweredHereIsOfferedThoughTheDockNoLongerListsIt() {
        val ledger = TakeBackLedger()
        val asked = photo.copy(bucket = "waiting", state = "pending", actions = listOf("open", "decline"))
        assertTrue("still waiting: nothing to take back", TakeBack.sharedFrom(listOf(asked), ledger.answered()).isEmpty())

        ledger.remember(asked, ledger.epoch(), "2026-12-23T10:00:00Z")
        val shared = TakeBack.sharedFrom(emptyList(), ledger.answered())
        assertEquals(listOf(id), shared.map { it.id })
        reply(200, """{"id":"$id","kind":"device.camera","state":"approved","summary":"Take one photo for your agent","why":"Read the label","precise":false,"agent":"Scout","revoked_at":null}""")
        assertEquals(TakeBack.Status.Shared, TakeBack.check(client, base, "tok", shared.single()))
        // The answer never reached Actor (its reply was lost before it was recorded): still pending there, no card.
        reply(200, """{"id":"$id","kind":"device.camera","state":"pending","revoked_at":null}""")
        assertEquals(TakeBack.Status.NotOffered, TakeBack.check(client, base, "tok", shared.single()))

        ledger.remember(asked, ledger.epoch(), "2026-12-23T10:05:00Z")
        ledger.remember(photo.copy(id = "apr_1/../../tasks", state = "pending"), ledger.epoch(), "2026-12-23T10:06:00Z")
        ledger.remember(photo.copy(summary = "Pay 12 EUR", state = "pending", id = "apr_01J9Z8K4Q7X2M5N8P3R6T0VW3C"), ledger.epoch(), "2026-12-23T10:06:00Z")
        assertEquals("answered twice, a bad id, not a photo or location: one card", listOf(id), ledger.answered().map { it.id })
        val fromDock = photo.copy(updatedAt = "2026-12-23T09:00:00Z")
        assertEquals("one the Dock lists too counts once", 1, TakeBack.sharedFrom(listOf(fromDock), ledger.answered()).size)

        repeat(12) { n -> ledger.remember(asked.copy(id = "apr_01J9Z8K4Q7X2M5N8P3R6T0%04d".format(n)), ledger.epoch(), "2026-12-23T11:%02d:00Z".format(n)) }
        assertEquals(10, ledger.answered().size)
        assertEquals("apr_01J9Z8K4Q7X2M5N8P3R6T00011", TakeBack.sharedFrom(emptyList(), ledger.answered()).first().id)
    }

    @Test fun anAnswerBegunBeforeSignOutIsNotKeptForTheNextAccount() {
        val ledger = TakeBackLedger()
        val asked = photo.copy(bucket = "waiting", state = "pending")
        val at = ledger.epoch()
        ledger.remember(asked, at, "2026-12-23T10:00:00Z")
        ledger.clear()
        assertTrue(ledger.answered().isEmpty())
        ledger.remember(asked, at, "2026-12-23T10:01:00Z")
        assertTrue("its answer arrived after sign-out", ledger.answered().isEmpty())
    }

    @Test fun aLateCheckOrAnAnswerAfterSignOutChangesNothing() {
        val ledger = TakeBackLedger()
        val checkAt = ledger.epoch()
        val at = ledger.begin(id)!!
        ledger.finish(id, at, TakeBack.Outcome.Done(runTold = false))
        ledger.checked(id, checkAt, TakeBack.Status.Shared)
        assertEquals("a check that began first does not show it shared again", TakeBack.Status.TakenBack, ledger.status(id))

        val other = "apr_01J9Z8K4Q7X2M5N8P3R6T0VW2B"
        val before = ledger.begin(other)!!
        ledger.clear()
        ledger.finish(other, before, TakeBack.Outcome.Done(runTold = true))
        ledger.checked(other, before, TakeBack.Status.Shared)
        assertNull(ledger.status(other))
        assertNull(ledger.status(id))
    }
}
