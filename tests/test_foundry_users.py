from contextlib import redirect_stderr, redirect_stdout
import io
import os
from pathlib import Path
import runpy
import socket
import subprocess
import tempfile
import threading
import time
import unittest
from unittest.mock import patch


PROGRAM = Path(__file__).resolve().parents[1] / 'infra/templates/foundry-users.py'
INSTANCE = 'i-0123456789abcdef0'
OK = b'HTTP/1.1 200 OK\r\n'
EMPTY = b'{"active":true,"users":0}'
BUSY = b'{"active":true,"users":2}'
CLOSED = b'{"active":false,"users":0}'


def chunked(body):
    return b'%x\r\n' % len(body) + body + b'\r\n0\r\n\r\n'


class UserSamplerTests(unittest.TestCase):
    def setUp(self):
        # systemd names the unit's runtime directory in this variable.
        runtime = tempfile.TemporaryDirectory()
        self.addCleanup(runtime.cleanup)
        self.runtime = Path(runtime.name)
        environment = patch.dict(os.environ, RUNTIME_DIRECTORY=runtime.name)
        environment.start()
        self.addCleanup(environment.stop)

    def invoke(self, reply, expected='unknown', *, world='unknown', args=(INSTANCE,), error=None, now=1700000000.5):
        out, err = io.StringIO(), io.StringIO()
        attempts, requests = [], []
        connect = socket.socket.connect
        with socket.socket() as server:
            server.bind(('127.0.0.1', 0))
            server.listen()
            server.settimeout(3)

            def local_only(sock, address):
                attempts.append(address)
                if reply is None:
                    raise ConnectionRefusedError('private')
                connect(sock, server.getsockname())

            def respond():
                conn, _ = server.accept()
                with conn:
                    conn.settimeout(3)
                    request = b''
                    while b'\r\n\r\n' not in request:
                        data = conn.recv(4096)
                        if not data:
                            break
                        request += data
                    requests.append(request)
                    clock.return_value += 1
                    try:
                        if callable(reply):
                            reply(conn)
                        else:
                            conn.sendall(reply)
                    except (BrokenPipeError, ConnectionResetError):
                        pass

            with patch('sys.argv', [str(PROGRAM), *args]), patch('time.time', return_value=now) as clock, \
                    patch('socket.socket.connect', local_only), patch('subprocess.run', side_effect=error) as aws, \
                    redirect_stdout(out), redirect_stderr(err), self.assertRaises(SystemExit) as result:
                if reply is not None:
                    thread = threading.Thread(target=respond)
                    thread.start()
                    self.addCleanup(thread.join, 4)
                runpy.run_path(str(PROGRAM), run_name='__main__')
        self.assertEqual((out.getvalue(), err.getvalue()), ('', ''))
        if expected is None:
            self.assertNotEqual(result.exception.code, 0)
            self.assertEqual(attempts, [])
            aws.assert_not_called()
            return
        self.assertEqual(result.exception.code, 1 if error else 0)
        self.assertEqual(attempts, [('127.0.0.1', 30000)])
        if reply is not None:
            self.assertEqual(requests[0].split(b'\r\n')[0], b'GET /api/status HTTP/1.0')
            self.assertIn(b'\r\nconnection: close\r\n', requests[0].lower())
        aws.assert_called_once()
        command, = aws.call_args.args
        self.assertEqual(command, ['/usr/bin/aws', 'ec2', 'create-tags', '--region', 'us-west-2',
                                   '--resources', args[0], '--tags', 'Key=foundry:users,Value=' + expected,
                                   'Key=foundry:world,Value=' + world])
        for stream in ('stdin', 'stdout', 'stderr'):
            self.assertEqual(aws.call_args.kwargs[stream], subprocess.DEVNULL)
        self.assertEqual(aws.call_args.kwargs['timeout'], 5)
        self.assertNotIn('AWS_PROFILE', aws.call_args.kwargs['env'])
        self.assertEqual(aws.call_args.kwargs['env']['HOME'], '/nonexistent')

    def test_count_without_world_and_with_private_fields(self):
        self.invoke(OK + b'\r\n' + EMPTY, '1700000000:0')
        self.invoke(OK + b'\r\n{\n\t"active":true,"users":1,"world":"test-world","title":"private","players":["secret"]}\r\n',
                    '1700000000:1:1700000000', world='1700000000:test-world')
        self.invoke(OK + b'\r\n{"active":true,"users":9007199254740991}', '1700000000:9007199254740991:1700000000',
                    args=('i-0123abcd',))

    def test_open_world(self):
        for world in ('test-world', 'a', '7', 'none', 'unknown', 'a' * 64):
            with self.subTest(world=world):
                self.invoke(OK + b'\r\n{"active":true,"users":0,"world":"' + world.encode() + b'"}', '1700000000:0',
                            world='1700000000:' + world)
        # The count and the ID don't depend on each other.
        self.invoke(OK + b'\r\n{"active":true,"world":"test-world"}', world='1700000000:test-world')

    def test_no_world_open(self):
        for body in (CLOSED, b'{"active":false}', b'{"active":false,"users":0,"world":"test-world"}'):
            with self.subTest(body=body):
                self.invoke(OK + b'\r\n' + body, world='1700000000:')

    def test_an_answer_that_does_not_say_whether_a_world_is_open(self):
        # Only a plain false says no world is open. A later Foundry that renamed
        # the field must not read as an empty host while people play.
        for body in (b'{}', b'{"users":0}', b'{"active":null,"world":null}', b'{"active":1,"users":1}',
                     b'{"active":0}', b'{"active":"false"}', b'{"running":true,"users":3,"world":"test-world"}'):
            with self.subTest(body=body):
                self.invoke(OK + b'\r\n' + body)

    def test_open_world_without_a_usable_id(self):
        for world in (b'null', b'""', b'7', b'true', b'["test-world"]', b'{"id":"test-world"}', b'"Test-World"',
                      b'"' + b'a' * 65 + b'"', b'"A Test Campaign"', b'"-test"', b'"test_world"', b'"test:world"',
                      b'"test.world"', b'" test-world"', '"café"'.encode(), '"١"'.encode(),
                      b'"test-world,Key=project"'):
            with self.subTest(world=world):
                self.invoke(OK + b'\r\n{"active":true,"users":0,"world":' + world + b'}', '1700000000:0')
        # A control character makes the whole answer unreadable, the count too.
        self.invoke(OK + b'\r\n{"active":true,"users":0,"world":"test-world\\n"}')

    def test_last_busy_time_outlives_the_visit(self):
        self.invoke(OK + b'\r\n' + EMPTY, '1700000000:0')
        self.invoke(OK + b'\r\n' + BUSY, '1700000010:2:1700000010', now=1700000010)
        self.invoke(OK + b'\r\n' + EMPTY, '1700000020:0:1700000010', now=1700000020)
        self.invoke(None, 'unknown:1700000010', now=1700000030)
        self.invoke(OK + b'\r\n' + CLOSED, 'unknown:1700000010', world='1700000040:', now=1700000040)
        self.invoke(OK + b'\r\n' + BUSY, '1700000050:2:1700000050', now=1700000050)
        self.invoke(OK + b'\r\n' + EMPTY, '1700003650:0:1700000050', now=1700003650)

    def test_last_busy_time_survives_a_failed_publish(self):
        self.invoke(OK + b'\r\n' + BUSY, '1700000000:2:1700000000', error=subprocess.TimeoutExpired('private', 5))
        self.invoke(OK + b'\r\n' + EMPTY, '1700000010:0:1700000000', now=1700000010)

    def test_a_reboot_forgets_the_last_busy_time(self):
        self.invoke(OK + b'\r\n' + BUSY, '1700000000:2:1700000000')
        for state in self.runtime.iterdir():
            state.unlink()
        self.invoke(OK + b'\r\n' + EMPTY, '1700000010:0', now=1700000010)
        self.invoke(None, now=1700000020)

    def test_unusable_state_means_no_last_busy_time(self):
        self.invoke(OK + b'\r\n' + BUSY, '1700000000:2:1700000000')
        state, = self.runtime.iterdir()
        for content in (b'', b'private', b'-1700000000', b'+1700000000', b'01700000000', b'1700000000.5',
                        b'1700000000:1', b'1700000000\n1', b' 1700000000', '١٧٠٠٠٠٠٠٠٠'.encode(), b'\xff',
                        b'1700000011', b'9' * 5000, b'0'):
            with self.subTest(content=content[:20]):
                state.write_bytes(content)
                self.invoke(OK + b'\r\n' + EMPTY, '1700000010:0', now=1700000010)
                self.invoke(None, now=1700000010)
        state.unlink(missing_ok=True)
        state.mkdir()
        self.invoke(OK + b'\r\n' + EMPTY, '1700000010:0', now=1700000010)
        # This sample's own time needs no file.
        self.invoke(OK + b'\r\n' + BUSY, '1700000010:2:1700000010', now=1700000010)

    def test_a_time_from_a_clock_set_back_never_counts(self):
        self.invoke(OK + b'\r\n' + BUSY, '1700003000:2:1700003000', now=1700003000)
        self.invoke(OK + b'\r\n' + EMPTY, '1700000010:0', now=1700000010)
        self.invoke(OK + b'\r\n' + EMPTY, '1700003010:0', now=1700003010)

    def test_no_runtime_directory_still_publishes(self):
        for value in (None, str(self.runtime / 'missing')):
            with self.subTest(value=value), patch.dict(os.environ):
                os.environ.pop('RUNTIME_DIRECTORY')
                if value is not None:
                    os.environ['RUNTIME_DIRECTORY'] = value
                self.invoke(OK + b'\r\n' + BUSY, '1700000000:2:1700000000')
                self.invoke(OK + b'\r\n' + EMPTY, '1700000010:0', now=1700000010)

    def test_an_interrupted_write_keeps_the_last_state(self):
        self.invoke(OK + b'\r\n' + BUSY, '1700000000:2:1700000000')
        with patch('os.replace', side_effect=OSError('private')):
            self.invoke(OK + b'\r\n' + BUSY, '1700000010:2:1700000010', now=1700000010)
        self.invoke(OK + b'\r\n' + EMPTY, '1700000020:0:1700000000', now=1700000020)
        # What it left behind doesn't stop the next write or pile up.
        self.invoke(OK + b'\r\n' + BUSY, '1700000030:2:1700000030', now=1700000030)
        self.assertEqual([state.read_text() for state in self.runtime.iterdir()], ['1700000030'])

    def test_unreliable_readings_invalidate_the_tag(self):
        for body in (
            b'[]', b'null', b'{"active":true}', b'{"active":false,"x":"\\u0000"}',
            b'{"active":true,"users":0,"users":1}', b'{"active":false,"active":true,"users":0}',
            b'{"active":true,"users":0,"extra":{"x":1,"\\u0078":2}}',
            b'{"active":true,"users":1,"extra":NaN}', b'{"active":true,"users":1,"x":"\xff"}',
            b'{"active":true,"users":1,"x":["\\u0000"]}', b'{"active":true,"users":1,"x":"\\ud800"}',
            EMPTY + b'junk', EMPTY[:-1], b'[' * 2000,
        ):
            with self.subTest(body=body):
                self.invoke(OK + b'\r\n' + body)
        for value in (b'true', b'false', b'null', b'"0"', b'1.0', b'1e0', b'-1', b'-0', b'9007199254740992'):
            with self.subTest(value=value):
                self.invoke(OK + b'\r\n{"active":true,"users":' + value + b'}')

    def test_byte_limit_and_http_framing(self):
        body = b'{"extra":"' + 'é'.encode() * 32000 + b'",' + EMPTY[1:]
        for size, expected in ((65536, '1700000000:0'), (65537, 'unknown')):
            data = body.ljust(size)
            self.invoke(OK + b'\r\n' + data, expected)
        for chunks in (chunked(EMPTY), chunked(EMPTY)[:-2], chunked(EMPTY).replace(b'}\r\n', b'}xx')):
            with self.subTest(chunks=chunks):
                self.invoke(OK + b'Transfer-Encoding: chunked\r\n\r\n' + chunks)
        self.invoke(OK + b'Content-Length:   25 \t\r\n\r\n' + EMPTY, '1700000000:0')
        for length in (b'100', b'bad', b'-5', b'25\r\nContent-Length: 26'):
            self.invoke(OK + b'Content-Length: ' + length + b'\r\n\r\n' + EMPTY)
        self.invoke(OK + b'Transfer-Encoding: chunked\r\nContent-Length: 25\r\n\r\n' + chunked(EMPTY))
        self.invoke(OK + (b'X-Test: ' + b'a' * 48000 + b'\r\n') * 3 + b'\r\n' + EMPTY)

    def test_late_final_read_does_not_publish_a_count(self):
        receive = socket.socket.recv_into
        with patch('time.monotonic', return_value=100.0) as clock:
            def late_read(sock, buffer, *args):
                received = receive(sock, buffer, *args)
                clock.return_value = 102.01
                return received

            with patch('socket.socket.recv_into', late_read):
                self.invoke(OK + b'Content-Length: 25\r\n\r\n' + EMPTY)

    def test_unreachable_redirect_and_error(self):
        self.invoke(None)
        self.invoke(b'HTTP/1.1 302 Found\r\nLocation: http://example.invalid/\r\n\r\n' + EMPTY)
        self.invoke(b'HTTP/1.1 503 Unavailable\r\n\r\n' + EMPTY)

    def test_trickle_cannot_extend_the_two_second_deadline(self):
        def trickle(conn):
            for data in (OK, b'X-Test: ok\r\n', b'\r\n', EMPTY):
                conn.sendall(data)
                time.sleep(0.8)
        self.invoke(trickle)

    def test_invalid_target_does_nothing(self):
        for args in ((), ('--help',), (INSTANCE + '\n',), ('i-0123abcd0',), (INSTANCE, 'extra')):
            with self.subTest(args=args):
                self.invoke(None, None, args=args)

    def test_publish_failures_exit_unsuccessfully_and_silently(self):
        for error in (FileNotFoundError('private'), subprocess.TimeoutExpired('private', 5),
                      subprocess.CalledProcessError(1, 'private')):
            with self.subTest(error=error):
                self.invoke(OK + b'\r\n' + EMPTY, '1700000000:0', error=error)
