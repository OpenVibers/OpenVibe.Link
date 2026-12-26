# Link on your phone (Android)

OpenVibe Link for Android puts your account in your pocket: **Approvals** for what your agents asked while you were
away, **Activity** (the Dock's timeline), your phone as a **device** on your account, and **Send to OpenVibe** from any
app's share sheet.

This is v0 of the phone build (plan 2026-11-07 §13.2). It has no phone automation: no AccessibilityService, no
MediaProjection, no reading the screen and no tapping for anyone. The only thing it does in the background is hold one
outbound connection, and only when you turn **Stay connected** on.

## Install

1. Download `openvibe-link-v<version>.apk` from the repository's Releases.
2. On the phone, allow installing from that source when Android asks.
3. Open **OpenVibe Link**.

The APK is signed with the project's release key. A debug APK (`app-debug.apk`) is attached to CI runs and can be
installed the same way; Android allows it beside nothing else (the package is `network.openvibe.link`).

## Pair the phone

1. On a computer signed in as you, open **https://openvibe.bot/link/phone**.
2. The page shows a code and a QR. The code works once and lasts 15 minutes.
3. In the app, type the code or tap **Scan the QR instead**.

Pairing is the Link's own: the code is redeemed on OpenVibe.Network, the phone gets a node credential, and it is bound
on OpenVibe.Bot as a device of kind **phone**. The credential never leaves the phone in the clear: it is encrypted with
a key the Android Keystore holds, and nothing on the phone is backed up.

## The four screens

- **Pair**: the code field and the scanner. A QR encodes `openvibe-link://pair?code=…&pairing=…`, which opens the app
  with the code filled in even from the phone's camera app. The app talks only to **https://openvibe.network** (a build
  constant, never a field): a QR or link that names another server is refused and says which.
- **Approvals**: Actor's pending approvals for you. Approve or decline. **Money, passwords, deletions and a send to a
  new recipient ask for a fingerprint, a face or the device credential first** (BIOMETRIC_STRONG, with the device
  credential behind it on Android 11+), and the answer is only sent after it succeeds. A **Phone notification**
  request (Actor's `device.notify`) says before you answer whether it would pop up on this phone: phone
  notifications come only while **Stay connected** is on, the phone is still paired, and Android allows the app's
  notifications and its **Your agents** channel; otherwise the notice shows in Activity only (`data/NotifyReach.kt`).
  Under **What you shared**, a photo or location you shared once from this phone has **Take it back**
  (`POST /api/v1/me/approvals/:id/revoke` on Actor, the same action as its approvals page): Actor deletes the photo or
  erases the location and tells the agent. The card then says the agent was told only when Actor confirms it
  (`run_told`); otherwise it says the deletion is done and the notice is not confirmed.
  Actor's Action Center lists a request only while it waits, so the phone keeps the last 10 it answered for as long
  as the app runs and the same account is signed in; one shared in a browser, or before the app restarted, is taken
  back on its page at openvibe.actor. A card shows only after Actor says where it stands, so an Actor without taking
  back shows no button; a failed or lost answer never says "taken back", and a second tap while one is on its way
  sends nothing.
- **Activity**: the Dock's timeline, read-only.
- **This phone**: what the phone is paired as, **Stay connected** (a foreground service with a notification you can
  always see and stop), **Stop agents on this phone**, **What agents can use**, sign-in, and **Unpair**.

**Stop agents on this phone** is off until you turn it on. While it is on, the app sends no photo and no location to
any agent: the buttons are greyed out, and the app refuses the answer itself before anything is sent. It asks
the switch again right before each send, so a stop turned on while an answer waits for the sign-in to refresh still
holds. **Decline** and **Take it back** still work, because neither shares anything. The switch is saved as soon as you flip it, so closing the app, a crash or a reboot leaves it on until
you turn it off; if the phone cannot save it, the switch stays as it was and says so. While it is on, the phone stops
telling Actor it is online, so within a minute Actor refuses a camera or location request aimed at this phone instead
of making the agent wait for it. The Stay connected notification says "Agents stopped" meanwhile. While it is on (or
while the phone is offline), each photo or location request has **Answer in a browser**, which opens the same request
on `https://openvibe.actor/me/approvals/<id>`. The app builds that address itself and never follows a link from the request.

### What agents can use

The **This phone** card says, for each, what it is for and whether Android allows it now:
- **Camera**: never held. The app has no camera permission; a photo request opens your camera app for one picture.
- **Location**: shared once, approximate (about 1 km) unless you choose precise. On Android 13 and later the app gives
  the permission back (`revokeSelfPermissionsOnKill`) as soon as Android's prompt answers, whatever it answered
  (allowed, precise refused but approximate allowed, a request the screen lost, a share that failed), so it ends when
  the app closes even if the prompt said "While using the app". Before Android 13 the app cannot, and says so after the
  prompt. While Android still allows it, **Turn off location** turns it off in the app at once (a reading under way is
  not sent, and new requests are refused until Android has removed it), then gives it back; before Android 13 it opens
  Android's settings page for the app instead. That Off and a pending hand-back are kept in the app's preferences, so
  they still hold after the app restarts while Android lists the grant (on 13+ the app asks Android again); a reading's
  consent is not kept: a prompt answer the screen can no longer match to a request reads nothing.
- **Photos**: a photo taken for a request whose screen was lost before the camera came back is deleted, never shared.
- **Notifications**: your agents' notices come only while **Stay connected** is on, you are signed in and the phone is
  still paired (once OpenVibe.Bot refuses the pairing, Stay connected stops polling), and only if Android lets both the
  app's notifications and its **Your agents** channel through; the line says which one is missing. It is read again on
  every return to the screen and whenever Stay connected, the sign-in or the link's state changes.

Approvals and Activity need your OpenVibe account as well as the pairing: tap **Sign in to OpenVibe**. That is a public
OAuth client (`link`) with PKCE S256 and no secret in the APK. The sign-in returns to
`https://openvibe.network/link/auth`, an **Android App Link** claimed for this package (Network publishes
`/.well-known/assetlinks.json` with the release certificate's SHA-256), so no other app can answer the redirect; the
chooser always shows what the app does, and its token is your own session with your non-staff role.

Until the owner's release key exists (`LINK_ANDROID_CERT_SHA256` on Network), Android verifies no app for that link and
the client gets Network's read-only Dock token instead of a session: the app still pairs, and signing in is what waits
for the key. A debug build returns on `openvibe-link://auth` and always gets the Dock token.

The tokens and the pairing are AES-GCM-sealed with a key the Android Keystore makes and never exports, nothing is
logged, and the app's data is excluded from Android backups.

### The screens

Rendered from the Composables by Paparazzi (Pixel 5, dark; every screen is also recorded in light). The pictures come
from `app/src/test/java/network/openvibe/link/ScreensSnapshotTest.kt` and the PreviewActivity's sample data:
`gradle :app:recordPaparazziDebug` writes them to `app/src/test/snapshots/images/`, and `verifyPaparazziDebug` fails
when a screen changes without a new recording.

The look (Opus, 11-07) is OpenVibe's: Vibe's tokens from openvibe-shared's native export, with Material 3's container
roles mapped to Vibe surfaces (`ui/Theme.kt`; Shared 4.140.0 does the same in the export), and a small kit in
`ui/Kit.kt`:
- a page with its title and one line;
- cards on the raised surface with a hairline;
- chips whose tone says how much a thing matters: money amber, deleting red, passwords violet, a new recipient blue;
- still status dots;
- still skeletons while the first answer loads (nothing spins);
- empty states that say what will appear.

| Pair | Approvals |
|---|---|
| ![Pair](screenshots/pair.png) | ![Approvals](screenshots/approvals.png) |

| Activity | This phone |
|---|---|
| ![Activity](screenshots/activity.png) | ![This phone](screenshots/phone.png) |

The CI's emulator job (`screenshots`) also takes the four on a real emulator, non-blocking beside the build. The app
has a debug-only `PreviewActivity` that draws one screen with the same sample data without an account:
`adb shell am start -n network.openvibe.link/.PreviewActivity --es screen approvals`.

## Send to OpenVibe

Share a file or a photo from any app and pick **Send to OpenVibe**. The sheet asks first — **Send** starts the upload,
**Cancel** sends nothing. It goes to your **Download** drive
(openvibe.download) through the drive's own upload (the same three steps the web page makes: start, parts, complete),
with progress in a notification. Nothing is re-encoded. A shared text becomes a small `.txt` named after its first
line.

## Build it

The app is in `android/`; it shares the Link's Go core through `gomobile bind`, so pairing, token refresh and
reconnects are the same code the desktop Link runs. A debug build may be pointed at another server with
`./gradlew :app:assembleDebug -Pnetwork.url=https://staging.example`; that build shows a **Debug server** banner on every
screen, and a release build always carries the official one.

```sh
# 1. Generate the design system from the pinned openvibe-shared release (never hand-edit these files).
sh android/scripts/gen-design.sh

# 2. Bind the Go core into android/app/libs/core.aar (needs an Android NDK).
ANDROID_HOME=~/Android/Sdk sh android/scripts/build-core.sh

# 3. Build and test.
gradle -p android :app:testDebugUnitTest
gradle -p android :app:assembleDebug
```

Versions are pinned: Gradle 8.11.1 (`android/gradle/wrapper/gradle-wrapper.properties` and the CI), Android Gradle
Plugin 8.7.3 and Kotlin 2.0.21 (`android/build.gradle.kts`), gomobile and the openvibe-shared release in the two
scripts. `android/design-version.txt` names the shared release; the CI refuses a stale generated theme.

CI (`.github/workflows/android.yml`) builds the core, runs the unit tests, builds the debug APK and attaches a signed
release APK on a tag when the repository has the signing key (`ANDROID_KEYSTORE_BASE64`, `ANDROID_KEYSTORE_PASSWORD`,
`ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASSWORD`). With no key it says so and skips the signed build; it never generates one.
A second, non-blocking job takes screenshots on an emulator.

## Tests

- `android/app/src/test`: the approval categories that need biometrics (`ApprovalRulesTest`), the share-intent
  parsing (`ShareIntentsTest`), the pairing links and PKCE (`PairLinksTest`), camera, location and notification
  access and how location is taken back (`DeviceAccessTest`), the phone's Stop and the hand-over to the browser
  (`PhoneStopTest`), and Take it back against a stub Actor (`TakeBackTest`, MockWebServer).
- `go test ./mobile`: pairing against a fake Network and Bot.
- The rest of the Go tests are unchanged.

## What v0 does not do

- No phone automation (plan §13.2's opt-in Accessibility Service and MediaProjection are a later, separate build).
- No Google Play, no Firebase, no third-party account.
- No iOS yet.
- Activity is read-only; answering happens in Approvals.
