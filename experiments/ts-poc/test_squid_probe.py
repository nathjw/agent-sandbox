"""Offline checks for the temporary gateway upgrade fragment."""

import unittest

from squid_probe import live_rules


class UpgradeRules(unittest.TestCase):
    def test_control_only(self):
        rules = live_rules([])
        self.assertIn(r"acl ts_coord dstdom_regex -i ^controlplane\.tailscale\.com$", rules)
        self.assertIn("urlpath_regex ^/ts2021$", rules)
        self.assertIn("ts_coord ts_secure ts_port ts_post ts_ctrl_path ts_ctrl_reply", rules)
        self.assertNotIn(" DERP ", rules)
        self.assertNotIn("http_access allow", rules)
        self.assertIn("http_upgrade_request_protocols OTHER deny all", rules)
        self.assertTrue(rules.endswith("http_reply_access deny ts_switch\nhttp_reply_access allow all\n"))

    def test_relay_hosts(self):
        a, b = "derp123a.tailscale.com", "derp123b.tailscale.com"
        rules = live_rules([b, a, b])
        self.assertEqual(rules, live_rules([a, b]))
        self.assertIn(r"^derp123a\.tailscale\.com$ ^derp123b\.tailscale\.com$", rules)
        self.assertIn("urlpath_regex ^/derp$", rules)
        self.assertIn("ts_relays ts_secure ts_port ts_get ts_relay_path ts_relay_reply", rules)
        self.assertNotIn("splice", rules)

    def test_reject_unreviewable_names(self):
        for host in ["", "*.tailscale.com", "derp5-all.tailscale.com", "derp5g.tailscale.com:80",
                     "192.0.2.1", "derp5g.tailscale.com.invalid", "derp5g.tailscale.com\nextra",
                     "controlplane.tailscale.com"]:
            with self.subTest(host=host), self.assertRaises(ValueError):
                live_rules([host])
