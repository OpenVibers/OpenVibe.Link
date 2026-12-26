package network.openvibe.link.ui

import android.Manifest
import android.content.ActivityNotFoundException
import android.content.Intent
import android.net.Uri
import android.content.pm.PackageManager
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.DeleteOutline
import androidx.compose.material.icons.outlined.Fingerprint
import androidx.compose.material.icons.outlined.Key
import androidx.compose.material.icons.outlined.LocationOn
import androidx.compose.material.icons.outlined.NotificationsActive
import androidx.compose.material.icons.outlined.NotificationsOff
import androidx.compose.material.icons.outlined.Payments
import androidx.compose.material.icons.outlined.PersonAddAlt
import androidx.compose.material.icons.outlined.PhotoCamera
import androidx.compose.material.icons.outlined.TaskAlt
import androidx.compose.material.icons.outlined.Tune
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.fragment.app.FragmentActivity
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import kotlinx.coroutines.launch
import org.json.JSONObject
import java.io.File
import java.util.UUID
import network.openvibe.link.LinkApplication
import network.openvibe.link.approval.ApprovalCategory
import network.openvibe.link.approval.ApprovalRules
import network.openvibe.link.approval.Biometrics
import network.openvibe.link.data.ActionItem
import network.openvibe.link.data.Api
import network.openvibe.link.data.ApiException
import network.openvibe.link.data.DeviceAccess
import network.openvibe.link.data.DeviceLocation
import network.openvibe.link.data.LinkController
import network.openvibe.link.data.LocationGrant
import network.openvibe.link.data.NotifyReach
import network.openvibe.link.data.PhoneStop
import network.openvibe.link.data.Store
import network.openvibe.link.data.TakeBack
import network.openvibe.link.service.StayConnectedService

/** Each category's tone and icon: money amber, deleting red, passwords violet, a new recipient blue. */
private fun ApprovalCategory.tone(): Tone = when (this) {
    ApprovalCategory.MONEY -> Tone.Warn
    ApprovalCategory.DELETE -> Tone.Bad
    ApprovalCategory.PASSWORD -> Tone.Secret
    ApprovalCategory.NEW_RECIPIENT -> Tone.Info
    ApprovalCategory.OTHER -> Tone.Neutral
}

private fun ApprovalCategory.icon(): ImageVector = when (this) {
    ApprovalCategory.MONEY -> Icons.Outlined.Payments
    ApprovalCategory.DELETE -> Icons.Outlined.DeleteOutline
    ApprovalCategory.PASSWORD -> Icons.Outlined.Key
    ApprovalCategory.NEW_RECIPIENT -> Icons.Outlined.PersonAddAlt
    ApprovalCategory.OTHER -> Icons.Outlined.Tune
}

/**
 * Actor's pending approvals for the person. Approve or decline; money, passwords, deletions and a send to a new
 * recipient ask for a fingerprint, a face or the device credential first, and only then send the answer. Each card
 * leads with what it is about (a tinted chip), then the agent's sentence, then who asked and when, then the answer.
 */
@Composable
fun ApprovalsScreen(preview: List<ActionItem>? = null) {
    val context = LocalContext.current
    val activity = context as? FragmentActivity
    val scope = rememberCoroutineScope()
    var working by remember { mutableStateOf<String?>(null) }
    var capture by remember { mutableStateOf<Pair<ActionItem, File>?>(null) }
    var locationRequest by remember { mutableStateOf<Triple<ActionItem, Boolean, Long>?>(null) }

    val camera = rememberLauncherForActivityResult(ActivityResultContracts.TakePicture()) { saved ->
        val pending = capture
        capture = null
        // The camera came back to a screen that lost its request (recreated while the camera app was open): the photo
        // is never shared, so it does not stay on the phone either.
        if (pending == null) DeviceAccess.discardPhotos(File(context.cacheDir, LinkApplication.DEVICE_PHOTOS))
        if (pending != null) {
            val (item, file) = pending
            if (saved) {
                working = item.id
                val at = ActionsRepo.shares.epoch()
                scope.launch {
                    try {
                        val uri = FileProvider.getUriForFile(context, "${context.packageName}.devicephotos", file)
                        val mediaId = Api.uploadPhoto(item, context, uri)
                        ActionsRepo.answering(item, at)
                        Api.answerDevice(item, Api.photoAnswer(mediaId))
                        ActionsRepo.refresh()
                        Messages.show("Your photo was shared once.")
                    } catch (e: Exception) {
                        Messages.show(e.message ?: "The photo was not shared.")
                    } finally {
                        file.delete()
                        working = null
                    }
                }
            } else file.delete()
        }
    }
    val locationPermission = rememberLauncherForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) { grants ->
        // Every answer to Android's prompt hands the grant back first: allowed, partly allowed, or arriving after the
        // screen lost its pending request. The reading below still works; Android removes it when the app closes.
        val stillAllowed = LocationGrant.afterPrompt(context)
        val pending = locationRequest
        locationRequest = null
        if (pending == null) {
            // The screen no longer knows which request this answered: nothing is read, and the ticket that was out is void.
            LocationGrant.abandon()
            Messages.show(stillAllowed)
            return@rememberLauncherForActivityResult
        }
        val (item, precise, ticket) = pending
        val coarse = grants[Manifest.permission.ACCESS_COARSE_LOCATION] == true ||
            ContextCompat.checkSelfPermission(context, Manifest.permission.ACCESS_COARSE_LOCATION) == PackageManager.PERMISSION_GRANTED
        val fine = grants[Manifest.permission.ACCESS_FINE_LOCATION] == true ||
            ContextCompat.checkSelfPermission(context, Manifest.permission.ACCESS_FINE_LOCATION) == PackageManager.PERMISSION_GRANTED
        if (Store.agentsStopped) {
            // Stopped while Android's prompt was out: nothing is read, and the ticket goes back like any other refusal.
            LocationGrant.finish(ticket)
            Messages.show(listOfNotNull(PhoneStop.REFUSED, stillAllowed).joinToString(" "))
        } else if (!coarse || (precise && !fine)) {
            LocationGrant.finish(ticket)
            Messages.show(listOfNotNull(
                if (precise) "Precise location was not allowed. You can choose approximate sharing." else "Location was not allowed.",
                stillAllowed,
            ).joinToString(" "))
        } else {
            working = item.id
            val at = ActionsRepo.shares.epoch()
            scope.launch {
                try {
                    val point = DeviceLocation.once(context, precise, ticket)
                    if (!LocationGrant.allows(ticket)) throw ApiException(DeviceLocation.TURNED_OFF)
                    ActionsRepo.answering(item, at)
                    Api.answerDevice(item, Api.locationAnswer(point, precise))
                    ActionsRepo.refresh()
                    Messages.show(listOfNotNull("Your location was shared once.", stillAllowed).joinToString(" "))
                } catch (e: Exception) {
                    Messages.show(e.message ?: "The location was not shared.")
                } finally {
                    LocationGrant.finish(ticket)
                    working = null
                }
            }
        }
    }
    // The person's tap on "Share … once": refused while their "Turn off location" waits for Android to finish.
    val askLocation: (ActionItem, Boolean) -> Unit = { item, precise ->
        val ticket = LocationGrant.begin(context)
        if (ticket == null) {
            Messages.show(DeviceAccess.refusedWhileOff(Build.VERSION.SDK_INT))
        } else {
            locationRequest = Triple(item, precise, ticket)
            locationPermission.launch(
                if (precise) arrayOf(Manifest.permission.ACCESS_COARSE_LOCATION, Manifest.permission.ACCESS_FINE_LOCATION)
                else arrayOf(Manifest.permission.ACCESS_COARSE_LOCATION),
            )
        }
    }

    // Leaving the screen with Android's prompt still out abandons that request: its answer reads nothing.
    DisposableEffect(Unit) {
        onDispose { locationRequest?.let { LocationGrant.finish(it.third) } }
    }

    LaunchedEffect(Store.signedIn) {
        if (preview == null && Store.signedIn) ActionsRepo.refresh()
    }

    if (preview == null && !Store.signedIn) {
        SignInCard("Approvals")
        return
    }

    val waiting = preview?.filter { it.isPending } ?: ActionsRepo.approvals
    val firstLoad = preview == null && ActionsRepo.loading && ActionsRepo.doc == null

    LinkPage(
        title = "Approvals",
        lead = when {
            firstLoad -> "Asking your agents what is waiting…"
            waiting.isEmpty() -> null
            waiting.size == 1 -> "One thing is waiting for your answer."
            else -> "${waiting.size} things are waiting for your answer."
        },
    ) {
        ActionsRepo.error?.let { err ->
            item { Text(err, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall) }
        }
        if (firstLoad) {
            skeletonCards(3)
            return@LinkPage
        }
        if (waiting.isEmpty()) {
            item {
                EmptyState(
                    Icons.Outlined.TaskAlt,
                    "Nothing is waiting for you",
                    "When an agent wants to pay, delete, sign in or write to someone new, it asks here first.",
                )
            }
        }

        items(waiting, key = { it.service + it.id }) { item ->
            val category = ApprovalRules.classify(item.category, item.kind, item.title, item.summary)
            val deviceKind = item.deviceKind
            val decide: (Boolean) -> Unit = { approve ->
                val send = {
                    working = item.id
                    scope.launch {
                        try {
                            ActionsRepo.decide(item, approve)
                        } catch (e: Exception) {
                            Messages.show(e.message ?: "The answer was not sent.")
                        } finally {
                            working = null
                        }
                    }
                    Unit
                }
                if (category.needsBiometrics && activity != null) {
                    Biometrics.confirm(
                        activity,
                        "${if (approve) category.label else "Declining"} · ${item.title}",
                        onSuccess = { send() },
                        onError = { Messages.show(it) },
                    )
                } else {
                    send()
                }
            }
            LinkCard(accent = if (category.needsBiometrics) toneColor(category.tone()) else null) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    ToneChip(if (deviceKind == "camera") "Photo request" else if (deviceKind == "location") "Location request"
                        else if (item.isNotifyRequest) "Phone notification" else category.label,
                        if (deviceKind != null || item.isNotifyRequest) Tone.Info else category.tone(),
                        if (item.isNotifyRequest) Icons.Outlined.NotificationsActive else category.icon())
                    if (category.needsBiometrics) {
                        Icon(Icons.Outlined.Fingerprint, contentDescription = "Asks for your fingerprint or face", tint = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.size(18.dp))
                    }
                }
                Text(item.title, style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold, color = MaterialTheme.colorScheme.onSurface)
                (if (deviceKind != null) item.deviceWhy else item.summary)?.takeIf { it.isNotBlank() && it != item.title }?.let {
                    Text(it, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                val who = listOfNotNull(item.agent, item.createdAt?.let { shortTime(it) }).joinToString(" · ")
                if (who.isNotEmpty()) {
                    Text(who, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                if (item.isNotifyRequest) {
                    // Read on every draw: Store.stayConnected is state, so flipping the switch changes the line at once.
                    // LinkController.state is state too: an unpaired phone's Stay connected loop has stopped polling.
                    val reach = NotifyReach.reach(Store.stayConnected,
                        unpaired = preview == null && LinkController.state == "revoked",
                        androidAllows = preview != null || NotificationManagerCompat.from(context).let {
                            NotifyReach.androidAllows(it.areNotificationsEnabled(),
                                it.getNotificationChannel(StayConnectedService.AGENTS_CHANNEL)?.importance)
                        })
                    Row(verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Icon(if (reach.reaches) Icons.Outlined.NotificationsActive else Icons.Outlined.NotificationsOff,
                            contentDescription = null, tint = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.size(18.dp))
                        Text(reach.line, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
                val offline = deviceKind != null && preview == null && !LinkController.connected
                if (deviceKind != null && Store.agentsStopped) {
                    Text(PhoneStop.REFUSED, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                } else if (offline) {
                    Text("This phone is offline. Connect it before answering, or answer in a browser.",
                        style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                }
                val canShare = working == null && !Store.agentsStopped && (preview != null || LinkController.connected)
                if (deviceKind == "camera") {
                    Button(enabled = canShare,
                        onClick = {
                            val folder = File(context.cacheDir, LinkApplication.DEVICE_PHOTOS).apply { mkdirs() }
                            val file = File(folder, "${UUID.randomUUID()}.jpg")
                            val uri = FileProvider.getUriForFile(context, "${context.packageName}.devicephotos", file)
                            capture = item to file
                            camera.launch(uri)
                        }, modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp)) { Text("Take a photo") }
                } else if (deviceKind == "location") {
                    Text("Shared once, about 1 km wide unless you choose precise.",
                        style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    Button(enabled = canShare,
                        onClick = { askLocation(item, false) }, modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp)) { Text("Share where I am once") }
                    if (item.preciseRequested) {
                        OutlinedButton(enabled = canShare,
                            onClick = { askLocation(item, true) }, modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp)) { Text("Share precise location once") }
                    }
                }
                val page = PhoneStop.browserPage(item)
                if (page != null && (Store.agentsStopped || offline)) {
                    OutlinedButton(onClick = {
                        try {
                            context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(page)))
                        } catch (_: ActivityNotFoundException) {
                            Messages.show("No browser answered. Install one and try again.")
                        }
                    }, modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp)) { Text("Answer in a browser") }
                }
                if (deviceKind != null) {
                    OutlinedButton(enabled = working == null, onClick = {
                        working = item.id
                        scope.launch {
                            try {
                                Api.answerDevice(item, JSONObject().put("decision", "decline"))
                                ActionsRepo.refresh()
                            } catch (e: Exception) { Messages.show(e.message ?: "The answer was not sent.") }
                            finally { working = null }
                        }
                    }, modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp)) { Text("Decline") }
                } else Row(Modifier.fillMaxWidth().padding(top = 6.dp), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                    Button(
                        enabled = working == null,
                        onClick = { decide(true) },
                        modifier = Modifier.weight(1f).heightIn(min = 48.dp),
                    ) { Text(if (working == item.id) "Sending…" else "Approve", fontWeight = FontWeight.Bold) }
                    OutlinedButton(
                        enabled = working == null,
                        onClick = { decide(false) },
                        modifier = Modifier.weight(1f).heightIn(min = 48.dp),
                    ) { Text("Decline") }
                }
            }
        }

        // What was shared once and can still be taken back (plan item 166). A card shows only after Actor said
        // where it stands, so an Actor that cannot take things back shows no button that would fail.
        val shared = preview?.filter { TakeBack.offered(it) }
            ?: ActionsRepo.shared.filter { ActionsRepo.shares.status(it.id).let { s -> s != null && s != TakeBack.Status.NotOffered } }
        if (shared.isNotEmpty()) {
            item {
                Text("What you shared", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.Bold,
                    color = MaterialTheme.colorScheme.onBackground, modifier = Modifier.padding(top = 12.dp))
            }
        }
        items(shared, key = { "shared:" + it.service + it.id }) { item ->
            val status = if (preview != null) TakeBack.Status.Shared else ActionsRepo.shares.status(item.id)
            val photo = item.deviceKind == "camera"
            LinkCard {
                ToneChip(if (photo) "Shared photo" else "Shared location",
                    if (status == TakeBack.Status.TakenBack) Tone.Neutral else Tone.Info,
                    if (photo) Icons.Outlined.PhotoCamera else Icons.Outlined.LocationOn)
                Text(item.title, style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold, color = MaterialTheme.colorScheme.onSurface)
                item.deviceWhy?.takeIf { it.isNotBlank() }?.let {
                    Text(it, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                val who = listOfNotNull(item.agent, (item.updatedAt ?: item.createdAt)?.let { shortTime(it) }).joinToString(" · ")
                if (who.isNotEmpty()) {
                    Text(who, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                if (status == TakeBack.Status.TakenBack) {
                    Text("You took this back. It is removed, and your agent is told not to use it.",
                        style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                } else {
                    if (status == TakeBack.Status.Unknown) {
                        Text("Could not check if it is still shared. You can still take it back.",
                            style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    OutlinedButton(enabled = working == null, onClick = onClick@{
                        if (preview != null) return@onClick
                        working = item.id
                        scope.launch {
                            try {
                                when (val out = ActionsRepo.takeBack(item)) {
                                    is TakeBack.Outcome.Done -> Messages.show(if (out.runTold) "Taken back. Your agent was told." else "Taken back.")
                                    is TakeBack.Outcome.Failed -> Messages.show(out.message)
                                    null -> Unit
                                }
                                ActionsRepo.refresh()
                            } finally { working = null }
                        }
                    }, colors = ButtonDefaults.outlinedButtonColors(contentColor = MaterialTheme.colorScheme.error),
                        modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp)) {
                        Text(if (working == item.id) "Taking it back…" else "Take it back")
                    }
                }
            }
        }
    }
}

/** "2026-11-07T15:00:00.000Z" → "7 Nov 15:00". A value the formatter cannot read is shown as it came. */
fun shortTime(iso: String): String = try {
    val instant = java.time.Instant.parse(iso)
    val local = instant.atZone(java.time.ZoneId.systemDefault())
    java.time.format.DateTimeFormatter.ofPattern("d MMM HH:mm").format(local)
} catch (e: Exception) {
    iso.take(16).replace('T', ' ')
}
