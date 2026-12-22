package network.openvibe.link

import network.openvibe.link.data.DeviceAccess
import network.openvibe.link.data.DeviceAccess.Location
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class DeviceAccessTest {
    @Test fun locationStateFollowsAndroidsGrant() {
        assertEquals(Location.OFF, DeviceAccess.location(coarse = false, fine = false, ending = false))
        assertEquals(Location.OFF, DeviceAccess.location(coarse = false, fine = false, ending = true))
        assertEquals(Location.APPROXIMATE, DeviceAccess.location(coarse = true, fine = false, ending = false))
        assertEquals(Location.PRECISE, DeviceAccess.location(coarse = true, fine = true, ending = false))
        assertEquals(Location.ENDING, DeviceAccess.location(coarse = true, fine = true, ending = true))
    }

    @Test fun locationIsGivenBackAfterEveryShareWhereAndroidAllows() {
        assertTrue(DeviceAccess.givesBackAfterShare(33))
        assertTrue(DeviceAccess.givesBackAfterShare(35))
        assertFalse(DeviceAccess.givesBackAfterShare(32))
        assertEquals(DeviceAccess.Revoke.SELF, DeviceAccess.revokeRoute(33))
        assertEquals(DeviceAccess.Revoke.SETTINGS, DeviceAccess.revokeRoute(26))
    }

    @Test fun aHeldGrantAlwaysHasAWayToTurnItOff() {
        assertEquals("Turn off location", DeviceAccess.locationAction(Location.APPROXIMATE, 34))
        assertEquals("Turn off location", DeviceAccess.locationAction(Location.PRECISE, 33))
        assertEquals("Turn off in Android settings", DeviceAccess.locationAction(Location.PRECISE, 30))
        assertNull(DeviceAccess.locationAction(Location.OFF, 34))
        assertNull(DeviceAccess.locationAction(Location.ENDING, 34))
    }

    @Test fun theLinesSayPurposeCoarseDefaultAndWhenItEnds() {
        val off = DeviceAccess.locationLine(Location.OFF, stayConnected = false)
        assertTrue(off.contains("once") && off.contains("approximate unless you choose precise"))
        assertTrue(DeviceAccess.locationLine(Location.ENDING, stayConnected = true).contains("Stay connected is off"))
        assertFalse(DeviceAccess.locationLine(Location.ENDING, stayConnected = false).contains("Stay connected"))
        assertTrue(DeviceAccess.CAMERA_LINE.startsWith("Not held"))
    }

    @Test fun notificationsOnlyWhileStayConnected() {
        assertTrue(DeviceAccess.notificationsLine(stayConnected = false, allowed = true).startsWith("Off."))
        assertTrue(DeviceAccess.notificationsLine(stayConnected = true, allowed = false).contains("Android blocks"))
        assertTrue(DeviceAccess.notificationsLine(stayConnected = true, allowed = true).startsWith("On while Stay connected"))
    }
}
