"""A harmless toolkit window for a desk's accessibility test (DESK-02): GTK 3, one button, no files, no network.

Usage: toolkit_fixture_app.py TITLE X Y WIDTH HEIGHT [password]. It stays open until the desk that runs it stops.
With password it shows a password entry instead, with the keyboard focus in it (the curtain's password_field case).
"""
import sys

import gi

gi.require_version("Gtk", "3.0")
gi.require_version("Gdk", "3.0")
from gi.repository import Gdk, GLib, Gtk  # noqa: E402


def main(title, x, y, width, height, kind="button"):
    window = Gtk.Window(title=title)
    window.set_default_size(int(width), int(height))
    window.move(int(x), int(y))
    if kind == "password":
        entry = Gtk.Entry()
        entry.set_visibility(False)   # a password entry: AT-SPI role "password text"
        window.add(entry)
    else:
        window.add(Gtk.Button(label="Press"))
    window.connect("destroy", Gtk.main_quit)
    window.show_all()
    if kind == "password":
        # No window manager hands out the focus on a bare desk: the window takes it, and the entry holds it.
        GLib.timeout_add(200, lambda: window.get_window().focus(Gdk.CURRENT_TIME) or entry.grab_focus() or True)
    Gtk.main()


if __name__ == "__main__":
    main(*sys.argv[1:7])
