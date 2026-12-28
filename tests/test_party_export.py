import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time
import unittest


TEMPLATES = Path(__file__).resolve().parents[1] / 'infra/templates'
COUNTS = 'members=2 companions=1 portraits=2'

# Stands in for node-24, aws and logger. It records how it was called and
# then does what the test put in the file named after it.
STAND_IN = r'''
import json, os, subprocess, sys, time
from pathlib import Path
name = Path(sys.argv[0]).name
root = Path(sys.argv[0]).parents[2]
with (root / 'calls').open('a') as calls:
    calls.write(json.dumps([name, *sys.argv[1:]]) + '\n')
(root / (name + '.env')).write_text(json.dumps(dict(os.environ)))
if name == 'node-24':
    Path(sys.argv[4]).write_text('staged')
if name == 'aws' and Path(sys.argv[3]).read_text() == 'staged':
    (root / 'uploaded').touch()
print('privateMarker', file=sys.stderr)
exec((root / (name + '.does')).read_text())
'''

# A child that ignores SIGTERM and keeps the inherited descriptors open.
HANG = '''
code = "import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(60)"
child = subprocess.Popen([sys.executable, '-c', code])
(root / 'descendant').write_text(str(child.pid))
'''


@unittest.skipIf(os.geteuid() == 0, 'Root always uses the real host paths')
class PartyExportTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        for directory in ('usr/bin', 'usr/local/sbin', 'var/tmp'):
            (self.root / directory).mkdir(parents=True)
        for name in ('node-24', 'aws', 'logger'):
            program = self.root / 'usr/bin' / name
            program.write_text(f'#!{sys.executable} -IB\n{STAND_IN}')
            program.chmod(0o755)
            self.does(name, '')
        self.does('node-24', f'print("{COUNTS}")')

    def does(self, name, code):
        (self.root / f'{name}.does').write_text(code)

    def run_script(self, *args, seconds=20):
        source = (TEMPLATES / 'foundry-party-export.py').read_text()
        self.assertIn('\nREAD_AND_UPLOAD_SECONDS = 24\n', source)
        script = self.root / 'usr/local/sbin/foundry-party-export'
        script.write_text(source.replace('\nREAD_AND_UPLOAD_SECONDS = 24\n', f'\nREAD_AND_UPLOAD_SECONDS = {seconds}\n')
                          .replace('@PARTY_BUCKET@', 'foundry-party-test'))
        script.chmod(0o755)
        result = subprocess.run([sys.executable, '-IB', script, *args], capture_output=True, text=True, timeout=30,
                                env={'PARTY_ROOT': str(self.root), 'AWS_SECRET_ACCESS_KEY': 'privateMarker'})
        self.assertEqual(result.stderr, '')
        return result

    def calls(self):
        log = self.root / 'calls'
        return [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []

    def export(self, outcome, programs, **options):
        result = self.run_script('export', 'demo-world', **options)
        self.assertEqual((result.returncode, result.stdout), (0, ''))
        calls = self.calls()
        self.assertEqual([call[0] for call in calls], [*programs, 'logger'])
        self.assertEqual(calls[-1], ['logger', '-t', 'foundry-party', outcome])
        self.assertEqual(list((self.root / 'var/tmp').iterdir()), [])
        return calls

    def assert_descendant_stopped(self):
        pid = int((self.root / 'descendant').read_text())
        for _ in range(100):
            state = subprocess.run(['ps', '-o', 'stat=', '-p', str(pid)], capture_output=True, text=True).stdout
            if not state.strip() or state.startswith('Z'):
                return
            time.sleep(0.02)
        self.fail(f'descendant is still running: {state}')

    def test_publishes_the_closed_file_to_the_worlds_one_key(self):
        reader, upload, _ = self.export(f'published {COUNTS}', ['node-24', 'aws'])
        work = Path(reader[3])
        self.assertEqual(work.parent, self.root / 'var/tmp')
        self.assertEqual(reader[1:], [
            f'{self.root}/usr/local/sbin/foundry-party.cjs', 'demo-world', str(work), f'{work}/export',
            f'{self.root}/foundry/foundrydata/Data', f'{self.root}/foundry/foundryvtt/node_modules/classic-level'])
        self.assertEqual(upload[1:], [
            's3', 'cp', f'{work}/export', 's3://foundry-party-test/exports/current/demo-world',
            '--region', 'us-west-2', '--content-type', 'application/octet-stream', '--only-show-errors'])
        self.assertTrue((self.root / 'uploaded').exists())
        for name in ('node-24', 'aws'):
            self.assertNotIn('privateMarker', (self.root / f'{name}.env').read_text())

    def test_a_failed_or_odd_read_uploads_nothing(self):
        for code in ('sys.exit(1)', f'print("{COUNTS}"); sys.exit(1)', 'print("privateMarker")', '',
                     f'print("{COUNTS} privateMarker")'):
            with self.subTest(code=code):
                (self.root / 'calls').unlink(missing_ok=True)
                self.does('node-24', code)
                self.export('not published', ['node-24'])

    def test_a_failed_upload_is_unconfirmed(self):
        # The stand-in has the whole file by then, as S3 can when an answer is lost.
        self.does('aws', 'sys.exit(1)')
        self.export('upload unconfirmed', ['node-24', 'aws'])

    def test_a_missing_program_is_reported(self):
        (self.root / 'usr/bin/aws').unlink()
        self.export('upload unconfirmed, internal error', ['node-24'])

    def test_a_missing_logger_changes_nothing(self):
        (self.root / 'usr/bin/logger').unlink()
        result = self.run_script('export', 'demo-world')
        self.assertEqual((result.returncode, result.stdout), (1, ''))
        self.assertEqual([call[0] for call in self.calls()], ['node-24', 'aws'])
        self.assertEqual(list((self.root / 'var/tmp').iterdir()), [])

    def test_running_out_of_time_stops_the_whole_group(self):
        for name, outcome, programs in (
            ('node-24', 'not published, out of time', ['node-24']),
            ('aws', 'upload unconfirmed, out of time', ['node-24', 'aws']),
        ):
            with self.subTest(name=name):
                (self.root / 'calls').unlink(missing_ok=True)
                self.does('node-24', f'print("{COUNTS}")')
                self.does(name, HANG + 'time.sleep(60)')
                started = time.monotonic()
                self.export(outcome, programs, seconds=1.5)
                self.assertLess(time.monotonic() - started, 6)
                self.assert_descendant_stopped()

    def test_interrupting_the_supervisor_cleans_up_the_reader_or_upload(self):
        for name, interrupt, outcome, programs in (
            ('node-24', 'SIGHUP', 'not published, interrupted', ['node-24']),
            ('aws', 'SIGTERM', 'upload unconfirmed, interrupted', ['node-24', 'aws']),
        ):
            with self.subTest(name=name):
                (self.root / 'calls').unlink(missing_ok=True)
                self.does('node-24', f'print("{COUNTS}")')
                self.does(name, f'''
import signal
(root / 'descendant').write_text(str(os.getpid()))
os.kill(os.getppid(), signal.{interrupt})
time.sleep(5)
''')
                self.export(outcome, programs)
                self.assert_descendant_stopped()

    def test_a_program_that_exits_leaves_no_child_behind(self):
        self.does('node-24', f'print("{COUNTS}")' + HANG)
        self.export(f'published {COUNTS}', ['node-24', 'aws'])
        self.assert_descendant_stopped()

    def test_world_uses_the_samplers_checks_and_writes_no_tags(self):
        replies = (
            (b'{"active":true,"users":0,"world":"demo-world"}', 'demo-world\n', None),
            (b'{"active":true,"world":"demo-world"}', 'demo-world\n', None),
            (b'{"active":false}', '', 'skipped, no world open'),
            (b'{"active":true,"users":0,"world":"../privateMarker"}', '', 'skipped, open world unknown'),
            (b'{"active":true,"users":0,"world":"demo-world\\n"}', '', 'skipped, open world unknown'),
            (b'privateMarker', '', 'skipped, open world unknown'),
        )

        class Status(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(reply)

            def log_message(self, *args):
                pass

        with http.server.HTTPServer(('127.0.0.1', 0), Status) as server:
            threading.Thread(target=server.serve_forever, daemon=True).start()
            self.addCleanup(server.shutdown)
            sampler = (TEMPLATES / 'foundry-users.py').read_text()
            self.assertIn("('127.0.0.1', 30000)", sampler)
            (self.root / 'usr/local/sbin/foundry-users').write_text(
                sampler.replace("('127.0.0.1', 30000)", f"('127.0.0.1', {server.server_port})"))
            for reply, printed, outcome in replies:
                with self.subTest(reply=reply):
                    (self.root / 'calls').unlink(missing_ok=True)
                    result = self.run_script('world')
                    self.assertEqual((result.returncode, result.stdout), (0, printed))
                    self.assertEqual(self.calls(), [['logger', '-t', 'foundry-party', outcome]] if outcome else [])
            server.shutdown()

    def test_world_is_quiet_when_the_sampler_is_missing(self):
        result = self.run_script('world')
        self.assertEqual((result.returncode, result.stdout, self.calls()), (1, '', []))

    def test_refuses_other_arguments(self):
        for args in ((), ('export',), ('world', 'demo-world'), ('export', 'demo-world', 'more')):
            with self.subTest(args=args):
                self.assertEqual(self.run_script(*args).returncode, 2)
        self.assertEqual(self.calls(), [])


if __name__ == '__main__':
    unittest.main()
