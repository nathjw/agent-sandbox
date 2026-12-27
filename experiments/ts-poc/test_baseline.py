"""No VM access. Verify that ambiguous proxy evidence fails the run."""

import unittest

from baseline import check_events, check_profile, check_proxy


class Profile(unittest.TestCase):
    def test_only_expected_grants(self):
        relay = "derp123a.tailscale.com"
        closed = {"hostServices": [], "networkAllow": {}, "directAllow": [], "webSocketAllow": []}
        live = dict(closed, networkAllow={"coordination": ["controlplane.tailscale.com:443"],
                                          "relay": [relay + ":443"]})
        check_profile(closed, None)
        check_profile(live, [relay])
        backend = dict(live, directAllow=[{"ip": "192.0.2.1", "ports": [18189]}])
        check_profile(backend, [relay], "192.0.2.1")
        managed = dict(backend, networkAllow=dict(backend["networkAllow"],
                                                 certificate=["acme-v02.api.letsencrypt.org:443"]))
        check_profile(managed, [relay], "192.0.2.1", True)
        with self.assertRaises(RuntimeError):
            check_profile(managed, [relay], "192.0.2.1")
        with self.assertRaises(RuntimeError):
            check_profile(backend, [relay], "192.0.2.1", True)
        with self.assertRaises(RuntimeError):
            check_profile(closed, None, managed_https=True)
        managed["networkAllow"]["certificate"].append("extra.invalid:443")
        with self.assertRaises(RuntimeError):
            check_profile(managed, [relay], "192.0.2.1", True)
        with self.assertRaises(RuntimeError):
            check_profile(backend, [relay], "192.0.2.2")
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

    def test_only_three_expected_backend_connections(self):
        allowed = "2026-01-01T00:00:00 tcp 18189 source marker"
        check_events([], False)
        check_events([allowed] * 3, True)
        for events in [[], [allowed] * 2, [allowed] * 4,
                       [allowed, allowed, allowed.replace("tcp", "udp")],
                       [allowed, allowed, allowed.replace("18189", "18190")]]:
            with self.assertRaises(RuntimeError):
                check_events(events, True)
        with self.assertRaises(RuntimeError):
            check_events([allowed], False)

    def test_incomplete_or_permitted(self):
        for broken in (self.log.split("\n", 1)[1], self.log + "\n" + self.log,
                       self.log.replace("TCP_DENIED/200", "TCP_TUNNEL/200", 1),
                       self.log.replace(self.source + " ", "192.0.2.2 ", 1)):
            with self.assertRaises(RuntimeError):
                check_proxy(broken, self.source, self.addresses)
