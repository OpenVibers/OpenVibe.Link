"""A mount in a desk's own folder (plan card 22, DESK-02): gvfs puts a FUSE mount at $XDG_RUNTIME_DIR/gvfs as soon as
an app on the desk's bus asks for it. Stopping the desk unmounts it, or keeps it and says so, and never fails with an
OSError ("Transport endpoint is not connected", seen 2026-12-22) or deletes through it.

The fixture tests read a mount list written here; the real one mounts gvfsd-fuse on a real desk where it is installed
(OPENVIBE_EXPECT_GVFS=1 makes a missing tool a failure, not a skip)."""
import io
import os
import select
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import desk as desk_module  # noqa: E402
from openvibe_computer.desk import BrowserDesk, Desks, PrivateDesk  # noqa: E402

LINE = "41 30 0:52 / %s rw,nosuid,nodev,relatime shared:23 - fuse.gvfsd-fuse gvfsd-fuse rw,user_id=1000,group_id=1000\n"


class FakeProc:
    pid = 4242

    def __init__(self, argv):
        self.code = None
        address = next((a[len("--address="):] for a in argv if a.startswith("--address=")), "")
        self.stdout = io.StringIO(address + ",guid=" + "a" * 32 + "\n")

    def poll(self):
        return self.code


class MountFixture(unittest.TestCase):
    def setUp(self):
        fd, self.mountinfo = tempfile.mkstemp(prefix="ov-mountinfo-")
        os.close(fd)
        self.addCleanup(os.unlink, self.mountinfo)
        self.mounted, self.unmounts, self.allow = [], [], False

        def unmount(path):
            self.unmounts.append(path)
            if self.allow and path in self.mounted:
                self.mounted.remove(path)
                self.write()
                return True
            return False
        for patch in (mock.patch.object(desk_module, "MOUNTINFO", self.mountinfo, create=True),
                      mock.patch.object(desk_module, "_unmount", unmount, create=True)):
            patch.start()
            self.addCleanup(patch.stop)

    def write(self):
        with open(self.mountinfo, "w") as f:
            f.write("22 1 259:2 / / rw,relatime shared:1 - ext4 /dev/root rw\n")
            for path in self.mounted:
                f.write(LINE % path.replace("\\", "\\134").replace(" ", "\\040"))

    def mount(self, runtime, name="gvfs"):
        """A stand-in for gvfs: a folder listed as a mount, holding a file that belongs to the remote share."""
        point = os.path.join(os.path.realpath(runtime), name)
        os.makedirs(os.path.join(point, "sftp:host=share"))
        with open(os.path.join(point, "sftp:host=share", "remote.txt"), "w") as f:
            f.write("not the desk's to delete")
        os.makedirs(os.path.join(runtime, "pulse"))
        open(os.path.join(runtime, "pulse", "native"), "w").close()
        self.mounted.append(point)
        self.write()
        return point

    def private_desk(self):
        sockets = set()

        def popen(argv, **kw):
            if argv[0] == "Xvfb":
                sockets.add("/tmp/.X11-unix/X" + argv[1][1:])
            return FakeProc(argv)
        desk = PrivateDesk(which=lambda n: "/usr/bin/" + n if n in ("Xvfb", "dbus-daemon") else None, popen=popen,
                           sleep=lambda s: None, exists=sockets.__contains__, base_env={"HOME": "/fixture"})
        desk._kill = lambda proc: setattr(proc, "code", -15)
        return desk


@unittest.skipUnless(os.name == "posix", "desks run on Linux and macOS")
class DeskMountTest(MountFixture):
    def test_a_mount_that_will_not_unmount_is_kept_and_named_never_deleted_through(self):
        desk = self.private_desk()
        desks = Desks(factory=lambda: desk)
        desks.start("private")
        runtime = desks.env("private")["XDG_RUNTIME_DIR"]
        point = self.mount(runtime)
        out = desks.stop("private")   # raised OSError, or emptied the share, before
        self.assertEqual(out["stopped"], True)
        self.assertEqual(out["left"], [point], "the stop answer names what it could not remove")
        self.assertEqual(self.unmounts[0], point, "it tried to unmount first")
        self.assertTrue(os.path.isfile(os.path.join(point, "sftp:host=share", "remote.txt")),
                        "nothing is deleted through a mount")
        self.assertFalse(os.path.exists(os.path.join(runtime, "pulse")), "the rest of the desk's folder is gone")
        self.assertEqual(sorted(os.listdir(runtime)), ["gvfs"])
        self.assertEqual(desk.status()["running"], False)
        shutil.rmtree(runtime)

    def test_a_mount_that_unmounts_leaves_nothing(self):
        self.allow = True
        desk = self.private_desk()
        desk.start()
        runtime = desk.env()["XDG_RUNTIME_DIR"]
        self.mount(runtime, "gvfs inner")   # the list escapes a space as \040
        self.assertEqual(desk.stop(), {"running": False, "stopped": True})
        self.assertFalse(os.path.exists(runtime))
        self.assertEqual(self.mounted, [])

    def test_a_browser_desk_and_the_kill_switch_keep_going(self):
        if not sys.platform.startswith("linux"):
            self.skipTest("a browser desk has a runtime folder on Linux only")
        first, second = BrowserDesk(base_env={}), self.private_desk()
        desks = Desks(factory=lambda: second, browser_factory=lambda: first)
        desks.start("desk-a", kind="browser")
        desks.start("private")
        points = [self.mount(desks.env(n)["XDG_RUNTIME_DIR"]) for n in ("desk-a", "private")]
        self.assertEqual(sorted(desks.stop_all()), ["desk-a", "private"], "one kept mount does not stop the others")
        self.assertFalse(first.running() or second.running())
        for point in points:
            self.assertTrue(os.path.isfile(os.path.join(point, "sftp:host=share", "remote.txt")))
            shutil.rmtree(os.path.dirname(point))

    def test_a_mount_in_the_desk_temp_folder_is_kept_too(self):
        desk = self.private_desk()
        desks = Desks(factory=lambda: desk)
        desks.start("private")
        tmp = desks.env("private")["TMPDIR"]
        point = os.path.join(os.path.realpath(tmp), "gvfs")
        os.makedirs(os.path.join(point, "sftp:host=share", "nested"))
        self.mounted.append(point)
        self.write()
        out = desks.stop("private")
        self.assertEqual(out["left"], [point])
        self.assertTrue(os.path.isdir(os.path.join(point, "sftp:host=share", "nested")))
        shutil.rmtree(tmp)

    def test_a_symlink_out_of_the_folder_is_removed_not_followed(self):
        outside = tempfile.mkdtemp(prefix="ov-outside-")
        self.addCleanup(shutil.rmtree, outside)
        open(os.path.join(outside, "keep.txt"), "w").close()
        desk = self.private_desk()
        desk.start()
        runtime = desk.env()["XDG_RUNTIME_DIR"]
        os.symlink(outside, os.path.join(runtime, "link"))
        self.assertEqual(desk.stop(), {"running": False, "stopped": True})
        self.assertFalse(os.path.lexists(runtime))
        self.assertTrue(os.path.isfile(os.path.join(outside, "keep.txt")))


@unittest.skipUnless(os.name == "posix", "desks run on Linux and macOS")
class DeskFolderShapeTest(MountFixture):
    """What an app on the desk can make of the desk's own folders: deeper than Python's recursion limit, read-only,
    unreadable, or swapped for a link. Stop removes what is the desk's, never raises, and its answer stays small."""

    def desks(self):
        desk = self.private_desk()
        desks = Desks(factory=lambda: desk)
        desks.start("private")
        return desk, desks

    def test_a_folder_nested_past_the_recursion_limit_goes_and_the_kill_switch_keeps_going(self):
        desk, desks = self.desks()
        tmp = desks.env("private")["TMPDIR"]
        runtime = desks.env("private")["XDG_RUNTIME_DIR"]
        self.addCleanup(shutil.rmtree, tmp, True)
        limit = sys.getrecursionlimit()
        sys.setrecursionlimit(200)   # a low limit keeps the tree small (one open folder per level while it walks)
        self.addCleanup(sys.setrecursionlimit, limit)
        fd = os.open(tmp, os.O_RDONLY)
        for _ in range(300):
            os.mkdir("d", dir_fd=fd)
            inner = os.open("d", os.O_RDONLY, dir_fd=fd)
            os.close(fd)
            fd = inner
        os.close(fd)
        self.assertEqual(desks.stop_all(), ["private"])   # raised RecursionError before: the kill switch stopped there
        sys.setrecursionlimit(limit)
        self.assertFalse(os.path.lexists(tmp))
        self.assertFalse(os.path.lexists(runtime))
        self.assertFalse(desk.running())

    def test_a_read_only_folder_goes_as_before_and_the_answer_stays_small(self):
        if os.geteuid() == 0:
            self.skipTest("root can delete in a read-only folder anyway")
        desk, desks = self.desks()
        runtime = desks.env("private")["XDG_RUNTIME_DIR"]
        tmp = desks.env("private")["TMPDIR"]
        for root in (runtime, tmp):
            ro = os.path.join(root, "cache", "mod")
            os.makedirs(ro)
            for i in range(500):
                open(os.path.join(ro, "f%03d" % i), "w").close()
            os.chmod(ro, 0o500)
            os.chmod(os.path.dirname(ro), 0o500)
        # TemporaryDirectory removed a read-only folder in the runtime folder; the stop answered one path per file.
        self.assertEqual(desks.stop("private"), {"running": False, "stopped": True, "desk": "private"})
        self.assertFalse(os.path.lexists(runtime))
        self.assertFalse(os.path.lexists(tmp))

    def test_what_cannot_go_is_named_in_a_short_list(self):
        if os.geteuid() == 0:
            self.skipTest("root can read an unreadable folder")
        desk, desks = self.desks()
        tmp = desks.env("private")["TMPDIR"]
        locked = [os.path.join(os.path.realpath(tmp), "locked%03d" % i) for i in range(100)]
        for path in locked:
            os.mkdir(path, 0o000)

        def unlock():
            for path in locked:
                if os.path.isdir(path):
                    os.chmod(path, 0o700)
            shutil.rmtree(tmp, ignore_errors=True)
        self.addCleanup(unlock)
        out = desks.stop("private")
        self.assertLessEqual(len(out["left"]), 20, "a hundred paths are not all named")
        self.assertEqual(out["left"][-1], os.path.realpath(tmp), "the folder stands for the rest")
        self.assertTrue(set(out["left"][:-1]) <= set(locked))

    def test_a_link_in_the_temp_folder_place_is_removed_not_followed(self):
        outside = tempfile.mkdtemp(prefix="ov-outside-")
        self.addCleanup(shutil.rmtree, outside)
        with open(os.path.join(outside, "keep.txt"), "w") as f:
            f.write("the person's, not the desk's")
        desk, desks = self.desks()
        tmp = desks.env("private")["TMPDIR"]
        os.rmdir(tmp)
        os.symlink(outside, tmp)   # an app on the desk swapped its TMPDIR for a link
        self.addCleanup(lambda: os.path.islink(tmp) and os.unlink(tmp))
        out = desks.stop("private")
        self.assertTrue(os.path.isfile(os.path.join(outside, "keep.txt")), "nothing is deleted through the link")
        self.assertFalse(os.path.lexists(tmp), "the link itself goes")
        self.assertNotIn("left", out)


def _gvfs_tools():
    tools = ["Xvfb", "dbus-daemon", "dbus-send", "fusermount3"]
    return (sys.platform.startswith("linux") and os.path.exists("/dev/fuse") and os.path.exists("/usr/libexec/gvfsd-fuse")
            and all(shutil.which(t) for t in tools))


@unittest.skipUnless(_gvfs_tools() or os.environ.get("OPENVIBE_EXPECT_GVFS") == "1",
                     "needs Xvfb, dbus-daemon, dbus-send, fusermount3, /dev/fuse and gvfsd-fuse")
class RealGvfsMountTest(unittest.TestCase):
    """gvfsd-fuse on a real desk, outliving the desk's bus the way a daemon that left its process group does: its mount
    answers "Transport endpoint is not connected", which made the desk's stop raise OSError."""

    @staticmethod
    def mounted(point, seconds=10):
        """True once point is a mount. /proc/self/mountinfo wakes poll() at each change to the mount table since it was
        opened, so this waits without sleeping and misses none."""
        deadline = time.monotonic() + seconds
        with open("/proc/self/mountinfo", "rb") as table:
            waiter = select.poll()
            waiter.register(table, select.POLLPRI | select.POLLERR)
            while point not in desk_module._mounts_under(os.path.dirname(point)):
                left = deadline - time.monotonic()
                if left <= 0:
                    return False
                waiter.poll(left * 1000)
        return True

    def start(self):
        # No window manager: a start that waits for one to take windows gives it time to reach gvfs over the desk's bus
        # (metacity does), and the desk's own gvfsd-fuse would take the place this test's mount needs.
        desk = PrivateDesk(which=lambda name: None if name in desk_module.WINDOW_MANAGERS else shutil.which(name))
        desk.start(640, 480)
        self.addCleanup(desk.stop)
        env = desk.env()
        point = os.path.join(os.path.realpath(env["XDG_RUNTIME_DIR"]), "gvfs")
        os.mkdir(point)
        fuse = subprocess.Popen(["/usr/libexec/gvfsd-fuse", point, "-f"], env=env, start_new_session=True,
                                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(self.end, fuse, point)
        self.assertTrue(self.mounted(point), "gvfsd-fuse mounted")
        return desk, point

    @staticmethod
    def end(fuse, point):
        if fuse is not None and fuse.poll() is None:
            os.kill(fuse.pid, signal.SIGTERM)
            try:
                fuse.wait(5)
            except subprocess.TimeoutExpired:
                os.kill(fuse.pid, signal.SIGKILL)
                fuse.wait(5)
        with open("/proc/self/mountinfo") as f:   # the test's own check, not the code under test
            if any(line.split(" ")[4] == point for line in f):
                subprocess.run(["fusermount3", "-u", "-z", point], check=False)
        shutil.rmtree(os.path.dirname(point), ignore_errors=True)

    def test_stop_unmounts_gvfs(self):
        desk, point = self.start()
        self.assertEqual(desk.stop(), {"running": False, "stopped": True})
        self.assertNotIn(point, desk_module._mounts_under(os.path.dirname(point)))
        self.assertFalse(os.path.exists(os.path.dirname(point)))

    def test_stop_without_fusermount_keeps_gvfs_and_says_so(self):
        desk, point = self.start()
        with mock.patch.object(desk_module, "_unmount", lambda path: False):
            out = desk.stop()
        self.assertEqual(out, {"running": False, "stopped": True, "left": [point]})
        self.assertIn(point, desk_module._mounts_under(os.path.dirname(point)))

    def test_stop_removes_the_desks_own_gvfs(self):
        """The usual case since start waits for its window manager: an app on the desk's bus has started gvfs, and the
        desk's own gvfsd-fuse is mounted in its runtime folder when stop comes. dbus-send stands in for the app."""
        desk = PrivateDesk()
        desk.start(640, 480)
        self.addCleanup(desk.stop)
        env = desk.env()
        runtime = os.path.realpath(env["XDG_RUNTIME_DIR"])
        point = os.path.join(runtime, "gvfs")
        self.addCleanup(self.end, None, point)
        subprocess.run(["dbus-send", "--session", "--print-reply", "--dest=org.gtk.vfs.Daemon", "/org/gtk/vfs/Daemon",
                        "org.freedesktop.DBus.Peer.Ping"], env=env, check=True, timeout=10,
                       stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL)
        self.assertTrue(self.mounted(point), "the desk's own gvfsd-fuse mounted")
        self.assertEqual(desk.stop(), {"running": False, "stopped": True})
        self.assertNotIn(point, desk_module._mounts_under(runtime))
        self.assertFalse(os.path.exists(runtime))


if __name__ == "__main__":
    unittest.main()
