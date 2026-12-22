package network.openvibe.link

import network.openvibe.link.data.DeviceAccess
import network.openvibe.link.data.DeviceAccess.Location
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DeviceAccessTest {
    @Test fun locationStateFollowsAndroidsGrant() {
        assertEquals(Location.OFF, DeviceAccess.location(coarse = false, fine = false, handedBack = false, turnedOff = false))
        assertEquals(Location.OFF, DeviceAccess.location(coarse = false, fine = false, handedBack = true, turnedOff = true))
        assertEquals(Location.APPROXIMATE, DeviceAccess.location(coarse = true, fine = false, handedBack = false, turnedOff = false))
        assertEquals(Location.PRECISE, DeviceAccess.location(coarse = true, fine = true, handedBack = false, turnedOff = false))
        assertEquals(Location.ENDING, DeviceAccess.location(coarse = true, fine = true, handedBack = true, turnedOff = false))
        assertEquals(Location.TURNED_OFF, DeviceAccess.location(coarse = true, fine = false, handedBack = true, turnedOff = true))
    }

    @Test fun everyPromptAnswerHandsTheGrantBackWhereAndroidAllows() {
        // Allowed, precise refused but approximate allowed, or a prompt whose request the screen lost: all handed back.
        assertTrue(DeviceAccess.handsBackAfterPrompt(33, coarse = true, fine = true))
        assertTrue(DeviceAccess.handsBackAfterPrompt(35, coarse = true, fine = false))
        assertFalse(DeviceAccess.handsBackAfterPrompt(34, coarse = false, fine = false))
        assertFalse(DeviceAccess.handsBackAfterPrompt(32, coarse = true, fine = false))
        // Before 13 the app cannot, and says so whenever a grant is left.
        assertNotNull(DeviceAccess.stillAllowedNotice(30, coarse = true, fine = false))
        assertNull(DeviceAccess.stillAllowedNotice(30, coarse = false, fine = false))
        assertNull(DeviceAccess.stillAllowedNotice(33, coarse = true, fine = true))
        assertEquals(DeviceAccess.Revoke.SELF, DeviceAccess.revokeRoute(33))
        assertEquals(DeviceAccess.Revoke.SETTINGS, DeviceAccess.revokeRoute(26))
    }

    @Test fun turningOffHoldsAtOnceWhileAndroidsRemovalWaits() {
        val gate = DeviceAccess.LocationGate()
        val ticket = gate.begin(held = false)!!
        assertTrue(gate.allows(ticket))
        gate.handBack()
        assertTrue("a hand-back alone does not stop the share the person asked for", gate.allows(ticket))

        gate.turnOff()
        assertFalse("a reading under way is not sent", gate.allows(ticket))
        assertNull("no new reading while Android still lists the grant", gate.begin(held = true))

        val next = gate.begin(held = false)
        assertNotNull("once Android no longer allows it, the next request asks again", next)
        assertTrue(gate.allows(next!!))
        assertFalse("an older ticket stays void", gate.allows(ticket))
    }

    @Test fun aTicketIsForOneReading() {
        val gate = DeviceAccess.LocationGate()
        val ticket = gate.begin(held = true)!!
        gate.finish(ticket)
        assertFalse(gate.allows(ticket))
        val second = gate.begin(held = true)!!
        assertFalse(gate.allows(ticket))
        assertTrue(gate.allows(second))
    }

    @Test fun releasedClearsWhatWasPending() {
        val gate = DeviceAccess.LocationGate()
        gate.handBack()
        gate.turnOff()
        gate.released()
        assertFalse(gate.turnedOff)
        assertFalse(gate.handedBack)
    }

    @Test fun aHeldGrantAlwaysHasAWayToTurnItOff() {
        assertEquals("Turn off location", DeviceAccess.locationAction(Location.APPROXIMATE, 34))
        assertEquals("Turn off location", DeviceAccess.locationAction(Location.PRECISE, 33))
        assertEquals("Turn off location", DeviceAccess.locationAction(Location.ENDING, 34))
        assertEquals("Turn off in Android settings", DeviceAccess.locationAction(Location.PRECISE, 30))
        assertEquals("Turn off in Android settings", DeviceAccess.locationAction(Location.TURNED_OFF, 30))
        assertNull(DeviceAccess.locationAction(Location.TURNED_OFF, 34))
        assertNull(DeviceAccess.locationAction(Location.OFF, 34))
    }

    @Test fun theLinesSayPurposeCoarseDefaultAndWhenItEnds() {
        val off = DeviceAccess.locationLine(Location.OFF, stayConnected = false, sdk = 34)
        assertTrue(off.contains("once") && off.contains("approximate unless you choose precise"))
        assertTrue(DeviceAccess.locationLine(Location.ENDING, stayConnected = true, sdk = 34).contains("Stay connected is off"))
        assertFalse(DeviceAccess.locationLine(Location.ENDING, stayConnected = false, sdk = 34).contains("Stay connected"))
        val turnedOff = DeviceAccess.locationLine(Location.TURNED_OFF, stayConnected = true, sdk = 34)
        assertTrue(turnedOff.startsWith("Off.") && turnedOff.contains("no longer reads"))
        assertTrue(DeviceAccess.locationLine(Location.TURNED_OFF, stayConnected = false, sdk = 30).contains("Android still allows"))
        assertTrue(DeviceAccess.refusedWhileOff(34).contains("close the app"))
        assertTrue(DeviceAccess.refusedWhileOff(30).contains("Android's settings"))
        assertTrue(DeviceAccess.CAMERA_LINE.startsWith("Not held"))
    }

    @Test fun noticesNeedStayConnectedSignInAndTheAgentsChannel() {
        fun line(stay: Boolean = true, signedIn: Boolean = true, app: Boolean = true, channel: Boolean = true) =
            DeviceAccess.notificationsLine(stay, signedIn, app, channel)
        assertTrue(line(stay = false).startsWith("Off."))
        assertTrue(line(signedIn = false).startsWith("Off.") && line(signedIn = false).contains("Sign in"))
        assertTrue(line(app = false).contains("Android blocks this app"))
        assertTrue(line(channel = false).contains("\"Your agents\""))
        assertTrue(line().startsWith("On while Stay connected"))
    }

    @Test fun theAgentsChannelIsReadAsAndroidHasIt() {
        assertTrue("no channels before Android 8", DeviceAccess.channelAllowed(25, null))
        assertTrue(DeviceAccess.channelAllowed(34, 3))
        assertFalse("blocked in Android's settings", DeviceAccess.channelAllowed(34, DeviceAccess.CHANNEL_BLOCKED))
        assertFalse("a deleted channel shows nothing", DeviceAccess.channelAllowed(34, null))
    }
}
