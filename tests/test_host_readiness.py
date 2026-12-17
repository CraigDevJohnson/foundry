import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import unittest


ROOT = Path(__file__).resolve().parents[1]
TASK = shutil.which('task')
HOST = 'i-00112233445566778'
LIMIT = 64 * 1024

AWS = r'''#!/bin/sh
echo "$*" >> calls
case "$*" in
  *--filters*) echo "$HOST_ID" ;;
  *describe-instances*) echo "$HOST_STATE" ;;
esac
'''

# A clock that moves only when the task sleeps, so the five-minute deadline
# passes in a second of real time.
DATE = '#!/bin/sh\ncat clock\n'
SLEEP = '#!/bin/sh\necho $(( $(cat clock) + $1 )) > clock\n'
# Each request costs 9 seconds of that clock, or its --max-time if less, so a
# loop that ignores the time spent probing overruns the deadline.
CURL = r'''#!/bin/sh
limit=
for arg; do [ "$prev" = --max-time ] && limit=$arg; prev=$arg; done
[ "$limit" -lt 9 ] && cost=$limit || cost=9
echo $(( $(cat clock) + cost )) > clock
exec /usr/bin/curl "$@"
'''
# An operator's curl settings must not make a redirect count.
CURLRC = 'location\n'


def responder(replies, paths):
    """Serve scripted replies in order, repeating the last; record each path."""
    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            paths.append(self.path)
            reply = replies.pop(0) if len(replies) > 1 else replies[0]
            reply(self)

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


def status(code, body=b'', headers=()):
    def reply(handler):
        handler.send_response(code)
        for header in headers:
            handler.send_header(*header)
        handler.send_header('Content-Length', str(len(body)))
        handler.end_headers()
        handler.wfile.write(body)
    return reply


def streamed(size):
    def reply(handler):
        handler.protocol_version = 'HTTP/1.1'
        handler.send_response(200)
        handler.send_header('Transfer-Encoding', 'chunked')
        handler.end_headers()
        handler.wfile.write(b'%x\r\n%s\r\n0\r\n\r\n' % (size, b'x' * size))
    return reply


def incomplete(handler):
    handler.send_response(200)
    handler.send_header('Content-Length', '100')
    handler.end_headers()
    handler.wfile.write(b'short')
    handler.wfile.flush()
    handler.close_connection = True


def silent(handler):
    threading.Event().wait(15)


OK = status(200, b'join page')
REDIRECT = status(302, headers=[('Location', '/ready')])
NOT_READY = {
    'redirect': REDIRECT,
    'no content': status(204),
    'unavailable': status(503),
    'oversized': status(200, b'x' * (LIMIT + 1)),
    'oversized streamed': streamed(LIMIT + 1),
    'incomplete': incomplete,
}


class HostReadinessTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if TASK is None:
            if os.environ.get('CI'):
                raise AssertionError('Task must be installed to drive host:start and host:status')
            raise unittest.SkipTest('Task is not installed')

    def run_task(self, name, replies, state='running'):
        paths = []
        server = responder(list(replies), paths)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copy(ROOT / 'Taskfile.yml', root)
            (root / 'clock').write_text('1000\n')
            (root / 'calls').write_text('')
            (root / '.curlrc').write_text(CURLRC)
            for tool, body in [('aws', AWS), ('date', DATE), ('sleep', SLEEP), ('curl', CURL)]:
                (root / tool).write_text(body)
                (root / tool).chmod(0o755)
            env = {'PATH': f'{tmp}:/usr/bin:/bin', 'HOME': tmp, 'TMPDIR': tmp,
                   'HOST_ID': HOST, 'HOST_STATE': state}
            url = f'http://127.0.0.1:{server.server_address[1]}'
            process = subprocess.run([TASK, name, f'FOUNDRY_URL={url}'], cwd=root, env=env,
                                     capture_output=True, text=True, timeout=60)
            self.calls = (root / 'calls').read_text().splitlines()
            self.elapsed = int((root / 'clock').read_text()) - 1000
        self.paths = paths
        self.output = process.stdout + process.stderr
        return process

    def ec2(self, operation):
        return [call for call in self.calls if f'ec2 {operation} ' in call]

    def test_start_succeeds_only_on_a_complete_join_page(self):
        for body in (b'join page', b'x' * LIMIT):
            with self.subTest(size=len(body)):
                process = self.run_task('host:start', [status(200, body)])
                self.assertEqual(process.returncode, 0, self.output)
                self.assertIn('Foundry answers at', process.stdout)
                self.assertEqual(self.paths, ['/join'])

    def test_start_never_reports_success_on_a_page_players_cannot_use(self):
        for name, reply in NOT_READY.items():
            with self.subTest(name):
                process = self.run_task('host:start', [reply])
                self.assertNotEqual(process.returncode, 0, self.output)
                self.assertNotIn('answers at', self.output)
                self.assertIn('within 5 minutes', process.stderr)
                self.assertIn('left running', process.stderr)
                self.assertEqual(set(self.paths), {'/join'}, 'never follows a redirect or probes /')
                self.assertEqual(self.elapsed, 300)
                self.assertEqual(self.ec2('stop-instances'), [])

    def test_start_recovers_from_unavailable_to_ready_without_a_second_start(self):
        process = self.run_task('host:start', [status(503), status(503), OK], state='stopped')
        self.assertEqual(process.returncode, 0, self.output)
        self.assertIn('Foundry answers at', process.stdout)
        self.assertEqual(self.paths, ['/join'] * 3)
        self.assertEqual(len(self.ec2('start-instances')), 1)
        self.assertEqual(self.elapsed, 3 * 9 + 2 * 5)

    def test_start_accepts_the_join_page_only_until_the_deadline(self):
        # 21 rounds of a 9-second probe and a 5-second sleep reach 294
        # seconds, so the last probe may take only 6.
        process = self.run_task('host:start', [status(503)] * 22 + [OK])
        self.assertNotEqual(process.returncode, 0, self.output)
        self.assertEqual(len(self.paths), 22)
        self.assertEqual(self.elapsed, 300)
        process = self.run_task('host:start', [status(503)] * 21 + [OK])
        self.assertEqual(process.returncode, 0, self.output)
        self.assertEqual(self.elapsed, 300)

    def test_start_on_a_running_host_only_waits_for_the_join_page(self):
        process = self.run_task('host:start', [OK])
        self.assertEqual(process.returncode, 0, self.output)
        self.assertEqual(self.ec2('start-instances'), [])

    def test_status_reports_the_join_page_on_a_running_host(self):
        cases = [(OK, 'answers HTTP 200'), (REDIRECT, 'answered HTTP 302'),
                 (status(503), 'answered HTTP 503'), (status(204), 'answered HTTP 204'),
                 (NOT_READY['oversized'], 'no complete response'),
                 (incomplete, 'no complete response')]
        for reply, outcome in cases:
            with self.subTest(outcome):
                process = self.run_task('host:status', [reply])
                self.assertEqual(process.returncode, 0, self.output)
                self.assertIn(f'Host {HOST} is running', process.stdout)
                self.assertIn(outcome, process.stdout)
                self.assertEqual(self.paths, ['/join'])

    def test_status_reports_a_timeout(self):
        process = self.run_task('host:status', [silent])
        self.assertEqual(process.returncode, 0, self.output)
        self.assertIn('no complete response', process.stdout)
        self.assertEqual(self.paths, ['/join'])

    def test_status_skips_the_probe_for_a_stopped_host(self):
        process = self.run_task('host:status', [OK], state='stopped')
        self.assertEqual(process.returncode, 0, self.output)
        self.assertEqual(process.stdout.strip(), f'Host {HOST} is stopped')
        self.assertEqual(self.paths, [])


if __name__ == '__main__':
    unittest.main()
