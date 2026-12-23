package network.openvibe.link

import network.openvibe.link.data.ActionItem
import network.openvibe.link.data.PhoneStop
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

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
}
