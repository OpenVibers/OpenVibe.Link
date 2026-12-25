package network.openvibe.link

import android.app.Application
import java.io.File
import network.openvibe.link.data.DeviceAccess
import network.openvibe.link.data.LocationGrant
import network.openvibe.link.data.Store
import network.openvibe.link.service.ShareUploadService
import network.openvibe.link.service.StayConnectedService

class LinkApplication : Application() {
    override fun onCreate() {
        super.onCreate()
        Store.init(this)
        StayConnectedService.ensureChannel(this)
        ShareUploadService.ensureChannel(this)
        // A new process: the person's location Off still holds (or Android has carried it out), and a photo taken for a
        // screen that did not live to share it is deleted.
        LocationGrant.reconcile(this)
        DeviceAccess.discardPhotos(File(cacheDir, DEVICE_PHOTOS))
        if (Store.paired != null && Store.stayConnected) {
            try {
                StayConnectedService.start(this)
            } catch (e: Exception) {
                // Android may refuse a background start; the switch starts it the next time the app is opened.
            }
        }
    }

    companion object {
        /** Where a camera request's one photo waits between the camera app and the upload (cache, never backed up). */
        const val DEVICE_PHOTOS = "device-photos"
    }
}
