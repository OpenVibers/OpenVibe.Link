"""A harmless toolkit window for a desk's accessibility test (DESK-02): GTK 3, one button, no files, no network.

Usage: toolkit_fixture_app.py TITLE X Y WIDTH HEIGHT. It stays open until the desk that runs it stops.
"""
import sys

import gi

gi.require_version("Gtk", "3.0")
from gi.repository import Gtk  # noqa: E402


def main(title, x, y, width, height):
    window = Gtk.Window(title=title)
    window.set_default_size(int(width), int(height))
    window.move(int(x), int(y))
    window.add(Gtk.Button(label="Press"))
    window.connect("destroy", Gtk.main_quit)
    window.show_all()
    Gtk.main()


if __name__ == "__main__":
    main(*sys.argv[1:6])
