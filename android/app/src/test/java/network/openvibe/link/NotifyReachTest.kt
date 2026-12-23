package network.openvibe.link

import network.openvibe.link.data.NotifyReach
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class NotifyReachTest {
    @Test fun findsActorsNotifyApprovalWithOrWithoutItsThread() {
        assertTrue(NotifyReach.isRequest("actor", "approval", "notifying your phone"))
        assertTrue(NotifyReach.isRequest("actor", "approval", "notifying your phone · Weekly report"))
    }

    @Test fun nothingElseIsANotifyApproval() {
        // The notice itself (after a yes), another service, another kind, another device request, or the words later on.
        assertFalse(NotifyReach.isRequest("actor", "agent_task", "notify · The report is ready"))
        assertFalse(NotifyReach.isRequest("actor", "agent_task", "notifying your phone · Weekly report"))
        assertFalse(NotifyReach.isRequest("chat", "approval", "notifying your phone"))
        assertFalse(NotifyReach.isRequest("actor", "approval", "device.camera · Read the label"))
        assertFalse(NotifyReach.isRequest("actor", "approval", "taking one photo yourself · notifying your phone"))
        assertFalse(NotifyReach.isRequest("actor", "approval", "notifying your phones"))
        assertFalse(NotifyReach.isRequest("actor", "approval", null))
    }

    @Test fun stayConnectedOffSaysItWillNotPopUp() {
        val off = NotifyReach.reach(stayConnected = false, androidAllows = true)
        assertFalse(off.reaches)
        assertTrue(off.line, off.line.startsWith("Stay connected is off, so this will not pop up on this phone."))
        assertTrue(off.line, off.line.contains("Turn on Stay connected"))
        // Off wins over Android's answer: turning notifications on in Android alone would not bring it.
        assertEquals(off, NotifyReach.reach(stayConnected = false, androidAllows = false))
    }

    @Test fun androidBlockingIsNamedWhileStayConnectedIsOn() {
        val blocked = NotifyReach.reach(stayConnected = true, androidAllows = false)
        assertFalse(blocked.reaches)
        assertTrue(blocked.line, blocked.line.startsWith("Android blocks this app's notifications"))
    }

    @Test fun onSaysItPopsUpOnlyWhileStayConnectedIsOn() {
        val on = NotifyReach.reach(stayConnected = true, androidAllows = true)
        assertTrue(on.reaches)
        assertTrue(on.line, on.line.contains("only while Stay connected is on"))
    }
}
