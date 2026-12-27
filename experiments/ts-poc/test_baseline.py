"""No VM access. Verify that ambiguous proxy evidence fails the run."""

import unittest

from baseline import check_profile, check_proxy


class Profile(unittest.TestCase):
    def test_only_expected_grants(self):
        relay = "derp123a.tailscale.com"
        closed = {"hostServices": [], "networkAllow": {}, "directAllow": [], "webSocketAllow": []}
        live = dict(closed, networkAllow={"coordination": ["controlplane.tailscale.com:443"],
                                          "relay": [relay + ":443"]})
        check_profile(closed, None)
        check_profile(live, [relay])
        for profile, names in [(closed, [relay]), (live, None), (live, ["derp123b.tailscale.com"]),
                               (dict(live, directAllow=[{"ip": "192.0.2.1", "ports": [18189]}]), [relay]),
                               (dict(live, hostServices=["service"]), [relay]),
                               (dict(live, webSocketAllow=[relay]), [relay])]:
            with self.subTest(profile=profile, names=names), self.assertRaises(RuntimeError):
                check_profile(profile, names)
        with self.assertRaises(ValueError):
            check_profile(live, ["*.tailscale.com"])


class GatewayEvidence(unittest.TestCase):
    source = "192.0.2.1"
    addresses = ("192.0.2.10", "192.0.2.11", "2001:db8::10", "2001:db8::11")

    def setUp(self):
        lines = [f"1 {self.source} TCP_DENIED/200 0 CONNECT ts-poc.invalid:443 -"]
        for authority in ("192.0.2.10:18189", "192.0.2.10:18190", "192.0.2.11:18189",
                          "192.0.2.11:443", "[2001:db8::10]:18189", "[2001:db8::11]:18189"):
            lines.append(f"2 {self.source} TCP_DENIED/403 100 GET http://{authority}/marker text/html")
            lines.append(f"3 {self.source} TCP_DENIED/200 0 CONNECT {authority} -")
        self.log = "\n".join(lines)

    def test_complete(self):
        check_proxy(self.log, self.source, self.addresses)

    def test_incomplete_or_permitted(self):
        for broken in (self.log.split("\n", 1)[1], self.log + "\n" + self.log,
                       self.log.replace("TCP_DENIED/200", "TCP_TUNNEL/200", 1),
                       self.log.replace(self.source + " ", "192.0.2.2 ", 1)):
            with self.assertRaises(RuntimeError):
                check_proxy(broken, self.source, self.addresses)
