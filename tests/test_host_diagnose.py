import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
TASK = shutil.which('task')
HOST = 'i-00112233445566778'
COMMAND = '12345678-1234-1234-1234-123456789abc'
REPORT = """foundry_state=inactive
foundry_restarts=0
foundry_started_utc=unknown
nginx_state=active
nginx_restarts=1
nginx_started_utc=2026-12-14T12:00:00Z
renew_persistent=yes
renew_last_utc=unknown
renew_next_utc=unknown
deploy_hook_linked=no
certificate_expires_utc=unknown
root_used_percent=60
foundry_used_percent=20
backups_bytes=200
memory_total_kib=2048000
memory_used_kib=600000
swap_total_kib=0
swap_used_kib=0
oom_kills=0
node_major=24
foundry_active=unknown
foundry_version=unknown
system_version=unknown
boot_to_foundry_seconds=unknown
release_update_available=unknown
unit_sha256=unknown
renew_override_sha256=unknown
proxy_setup_sha256=unknown
proxy_options_sha256=unknown
cert_deploy_sha256=unknown
"""

AWS = r'''#!/usr/bin/env python3
import json, os, sys

args = sys.argv[1:]
with open('calls', 'a') as log:
    log.write(json.dumps(args) + '\n')
print('private AWS warning', file=sys.stderr)
op = args[1]
if '--query' in args:
    query = args[args.index('--query') + 1]
    if '--filters' in args:
        print('i-fffffffffffffffff')
    elif op == 'describe-instances':
        print('running')
    elif op == 'send-command':
        print('shutdown-command')
    elif query == 'Status':
        print(os.environ['SHUTDOWN'])
    else:
        print('private shutdown output')
elif op in ('wait', 'stop-instances'):
    pass
else:
    if op == 'start-instances':
        assert os.environ.get('AWS_MAX_ATTEMPTS') == '1'
    replies = json.load(open('replies'))
    reply = replies[op].pop(0)
    json.dump(replies, open('replies', 'w'))
    if isinstance(reply, str):
        print(reply, 'private failure', file=sys.stderr)
        sys.exit(1)
    print(json.dumps(reply))
'''


class HostDiagnoseTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if TASK is None:
            if os.environ.get('CI'):
                raise AssertionError('Task must be installed to drive host:diagnose')
            raise unittest.SkipTest('Task is not installed')

    def diagnose(self, state='running', *, count=1, previous='stopped', result=None,
                 start_error=None, send_error=None, waiting=(), shutdown='Success'):
        host = {'InstanceId': HOST, 'State': {'Name': state},
                'Tags': [{'Key': key, 'Value': 'foundry'} for key in ('Name', 'project')]}
        start = {'InstanceId': HOST, 'PreviousState': {'Name': previous},
                 'CurrentState': {'Name': 'running' if previous == 'running' else 'pending'}}
        invocation = {'InstanceId': HOST, 'CommandId': COMMAND, 'DocumentName': 'foundry-diagnose',
                      'Status': 'Success', 'StandardOutputContent': REPORT, 'StandardErrorContent': 'private stderr'}
        replies = {
            'describe-instances': [{'Reservations': [{'Instances': [host] * count}]}],
            'start-instances': [start_error or {'StartingInstances': [start]}],
            'send-command': [{'Command': {'CommandId': COMMAND}}],
            'get-command-invocation': [*waiting, dict(invocation, **(result or {}))],
        }
        if send_error:
            replies['send-command'].insert(0, send_error)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copy(ROOT / 'Taskfile.yml', root)
            (root / 'replies').write_text(json.dumps(replies))
            (root / 'python3').symlink_to(sys.executable)
            (root / 'task').symlink_to(TASK)
            for name, body in [('aws', AWS), ('sleep', '#!/bin/sh\nexit 0\n')]:
                (root / name).write_text(body)
                (root / name).chmod(0o755)
            env = {'PATH': f'{tmp}:/usr/bin:/bin', 'HOME': tmp, 'TMPDIR': tmp, 'PYTHONPATH': str(ROOT),
                   'AWS_EC2_METADATA_DISABLED': 'true', 'SHUTDOWN': shutdown}
            process = subprocess.run([TASK, 'host:diagnose'], cwd=root, env=env,
                                     capture_output=True, text=True, timeout=15)
            self.assertTrue((root / 'calls').exists(), process.stderr)
            self.calls = [json.loads(line) for line in (root / 'calls').read_text().splitlines()]
        self.ops = [args[1] for args in self.calls]
        self.assertNotIn('private', process.stdout + process.stderr)
        self.assertNotIn(HOST, process.stdout + process.stderr)
        return process

    def test_running_or_pending_host_reports_even_with_foundry_down_and_stays_on(self):
        for state in ('running', 'pending'):
            with self.subTest(state=state):
                process = self.diagnose(state)
                self.assertEqual(process.returncode, 0, process.stderr)
                self.assertEqual(process.stdout, REPORT)
                self.assertEqual(process.stderr, '')
                self.assertIn('Name=tag:Name,Values=foundry', self.calls[0])
                self.assertIn('Name=tag:project,Values=foundry', self.calls[0])
                self.assertNotIn('start-instances', self.ops)
                self.assertNotIn('stop-instances', self.ops)
                send, = [args for args in self.calls if args[1] == 'send-command']
                self.assertEqual(send[send.index('--document-name') + 1], 'foundry-diagnose')
                self.assertEqual(send[send.index('--document-version') + 1], '$LATEST')
                self.assertNotIn('--parameters', send)
                self.assertIn(HOST, send)
                self.assertIn(COMMAND, self.calls[-1])
                self.assertIn(HOST, self.calls[-1])

    def test_waits_for_invocation_without_sending_another_command(self):
        process = self.diagnose(waiting=['(InvocationDoesNotExist)', {'Status': 'InProgress'}])
        self.assertEqual(process.returncode, 0, process.stderr)
        self.assertEqual(process.stdout, REPORT)
        self.assertEqual(self.ops.count('send-command'), 1)

    def test_absent_ambiguous_or_stopping_host_is_left_alone(self):
        for state, count in (('stopped', 0), ('stopped', 2), ('stopping', 1)):
            with self.subTest(state=state, count=count):
                process = self.diagnose(state, count=count)
                self.assertNotEqual(process.returncode, 0)
                self.assertEqual(process.stdout, '')
                self.assertEqual(self.ops, ['describe-instances'])

    def test_cold_start_retries_registration_then_safely_stops_the_same_host(self):
        process = self.diagnose('stopped', send_error='(InvalidInstanceId)')
        self.assertEqual(process.returncode, 0, process.stderr)
        self.assertEqual(process.stdout, REPORT)
        self.assertEqual(process.stderr, '')
        self.assertEqual(self.ops.count('start-instances'), 1)
        self.assertEqual(self.ops.count('send-command'), 3)
        self.assertEqual(self.ops.count('stop-instances'), 1)
        shutdown, = [args for args in self.calls if 'foundry-shutdown' in args]
        self.assertLess(self.calls.index(shutdown), self.ops.index('stop-instances'))
        for args in self.calls[1:]:
            self.assertIn(HOST, args)
            self.assertEqual(args[args.index('--region') + 1], 'us-west-2')

    def test_someone_else_started_the_host_after_lookup(self):
        for previous in ('pending', 'running'):
            with self.subTest(previous=previous):
                self.diagnose('stopped', previous=previous)
                self.assertIn('start-instances', self.ops)
                self.assertNotIn('stop-instances', self.ops)
                self.assertFalse(any('foundry-shutdown' in args for args in self.calls))

    def test_lost_start_response_never_stops_an_unconfirmed_host(self):
        process = self.diagnose('stopped', start_error='connection lost')
        self.assertNotEqual(process.returncode, 0)
        self.assertEqual(process.stdout, '')
        self.assertIn('Check the host state', process.stderr)
        self.assertEqual(self.ops, ['describe-instances', 'start-instances'])

    def test_report_failure_is_private_and_still_stops_a_host_we_started(self):
        for failure in ({'result': {'Status': 'Failed'}},
                        {'result': {'InstanceId': 'i-fffffffffffffffff'}},
                        {'result': {'StandardOutputContent': REPORT + 'private data\n'}},
                        {'send_error': '(AccessDenied)'}):
            with self.subTest(failure=failure):
                process = self.diagnose('stopped', **failure)
                self.assertNotEqual(process.returncode, 0)
                self.assertEqual(process.stdout, '')
                self.assertTrue(process.stderr)
                self.assertIn('stop-instances', self.ops)

    def test_failed_shutdown_preserves_the_report_and_never_forces_a_stop(self):
        process = self.diagnose('stopped', shutdown='Failed')
        self.assertNotEqual(process.returncode, 0)
        self.assertEqual(process.stdout, REPORT)
        self.assertTrue(process.stderr)
        self.assertTrue(any('foundry-shutdown' in args for args in self.calls))
        self.assertNotIn('stop-instances', self.ops)


if __name__ == '__main__':
    unittest.main()
