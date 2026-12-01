"""Check and repair Foundry's reverse proxy options through the host command."""
import json
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest


COMMAND = Path(__file__).resolve().parents[1] / 'infra/templates/foundry-proxy-options.py'
CONFIGURED = {'proxyPort': 443, 'proxySSL': True, 'sslCert': None, 'sslKey': None}


class ProxyOptionsTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.path = Path(directory.name) / 'options.json'

    def command(self, operation):
        return subprocess.run([sys.executable, str(COMMAND), operation, str(self.path)],
                              capture_output=True, text=True, timeout=10)

    def assert_repair(self, outcome):
        result = self.command('repair')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.splitlines(), [outcome])

    def test_configured_options_are_left_in_place(self):
        proxy = {'proxyPort': 443, 'proxySSL': True}
        for options in (CONFIGURED, {**CONFIGURED, 'proxyPort': 443.0},
                        proxy, {**proxy, 'sslCert': None}, {**proxy, 'sslKey': None}):
            with self.subTest(options=options):
                contents = json.dumps(options, indent=4) + '\n'
                self.path.write_text(contents)
                before = self.path.stat()
                check = self.command('check')
                self.assertEqual(check.returncode, 0, check.stderr)
                self.assert_repair('unchanged')
                self.assertEqual(self.path.stat().st_ino, before.st_ino)
                self.assertEqual(self.path.stat().st_mtime_ns, before.st_mtime_ns)
                self.assertEqual(self.path.read_text(), contents)

    def test_check_and_repair_agree_on_each_option(self):
        for options in ({**CONFIGURED, 'proxySSL': 1}, {'proxyPort': 443, 'proxySSL': 1},
                        {**CONFIGURED, 'proxyPort': '443'},
                        {**CONFIGURED, 'sslCert': 'old.pem', 'sslKey': 'old.key'}):
            with self.subTest(options=options):
                unrelated = {'nested': ['value', False]}
                contents = json.dumps({**options, 'unrelated': unrelated})
                self.path.write_text(contents)
                self.path.chmod(0o640)
                before = self.path.stat()
                check = self.command('check')
                self.assertNotEqual(check.returncode, 0)
                self.assertEqual(self.path.read_text(), contents)
                self.assertEqual(self.path.stat().st_ino, before.st_ino)
                self.assert_repair('changed')
                updated = json.loads(self.path.read_text())
                self.assertIs(updated['proxySSL'], True)  # JSON true is distinct from 1.
                self.assertEqual(updated, {**CONFIGURED, 'unrelated': unrelated})
                after = self.path.stat()
                self.assertEqual(stat.S_IMODE(after.st_mode), 0o640)
                self.assertEqual((after.st_uid, after.st_gid), (before.st_uid, before.st_gid))
                check = self.command('check')
                self.assertEqual(check.returncode, 0, check.stderr)
                self.assert_repair('unchanged')
                self.assertEqual(self.path.stat().st_ino, after.st_ino)

    def test_invalid_input_is_left_alone(self):
        for contents in (None, b'{', b'[]', b'null'):
            with self.subTest(contents=contents):
                if contents is not None:
                    self.path.write_bytes(contents)
                for operation in ('check', 'repair'):
                    result = self.command(operation)
                    self.assertNotEqual(result.returncode, 0)
                    if operation == 'repair':
                        self.assertEqual(result.stdout, '')
                    if contents is None:
                        self.assertFalse(self.path.exists())
                    else:
                        self.assertEqual(self.path.read_bytes(), contents)

    def test_repair_refuses_a_symlink(self):
        target = self.path.with_name('original.json')
        target.write_text('{}')
        self.path.symlink_to(target)
        result = self.command('repair')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, '')
        self.assertTrue(self.path.is_symlink())
        self.assertEqual(target.read_text(), '{}')
