"""Cloud desk startup integration, kept separate from the browser's blind-fill code.

Only a desk name crosses the process boundary. The Node reads its assigned session from Network;
credentials stay in the Node's proxy process and never enter Chrome's arguments or the model's tools.
"""
from openvibe_computer import Computer


def is_cloud_desk(name):
    """A cloud desk assigned by Run (internal/egress IsCloudDesk): its egress goes through the Network."""
    return name.startswith("desk-s") and len(name) == 22


class LinkComputer(Computer):
    # The base's whole signature (12-13: #156 added origins to Computer._desk_browser and to the browser command's call,
    # not here, so every browser command on a desk host answered "takes from 2 to 4 positional arguments but 5 were
    # given": Computer's Go and Back on ov-node-01 did nothing). fence (plan item 22) is the browser command's check that
    # the person has not taken the desk over; without it here every browser command on a desk answered "unexpected
    # keyword argument 'fence'".
    def _desk_browser(self, desk, binary=None, env=None, origins=None, fence=None):
        browser = super()._desk_browser(desk, binary=binary, env=env, origins=origins, fence=fence)
        if self._shared() and is_cloud_desk(desk):
            if browser.sandbox and "--link-egress-desk" not in browser.sandbox:
                separator = browser.sandbox.index("--")
                browser.sandbox[separator:separator] = ["--link-egress-desk", desk]
        return browser

    def _warm_fits(self, desk):
        # A warm browser was spawned without --link-egress-desk (its sandbox's argv is fixed at exec): a cloud desk
        # given one would browse directly, without the Network's plan, caps or opt-out. It starts its own, as above.
        return not (self._shared() and is_cloud_desk(desk)) and super()._warm_fits(desk)
