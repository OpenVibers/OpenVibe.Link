package network.openvibe.link

import network.openvibe.link.data.DeviceAccess
import network.openvibe.link.data.DeviceAccess.Location
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.nio.file.Files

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
            DeviceAccess.notificationsLine(stay, signedIn, linkRevoked = false, appAllowed = app, channelAllowed = channel)
        assertTrue(line(stay = false).startsWith("Off."))
        assertTrue(line(signedIn = false).startsWith("Off.") && line(signedIn = false).contains("Sign in"))
        assertTrue(line(app = false).contains("Android blocks this app"))
        assertTrue(line(channel = false).contains("\"Your agents\""))
        assertTrue(line().startsWith("On while Stay connected"))
    }

    @Test fun noticesAreOffOnceThePhoneWasUnpaired() {
        // OpenVibe.Bot refused the pairing: Stay connected's tick, and the notice poll with it, has stopped.
        val unpaired = DeviceAccess.notificationsLine(stayConnected = true, signedIn = true, linkRevoked = true, appAllowed = true, channelAllowed = true)
        assertTrue(unpaired.startsWith("Off.") && unpaired.contains("pair it again"))
        var reads = 0
        val current = DeviceAccess.currentNotificationsLine(
            stayConnected = true, signedIn = true, linkRevoked = true, sdk = 34,
            appAllowed = { true }, ensureChannel = { }, channelImportance = { reads++; 3 },
        )
        assertEquals(unpaired, current)
        assertEquals("an unpaired phone reads no channel", 0, reads)
        assertTrue(DeviceAccess.notificationsLine(false, true, linkRevoked = true, appAllowed = true, channelAllowed = true)
            .contains("only while Stay connected is on"))
    }

    @Test fun theAgentsChannelIsReadAsAndroidHasIt() {
        assertTrue("no channels before Android 8", DeviceAccess.channelAllowed(25, null))
        assertTrue(DeviceAccess.channelAllowed(34, 3))
        assertFalse("blocked in Android's settings", DeviceAccess.channelAllowed(34, DeviceAccess.CHANNEL_BLOCKED))
        assertFalse("a deleted channel shows nothing", DeviceAccess.channelAllowed(34, null))
    }

    @Test fun permissionLifecycle() {
        // The person's Off outlives the app's process while Android still lists the grant.
        val kept = DeviceAccess.KeptInMemory()
        val first = DeviceAccess.LocationGate(kept)
        val ticket = first.begin(held = true)!!
        first.turnOff()
        val restarted = DeviceAccess.LocationGate(kept)
        assertTrue(restarted.turnedOff)
        assertEquals(Location.TURNED_OFF, DeviceAccess.location(coarse = true, fine = false, restarted.handedBack, restarted.turnedOff))
        assertNull("still refused after a restart", restarted.begin(held = true))
        assertFalse("a ticket from an earlier process is never consent here", restarted.allows(ticket))
        assertTrue("13+: Android is asked again to remove it", restarted.handBackOwed(34, held = true))
        assertFalse("before 13 the person finishes in Android's settings", restarted.handBackOwed(30, held = true))
        assertFalse(restarted.handBackOwed(34, held = false))
        // Once Android no longer allows it, the kept Off is cleared and the next tap asks again.
        assertNotNull(restarted.begin(held = false))
        assertFalse(kept.turnedOff)

        // A hand-back still pending is kept too, and asked for again in the next process.
        DeviceAccess.LocationGate(kept).handBack()
        val again = DeviceAccess.LocationGate(kept)
        assertEquals(Location.ENDING, DeviceAccess.location(coarse = true, fine = true, again.handedBack, again.turnedOff))
        assertTrue(again.handBackOwed(33, held = true))
        again.released()
        assertFalse(kept.handedBack)

        // A prompt answer the screen can no longer match to a request reads nothing.
        val gate = DeviceAccess.LocationGate(kept)
        val pending = gate.begin(held = true)!!
        gate.abandon()
        assertFalse(gate.allows(pending))
    }

    @Test fun aPhotoWhoseScreenWasLostIsDeleted() {
        val folder = Files.createTempDirectory("device-photos").toFile()
        try {
            File(folder, "a.jpg").writeText("photo")
            File(folder, "b.jpg").writeText("photo")
            File(folder, "keep.txt").writeText("not a photo")
            assertEquals(2, DeviceAccess.discardPhotos(folder))
            assertEquals(listOf("keep.txt"), folder.list()!!.toList())
            assertEquals(0, DeviceAccess.discardPhotos(File(folder, "missing")))
        } finally {
            folder.deleteRecursively()
        }
    }

    @Test fun sameScreenFirstEnable() {
        // Android's channels for the app: none until the app creates them, and creating one never overrides the person.
        val channels = mutableMapOf<String, Int>()
        var stay = false
        var signedIn = true
        var reads = 0
        fun line() = DeviceAccess.currentNotificationsLine(
            stayConnected = stay,
            signedIn = signedIn,
            linkRevoked = false,
            sdk = 34,
            appAllowed = { true },
            ensureChannel = { channels.putIfAbsent("your_agents", 3) },
            channelImportance = { reads++; channels["your_agents"] },
        )
        assertTrue(line().startsWith("Off."))
        assertEquals("Off reads no channel", 0, reads)

        stay = true // the first "Stay connected" on this screen
        assertTrue(line().startsWith("On while Stay connected"))

        channels["your_agents"] = DeviceAccess.CHANNEL_BLOCKED // the person blocks it in Android's settings
        assertTrue(line().contains("\"Your agents\""))
        signedIn = false
        assertTrue(line().contains("Sign in"))
    }
}
