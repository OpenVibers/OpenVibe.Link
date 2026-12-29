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
        val off = NotifyReach.reach(stayConnected = false, unpaired = false, androidAllows = true)
        assertFalse(off.reaches)
        assertTrue(off.line, off.line.startsWith("Stay connected is off, so this will not pop up on this phone."))
        assertTrue(off.line, off.line.contains("Turn on Stay connected"))
        // Off wins over Android's answer: turning notifications on in Android alone would not bring it.
        assertEquals(off, NotifyReach.reach(stayConnected = false, unpaired = false, androidAllows = false))
    }

    @Test fun androidBlockingIsNamedWhileStayConnectedIsOn() {
        val blocked = NotifyReach.reach(stayConnected = true, unpaired = false, androidAllows = false)
        assertFalse(blocked.reaches)
        assertTrue(blocked.line, blocked.line.startsWith("Android blocks this app's notifications"))
    }

    @Test fun onSaysItPopsUpOnlyWhileStayConnectedIsOn() {
        val on = NotifyReach.reach(stayConnected = true, unpaired = false, androidAllows = true)
        assertTrue(on.reaches)
        assertTrue(on.line, on.line.contains("only while Stay connected is on"))
    }

    @Test fun anUnpairedPhoneSaysItWillNotPopUpWhileStayConnectedIsOn() {
        // Unpaired (revoked) on openvibe.bot, the Stay connected service stops its loop, so it never checks for notices.
        val unpaired = NotifyReach.reach(stayConnected = true, unpaired = true, androidAllows = true)
        assertFalse(unpaired.reaches)
        assertTrue(unpaired.line, unpaired.line.contains("will not pop up on this phone"))
        assertTrue(unpaired.line, unpaired.line.contains("Pair this phone again"))
        // Stay connected off still says to turn it on first.
        assertEquals(NotifyReach.reach(stayConnected = false, unpaired = false, androidAllows = true),
            NotifyReach.reach(stayConnected = false, unpaired = true, androidAllows = true))
    }

    @Test fun aMutedAgentsChannelCountsAsBlocked() {
        // App notifications on, but the "Your agents" channel turned off (IMPORTANCE_NONE = 0): the notice is dropped.
        assertFalse(NotifyReach.androidAllows(appEnabled = true, agentsChannelImportance = 0))
        assertFalse(NotifyReach.androidAllows(appEnabled = false, agentsChannelImportance = 3))
        assertTrue(NotifyReach.androidAllows(appEnabled = true, agentsChannelImportance = 3))
        // Not made yet: Stay connected makes it at the default importance when it starts.
        assertTrue(NotifyReach.androidAllows(appEnabled = true, agentsChannelImportance = null))
        val muted = NotifyReach.reach(stayConnected = true, unpaired = false,
            androidAllows = NotifyReach.androidAllows(appEnabled = true, agentsChannelImportance = 0))
        assertFalse(muted.reaches)
        assertTrue(muted.line, muted.line.contains("Your agents"))
    }
}

