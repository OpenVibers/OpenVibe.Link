package network.openvibe.link

import network.openvibe.link.data.ActionItem
import network.openvibe.link.data.PhoneStop
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

/** "Stop agents on this phone": no camera or location answer leaves the app until the person resumes. */
class PhoneStopTest {
    private val photo = ActionItem(service = "actor", id = "apr_camera1", kind = "approval",
        summary = "device.camera · Read the sign before suggesting a route")
    private val where = ActionItem(service = "actor", id = "apr_where-2", kind = "approval",
        summary = "device.location.precise · Find a nearby open pharmacy")
    private val money = ActionItem(service = "actor", id = "apr_pay", kind = "approval", summary = "Pay 12 EUR")

    @Test fun stoppedRefusesPhotoAndLocationAnswers() {
        assertEquals(PhoneStop.REFUSED, PhoneStop.refusal(true, photo, "answer"))
        assertEquals(PhoneStop.REFUSED, PhoneStop.refusal(true, where, "answer"))
        assertEquals(PhoneStop.REFUSED, PhoneStop.refusal(true, where, null))
    }

    @Test fun declineStillGoesWhileStopped() {
        assertNull(PhoneStop.refusal(true, photo, "decline"))
        assertNull(PhoneStop.refusal(true, where, "decline"))
    }

    @Test fun resumedAnswersGo() {
        assertNull(PhoneStop.refusal(false, photo, "answer"))
        assertNull(PhoneStop.refusal(false, where, "answer"))
    }

    @Test fun onlyDeviceRequestsAreStopped() {
        assertNull(PhoneStop.refusal(true, money, "answer"))
    }

    @Test fun handoverOpensActorsOwnApprovalPage() {
        assertEquals("https://openvibe.actor/me/approvals/apr_camera1", PhoneStop.browserPage(photo))
        assertEquals("https://openvibe.actor/me/approvals/apr_where-2", PhoneStop.browserPage(where))
    }

    @Test fun handoverNeverBuildsAnotherPage() {
        assertNull(PhoneStop.browserPage(money))
        assertNull(PhoneStop.browserPage(photo.copy(service = "chat")))
        assertNull(PhoneStop.browserPage(photo.copy(id = "../../evil")))
        assertNull(PhoneStop.browserPage(photo.copy(id = "apr_1?next=https://evil.test")))
        assertNull(PhoneStop.browserPage(photo.copy(id = "")))
        assertEquals("https://openvibe.actor/me/approvals/apr_camera1",
            PhoneStop.browserPage(photo.copy(href = "https://evil.test/me/approvals/apr_camera1")))
    }

    @Test fun aStopThatCannotBeSavedIsNotShownAsOn() {
        var shown = false
        assertFalse(PhoneStop.turn(true, save = { false }, show = { shown = it }))
        assertFalse("a write that failed must not make the switch say on", shown)
        assertTrue(PhoneStop.turn(true, save = { true }, show = { shown = it }))
        assertTrue(shown)
        assertFalse(PhoneStop.turn(false, save = { false }, show = { shown = it }))
        assertTrue("a resume that was not saved leaves the stop on", shown)
    }

    @Test fun theStopIsOnDiskBeforeItIsShown() {
        val steps = mutableListOf<String>()
        PhoneStop.turn(true, save = { steps += "save $it"; true }, show = { steps += "show $it" })
        assertEquals(listOf("save true", "show true"), steps)
    }

    @Test fun aStoppedPhoneDoesNotTellActorItIsOnline() {
        val device = "dev_01HZX5V8Q3K9J2M4N6P7R8S9T0"
        assertTrue(PhoneStop.sendsPresence(false, device))
        assertFalse(PhoneStop.sendsPresence(true, device))
        assertFalse(PhoneStop.sendsPresence(false, "dev_short"))
        assertFalse(PhoneStop.sendsPresence(false, ""))
    }

    @Test fun aStopTurnedOnWhileTheTokenWaitsSendsNothing() {
        var stopped = false
        var sent = false
        // The token refresh is slow, and the person turns the stop on before it returns.
        val out = PhoneStop.whileAllowed({ !stopped }, { stopped = true; "token" }) { sent = true; "sent" }
        assertNull(out)
        assertFalse("nothing leaves the phone once the stop is on", sent)
    }

    @Test fun aStopAlreadyOnDoesNotReadTheToken() {
        var read = false
        assertNull(PhoneStop.whileAllowed({ false }, { read = true; "token" }) { "sent" })
        assertFalse(read)
    }

    @Test fun withTheStopOffTheAnswerGoesWithTheToken() {
        assertEquals("sent with token", PhoneStop.whileAllowed({ true }, { "token" }) { "sent with $it" })
    }

    @Test fun everySendAsksTheStopAfterTheToken() {
        val api = File("src/main/java/network/openvibe/link/data/Api.kt").readText()
        for (name in listOf("devicePresence", "answerDevice", "uploadPhoto")) {
            val body = api.substringAfter("suspend fun $name(").substringBefore("\n    fun ").substringBefore("\n    suspend fun ")
            val guard = body.indexOf("PhoneStop.whileAllowed(")
            assertTrue("$name sends through PhoneStop.whileAllowed", guard >= 0)
            assertTrue("$name reads the token inside the guard", body.indexOf("Session.token()") > guard)
            assertTrue("$name sends inside the guard", body.indexOf("client.newCall(") > guard)
        }
    }

    @Test fun theAppUsesTheseRules() {
        val data = File("src/main/java/network/openvibe/link/data")
        val presence = File(data, "Api.kt").readText().substringAfter("suspend fun devicePresence(").substringBefore("Session.token()")
        assertTrue("the heartbeat asks the stop first", presence.contains("PhoneStop.sendsPresence(Store.agentsStopped, deviceId)"))
        val store = File(data, "Store.kt").readText().substringAfter("fun stopAgents(").substringBefore("\n\n")
        assertTrue("the switch changes only through PhoneStop.turn", store.contains("PhoneStop.turn(") && store.contains(".commit()"))
        assertFalse("the switch is not set beside the write", store.contains("agentsStopped = on"))
    }

    @Test fun theStopHoldsUnderTheOneReadingLocationTicket() {
        val screen = File("src/main/java/network/openvibe/link/ui/ApprovalsScreen.kt").readText()
        val callback = screen.substringAfter("RequestMultiplePermissions()) { grants ->").substringBefore("val askLocation")
        val stop = callback.indexOf("if (Store.agentsStopped)")
        assertTrue("the prompt's answer asks the stop", stop >= 0)
        assertTrue("the stop is asked before any reading", stop < callback.indexOf("DeviceLocation.once("))
        val refused = callback.substring(stop).substringBefore("} else if")
        assertTrue("a stopped answer says why", refused.contains("PhoneStop.REFUSED"))
        assertTrue("a stopped answer gives the reading's ticket back", refused.contains("LocationGrant.finish(ticket)"))
        for (label in listOf("Take a photo", "Share where I am once", "Share precise location once")) {
            val button = screen.substringBefore("{ Text(\"$label\") }").substringAfterLast("Button(")
            assertTrue("$label is greyed out while stopped", button.contains("enabled = canShare"))
        }
    }
}
