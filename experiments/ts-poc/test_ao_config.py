import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from ao_config import generate


class TestAOConfig(unittest.TestCase):
    def test_dedicated_pair_per_daemon(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            relays = ["derp2b.tailscale.com", "derp1a.tailscale.com"]
            for name in ["local-demo", "remote-demo"]:
                instance = generate(root, name, relays)
                ports = json.loads((root / "profiles" / instance / "ports.json").read_text())
                self.assertEqual(ports["tailscaleRelays"], sorted(relays))
                self.assertEqual(ports["directAllow"], [])
                self.assertEqual(ports["hostServices"], [])
                self.assertEqual(ports["webSocketAllow"], [])
                self.assertEqual(ports["networkAllow"]["publisher"], [
                    "controlplane.tailscale.com:443", "derp1a.tailscale.com:443",
                    "derp2b.tailscale.com:443", "acme-v02.api.letsencrypt.org:443",
                ])
                harness = root / "harnesses" / instance / "harness.json"
                original = harness.read_bytes()
                cmd = json.loads(original)["serve"]
                self.assertIn("--mode ao --https --hostname " + name + " ", cmd)
                self.assertIn("--key-file /dev/shm/asb-ao/input.auth", cmd)
                self.assertIn("--state-dir /data/.asb-ao/node", cmd)
                self.assertNotIn("--backend", cmd)
                with self.assertRaises(ValueError):
                    generate(root, name, relays[:1])
                self.assertEqual(harness.read_bytes(), original)

    def test_rejects_unsafe_config_before_writing(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            relay = "derp1a.tailscale.com"
            for name, hosts in [
                ("../test", [relay]), ("a b", [relay]), ("a;id", [relay]),
                ("demo", []), ("demo", [relay, relay]), ("demo", ["*.tailscale.com"]),
                ("demo", [relay + ".example"]), ("demo", [relay + "\n"]),
            ]:
                with self.assertRaises(ValueError):
                    generate(root, name, hosts)
            self.assertEqual(list(root.iterdir()), [])
