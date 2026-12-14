from contextlib import redirect_stderr, redirect_stdout
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from infra.templates.foundry_diagnose import validate_report


PROGRAM = Path(__file__).resolve().parents[1] / 'infra/templates/foundry_diagnose.py'
FILES = {
    'unit_sha256': '/etc/systemd/system/foundry.service',
    'renew_override_sha256': '/etc/systemd/system/certbot-renew.timer.d/override.conf',
    'proxy_setup_sha256': '/usr/local/sbin/foundry-proxy-setup',
    'proxy_options_sha256': '/usr/local/sbin/foundry-proxy-options',
    'cert_deploy_sha256': '/usr/local/sbin/foundry-cert-deploy',
}
HOOK = '/etc/letsencrypt/renewal-hooks/deploy/foundry.sh'
BACKUPS = '/foundry/foundrydata/Backups'
PRIVATE = 'private-world player 192.0.2.15 session.zip'
REPORT = """foundry_state=active
foundry_restarts=3
foundry_started_utc=2026-12-14T10:02:00Z
nginx_state=active
nginx_restarts=0
nginx_started_utc=2026-12-14T10:01:00Z
renew_persistent=yes
renew_last_utc=2026-12-14T10:10:00Z
renew_next_utc=2026-12-15T10:07:00Z
deploy_hook_linked=yes
certificate_expires_utc=2027-01-02T11:12:13Z
root_used_percent=71
foundry_used_percent=8
backups_bytes=4096
memory_total_kib=2000
memory_used_kib=1550
swap_total_kib=1000
swap_used_kib=75
oom_kills=2
node_major=24
foundry_active=false
foundry_version=12.331
system_version=6.8.1
boot_to_foundry_seconds=41
release_update_available=yes
""" + ''.join(f'{key}={hashlib.sha256(path.encode()).hexdigest()}\n' for key, path in FILES.items())


class DiagnoseTests(unittest.TestCase):
    def path(self, name):
        return self.root / name.lstrip('/')

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for name in FILES.values():
            self.path(name).parent.mkdir(parents=True, exist_ok=True)
            self.path(name).write_text(name)
        self.path(HOOK).parent.mkdir(parents=True)
        self.path(HOOK).symlink_to(FILES['cert_deploy_sha256'])
        self.path('/proc').mkdir()
        self.path('/proc/uptime').write_text('100.50 210.33\n')
        self.path('/proc/vmstat').write_text('oom_kill 2\npgfault 10\n')
        self.path('/proc/meminfo').write_text(
            'MemTotal:  2000 kB\nMemFree: 20 kB\nMemAvailable: 450 kB\n'
            'SwapTotal: 1000 kB\nSwapFree: 925 kB\n')
        self.api = dict(world=PRIVATE, active=False, version='12.331', systemVersion='6.8.1',
                        uptime=58501)
        self.responses = {
            'foundry.service': 'LoadState=loaded\nActiveState=active\nNRestarts=3\n'
                               'ExecMainStartTimestamp=Mon 2026-12-14 10:02:00 UTC',
            'nginx.service': 'LoadState=loaded\nActiveState=active\nNRestarts=0\n'
                             'ExecMainStartTimestamp=Mon 2026-12-14 10:01:00 UTC',
            'certbot-renew.timer': 'LoadState=loaded\nPersistent=yes\n'
                                   'LastTriggerUSec=Mon 2026-12-14 10:10:00 UTC\n'
                                   'NextElapseUSecRealtime=Tue 2026-12-15 10:07:00 UTC',
            'openssl': 'notAfter=Jan  2 11:12:13 2027 GMT',
            '/': 'Use% Mounted on\n 71% /',
            '/foundry': 'Use% Mounted on\n  8% /foundry',
            'du': '4096\t' + BACKUPS,
            'node-24': 'v24.1.0',
        }
        self.release = (0, b'', b'A newer release of "Amazon Linux" is available.\n')
        self.budget = 0

    def command(self, args, *, stdin, capture_output, env, timeout):
        self.assertIs(stdin, subprocess.DEVNULL)
        self.assertTrue(capture_output)
        self.assertGreater(timeout, 0)
        self.budget += timeout
        tool = args[0]
        if tool == 'dnf':
            self.assertEqual(list(args), ['dnf', 'check-release-update'])
            return subprocess.CompletedProcess(args, *self.release)
        if tool == 'curl':
            self.assertEqual(args[-1], 'http://127.0.0.1:30000/api/status')
            self.assertNotIn('--location', args)
            self.responses.setdefault(tool, json.dumps(self.api) + '\n200')
        if tool == 'systemctl':
            self.assertEqual(args[1], 'show')
            self.assertEqual(env['TZ'], 'UTC')
        if tool == 'du':
            self.assertEqual(args[-1], BACKUPS)
        if tool == 'openssl':
            self.assertEqual(args[-1], '/etc/letsencrypt/live/foundry.craigdevjohnson.com/fullchain.pem')
        key = args[-1] if tool in ('systemctl', 'df') else tool
        output = self.responses[key]
        if isinstance(output, Exception):
            raise output
        if output is None:
            return subprocess.CompletedProcess(args, 1, PRIVATE.encode(), PRIVATE.encode())
        return subprocess.CompletedProcess(args, 0, (output + '\n').encode(), PRIVATE.encode())

    def report(self):
        source = compile(PROGRAM.read_bytes(), '<stdin>', 'exec')
        stdout, stderr = io.StringIO(), io.StringIO()
        with patch('pathlib.Path', self.path), patch('subprocess.run', self.command), \
                redirect_stdout(stdout), redirect_stderr(stderr):
            exec(source, {'__name__': '__main__'})
        self.assertEqual(stderr.getvalue(), '')
        self.assertLessEqual(self.budget, 35)
        text = stdout.getvalue()
        self.assertEqual(validate_report(text) + '\n', text)
        return text

    def test_all_facts(self):
        self.assertEqual(self.report(), REPORT)

    def test_foundry_down(self):
        self.responses['foundry.service'] = (
            'LoadState=loaded\nActiveState=inactive\nNRestarts=0\n'
            'ExecMainStartTimestamp=Mon 2026-12-14 10:02:00 UTC')
        self.responses['curl'] = None
        facts = dict(line.split('=') for line in self.report().splitlines())
        self.assertEqual(facts['foundry_state'], 'inactive')
        self.assertEqual(facts['foundry_active'], 'unknown')
        self.assertEqual(facts['foundry_started_utc'], 'unknown')
        self.assertEqual(facts['foundry_used_percent'], '8')
        self.assertEqual(facts['memory_used_kib'], '1550')

    def test_unmounted_data_and_unusable_files_leave_other_facts_intact(self):
        self.responses['/foundry'] = 'Use% Mounted on\n 71% /'
        unit = self.path(FILES['unit_sha256'])
        unit.unlink()
        unit.symlink_to(self.path(FILES['proxy_setup_sha256']))
        override = self.path(FILES['renew_override_sha256'])
        override.unlink()
        os.mkfifo(override)
        facts = dict(line.split('=') for line in self.report().splitlines())
        for key in ('foundry_used_percent', 'backups_bytes', 'unit_sha256', 'renew_override_sha256'):
            self.assertEqual(facts[key], 'unknown', key)
        self.assertEqual(facts['root_used_percent'], '71')
        self.assertEqual(facts['foundry_version'], '12.331')

    def test_only_valid_facts_survive(self):
        self.api.update(active=1, version='192.0.2.1', uptime=True)
        self.responses.update({'du': PRIVATE, 'openssl': PRIVATE, 'node-24': 'v24.0.0\n' + PRIVATE,
                               '/foundry': 'Use% Mounted on\n 71% /',
                               'nginx.service': 'LoadState=loaded\nActiveState=' + PRIVATE + '\nNRestarts=4'})
        self.path('/proc/meminfo').write_text('MemTotal: 20 kB\nMemAvailable: 90 kB\n')
        self.path(HOOK).unlink()
        self.path(HOOK).symlink_to('/wrong')
        self.path(FILES['unit_sha256']).unlink()
        facts = dict(line.split('=') for line in self.report().splitlines())
        for key in ('foundry_active', 'foundry_version', 'boot_to_foundry_seconds', 'node_major',
                    'backups_bytes', 'nginx_state', 'foundry_used_percent', 'memory_used_kib',
                    'unit_sha256', 'certificate_expires_utc'):
            self.assertEqual(facts[key], 'unknown', key)
        self.assertEqual(facts['deploy_hook_linked'], 'no')
        self.assertEqual(facts['system_version'], '6.8.1')
        self.assertEqual(facts['nginx_restarts'], '4')

    def test_unavailable_probes(self):
        self.responses['node-24'] = FileNotFoundError(PRIVATE)
        self.responses['du'] = subprocess.TimeoutExpired(PRIVATE, 4)
        self.responses['curl'] = PRIVATE + '\n200'
        self.path('/proc/vmstat').unlink()
        self.release = (1, b'', PRIVATE.encode())
        facts = dict(line.split('=') for line in self.report().splitlines())
        for key in ('node_major', 'backups_bytes', 'oom_kills', 'release_update_available',
                    'foundry_active', 'boot_to_foundry_seconds', 'foundry_version', 'system_version'):
            self.assertEqual(facts[key], 'unknown', key)
        self.assertEqual(facts['root_used_percent'], '71')

    def test_no_update_and_no_redirect(self):
        self.release = (0, b'', b'')
        self.responses['curl'] = json.dumps(self.api) + '\n302'
        report = self.report()
        self.assertIn('release_update_available=no\n', report)
        self.assertIn('foundry_active=unknown\n', report)

    def test_release_version_on_stdout(self):
        self.release = (0, b'  Version 2023.6.20241212:\n', b'')
        self.assertEqual(self.report(), REPORT)

    def test_new_major_release_on_stderr(self):
        self.release = (0, b'', b'NOTE:\n  A new version of "Amazon Linux" is available!\n')
        self.assertEqual(self.report(), REPORT)

    def test_ambiguous_release_and_impossible_uptime(self):
        self.release = (0, b'', b'Failed to check for the latest release')
        self.api['uptime'] = 100501
        report = self.report()
        self.assertIn('release_update_available=unknown\n', report)
        self.assertIn('boot_to_foundry_seconds=unknown\n', report)
        self.assertIn('foundry_active=false\n', report)

    def test_public_report(self):
        clean = REPORT.rstrip('\n')
        self.assertEqual(validate_report(clean), clean)
        self.assertEqual(validate_report(REPORT), clean)
        for bad in (REPORT + '\n', REPORT + PRIVATE, REPORT.partition('\n')[2],
                    REPORT.replace('nginx_state', 'foundry_state'),
                    REPORT.replace('=active', '=active\r'), REPORT.replace('=active', '=active\x00'),
                    REPORT.replace('=active', '=' + PRIVATE), REPORT.replace('=71', '=101'),
                    REPORT.replace('12.331', '192.0.2.1'), REPORT.replace('6.8.1', '6.8\x1b'),
                    REPORT.replace('=3\n', '=٣\n'), REPORT.replace('2026-12-14', '2026-02-31'),
                    REPORT.replace('2027-01-02T11:12:13Z', 'Jan  2 11:12:13 2027 GMT'),
                    REPORT.replace('unit_sha256=', 'unit_sha256=F')):
            with self.subTest(bad=bad), self.assertRaises(ValueError) as failure:
                validate_report(bad)
            self.assertNotIn(PRIVATE, str(failure.exception))
