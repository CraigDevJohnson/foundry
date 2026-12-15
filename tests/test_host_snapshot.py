import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
TASK = shutil.which('task')

STUB = r'''#!/usr/bin/env python3
import json, os, signal, sys, time
stub = os.environ['STUB_DIR']
args = sys.argv[1:]
world = json.load(open(os.path.join(stub, 'world.json')))
with open(os.path.join(stub, 'calls.jsonl'), 'a') as log:
    log.write(json.dumps({'args': args, 'max_attempts': os.environ.get('AWS_MAX_ATTEMPTS')}) + '\n')

def value(flag):
    return args[args.index(flag) + 1] if flag in args else None

def answer(document):
    print(json.dumps(document))
    sys.exit(0)

def act(step):
    if step.get('interrupt'):
        os.kill(os.getppid(), signal.SIGINT)
        time.sleep(30)
    if 'fail' in step:
        print(step['fail'], file=sys.stderr)
        sys.exit(step.get('status', 255))

if os.path.exists(os.path.join(stub, 'inspected')):
    world.update(world.get('after_wait', {}))

command = args[:2]
if command == ['ec2', 'describe-instances'] and '--filters' in args:
    print('\t'.join(world['find']))
elif command == ['ec2', 'describe-instances']:
    if 'second_read' in world and os.path.exists(os.path.join(stub, 'checked-volumes')):
        answer(world['second_read'])
    answer(world['instances'])
elif command == ['ec2', 'describe-volumes']:
    open(os.path.join(stub, 'checked-volumes'), 'w').close()
    answer(world['volumes'])
elif command == ['ec2', 'create-snapshots']:
    step = world['create']
    specification, = json.loads(value('--tag-specifications'))
    assert specification['ResourceType'] == 'snapshot'
    with open(os.path.join(stub, 'requested.json'), 'w') as saved:
        json.dump(specification['Tags'], saved)
    act(step)
    if 'raw' in step:
        print(step['raw'])
        sys.exit(0)
    answer({'Snapshots': step['snapshots']})
elif command == ['ec2', 'wait'] and args[2] == 'snapshot-completed':
    act(world.get('wait', {}))
    sys.exit(world.get('wait', {}).get('status', 0))
elif command == ['ec2', 'describe-snapshots']:
    open(os.path.join(stub, 'inspected'), 'w').close()
    snapshots = world['snapshots']
    request = os.path.join(stub, 'requested.json')
    for snapshot in snapshots:
        if os.path.exists(request) and 'Request' not in snapshot:
            snapshot['Tags'].extend(json.load(open(request)))
        else:
            snapshot['Tags'].append({'Key': 'foundry-request', 'Value': snapshot.get('Request', 'a'*32)})
    assert value('--owner-ids') == 'self'
    for f in json.loads(value('--filters')):
        assert f['Name'] == 'tag:foundry-request'
        if world.get('ignore_filter'):
            continue
        snapshots = [s for s in snapshots if any(t['Key'] == 'foundry-request' and t['Value'] in f['Values']
                                                  for t in s['Tags'])]
    answer({'Snapshots': snapshots})
elif command == ['ec2', 'start-instances']:
    assert value('--query') == 'StartingInstances[].[InstanceId,PreviousState.Name,CurrentState.Name]'
    assert value('--output') == 'text'
    act(world.get('start', {}))
    print(world.get('transition', value('--instance-ids') + '\tstopped\tpending'))
elif command == ['ec2', 'wait'] and args[2] in ('instance-running', 'instance-stopped'):
    act(world.get(args[2], {}))
elif command == ['ssm', 'send-command']:
    assert value('--document-name') == 'foundry-patch' and value('--document-version') == '$LATEST'
    assert value('--timeout-seconds') == '120' and value('--query') == 'Command.CommandId'
    assert not any(a.startswith('--parameters') for a in args)
    act(world.get('send', {}))
    print('patch-command')
elif command == ['ssm', 'get-command-invocation']:
    assert value('--command-id') == 'patch-command'
    if value('--query') == 'Status':
        print(world.get('status', 'Success'))
    else:
        assert value('--query') == '[StandardOutputContent, StandardErrorContent]'
        with open(os.path.join(stub, 'calls.jsonl')) as log:
            count = sum('StandardOutputContent' in c for c in log)
        if count <= world.get('read_errors', 0):
            sys.exit(1)
        print(world.get('report', 'release_before=2023.0.20230210\nrelease_after=2023.1.20230809\n'
                                  'packages_changed=7\nThe host powers off in a minute\n\t'))
else:
    print('stub aws: unexpected call', args, file=sys.stderr)
    sys.exit(99)
'''

HOST = 'i-00112233445566778'
ROOT_VOL = 'vol-0111111111111111a'
DATA_VOL = 'vol-0222222222222222b'
ROOT_SNAP = 'snap-0333333333333333a'
DATA_SNAP = 'snap-0444444444444444b'
DESCRIPTION = 'foundry pre-upgrade'
REQUEST = 'a' * 32
READS = {'describe-instances', 'describe-volumes', 'wait', 'describe-snapshots'}


def volume(volume_id, name, device, instance=HOST):
    return {
        'VolumeId': volume_id,
        'State': 'in-use',
        'Attachments': [{'InstanceId': instance, 'Device': device, 'State': 'attached', 'VolumeId': volume_id}],
        'Tags': [{'Key': 'Name', 'Value': name}, {'Key': 'project', 'Value': 'foundry'}],
    }


def snapshot(snapshot_id, volume_id, state='completed', description=DESCRIPTION, request=None):
    name = 'foundry-root' if volume_id == ROOT_VOL else 'foundry-data'
    result = {'SnapshotId': snapshot_id, 'VolumeId': volume_id, 'State': state, 'Description': description,
              'Tags': [{'Key': 'Name', 'Value': name}, {'Key': 'project', 'Value': 'foundry'}]}
    if request is not None:
        result['Request'] = request
    return result


def world():
    return {
        'find': [HOST],
        'instances': {'Reservations': [{'Instances': [{
            'InstanceId': HOST,
            'State': {'Name': 'stopped'},
            'RootDeviceName': '/dev/xvda',
            'Tags': [{'Key': 'Name', 'Value': 'foundry'}, {'Key': 'project', 'Value': 'foundry'}],
            'BlockDeviceMappings': [
                {'DeviceName': '/dev/xvda', 'Ebs': {'VolumeId': ROOT_VOL, 'Status': 'attached'}},
                {'DeviceName': '/dev/sdf', 'Ebs': {'VolumeId': DATA_VOL, 'Status': 'attached'}},
            ],
        }]}]},
        'volumes': {'Volumes': [volume(ROOT_VOL, 'foundry-root', '/dev/xvda'), volume(DATA_VOL, 'foundry-data', '/dev/sdf')]},
        'create': {'snapshots': [snapshot(ROOT_SNAP, ROOT_VOL, 'pending'), snapshot(DATA_SNAP, DATA_VOL, 'pending')]},
        'snapshots': [snapshot(ROOT_SNAP, ROOT_VOL), snapshot(DATA_SNAP, DATA_VOL)],
    }


def inspect(request=REQUEST):
    return ['host:snapshot:inspect', '--', '--root', ROOT_VOL, '--data', DATA_VOL, '--request', request]


class HostSnapshotTaskTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if TASK is None:
            if os.environ.get('CI'):
                raise AssertionError('Task must be installed to drive the Taskfile')
            raise unittest.SkipTest('Task is not installed')

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.stub = Path(temporary.name)
        bin_dir = self.stub / 'bin'
        bin_dir.mkdir()
        aws = bin_dir / 'aws'
        aws.write_text(STUB)
        aws.chmod(0o755)
        sleep = bin_dir / 'sleep'
        sleep.write_text('#!/bin/sh\n[ "$#" = 1 ] && [ "$1" = 5 ]\n')
        sleep.chmod(0o755)
        (bin_dir / 'task').symlink_to(TASK)
        (bin_dir / 'python3').symlink_to(sys.executable)
        self.world = world()

    def run_task(self, *args):
        (self.stub / 'world.json').write_text(json.dumps(self.world))
        (self.stub / 'checked-volumes').unlink(missing_ok=True)
        (self.stub / 'inspected').unlink(missing_ok=True)
        log = self.stub / 'calls.jsonl'
        log.unlink(missing_ok=True)
        env = {
            'PATH': f'{self.stub / "bin"}:/usr/bin:/bin',
            'HOME': str(self.stub),
            'TMPDIR': str(self.stub),
            'STUB_DIR': str(self.stub),
            'AWS_CONFIG_FILE': str(self.stub / 'no-config'),
            'AWS_SHARED_CREDENTIALS_FILE': str(self.stub / 'no-credentials'),
            'AWS_EC2_METADATA_DISABLED': 'true',
            'LANG': 'C.UTF-8',
        }
        result = subprocess.run(
            ['task', '--taskfile', str(ROOT / 'Taskfile.yml'), *args],
            cwd=self.stub, env=env, capture_output=True, text=True, timeout=60,
        )
        self.output = result.stdout + result.stderr
        self.calls = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
        return result.returncode

    def ops(self):
        return [call['args'][1] for call in self.calls]

    def creates(self):
        return [call for call in self.calls if call['args'][1] == 'create-snapshots']

    def assert_no_request(self):
        self.assertEqual(self.creates(), [], self.output)
        self.assertLessEqual(set(self.ops()), READS, self.output)

    def assert_one_request_only(self):
        self.assertEqual(len(self.creates()), 1, self.output)
        self.assertLessEqual(set(self.ops()), READS | {'create-snapshots'}, self.output)

    def assert_not_ready(self, code):
        self.assertNotEqual(code, 0, self.output)
        self.assertNotIn('backup is ready', self.output)

    def recheck(self):
        command = re.search(r'task host:snapshot:inspect -- --root [^\s]+ --data [^\s]+ --request [a-f0-9]{32}', self.output)
        self.assertIsNotNone(command, self.output)
        return command.group().split()[1:]

    def patch(self):
        return self.run_task('host:patch', '--', '--nobody-playing')

    def test_patch_requires_confirmation_and_rejects_a_release_before_aws(self):
        for args in ([], ['--', '--nobody-playing', '--release', 'latest']):
            with self.subTest(args=args):
                self.assertNotEqual(self.run_task('host:patch', *args), 0, self.output)
                self.assertIn('--nobody-playing', self.output)
                self.assertEqual(self.calls, [])

    def test_patch_needs_one_stopped_host(self):
        for found, state in (([], 'stopped'), ([HOST, 'i-abc'], 'stopped'), ([HOST], 'running')):
            with self.subTest(found=found, state=state):
                self.world['find'] = found
                self.world['instances']['Reservations'][0]['Instances'][0]['State']['Name'] = state
                self.assertNotEqual(self.patch(), 0, self.output)
                self.assertIn('describe-instances', self.ops())
                self.assert_no_request()

    def test_patch_does_not_start_without_both_completed_snapshots(self):
        root, data = self.world['snapshots']
        for pair in ([root], [root, dict(data, State='pending')], [root, dict(data, State='error')]):
            with self.subTest(pair=pair):
                self.world['snapshots'] = pair
                self.assert_not_ready(self.patch())
                self.assert_one_request_only()
                self.recheck()

    def test_patch_refuses_a_host_or_volume_change_during_the_snapshot_wait(self):
        for change in ('replacement', 'start', 'swap'):
            with self.subTest(change):
                later = world()
                host = later['instances']['Reservations'][0]['Instances'][0]
                if change == 'replacement':
                    later['find'] = ['i-abc']
                elif change == 'start':
                    host['State']['Name'] = 'pending'
                else:
                    host['BlockDeviceMappings'][1]['Ebs']['VolumeId'] = 'vol-new'
                    later['volumes']['Volumes'][1] = volume('vol-new', 'foundry-data', '/dev/sdf')
                self.world['after_wait'] = later
                self.assertNotEqual(self.patch(), 0, self.output)
                self.assert_one_request_only()
                self.assertIn('describe-snapshots', self.ops())

    def test_patch_needs_its_own_confirmed_start(self):
        for change in ({'transition': f'{HOST}\tpending\trunning'},
                       {'transition': f'{HOST}\tstopped\trunning'},
                       {'transition': 'i-abc\tstopped\tpending'},
                       {'start': {'fail': 'lost response'}},
                       {'instance-running': {'fail': 'timed out'}}):
            with self.subTest(change):
                self.world = dict(world(), **change)
                self.assertNotEqual(self.patch(), 0, self.output)
                self.assertEqual(self.ops().count('start-instances'), 1)
                self.assertNotIn('send-command', self.ops())
                self.assertNotIn('stop-instances', self.ops())

    def test_patch_waits_for_the_document_to_stop_the_same_host(self):
        self.assertEqual(self.patch(), 0, self.output)
        self.assertIn('release_before=2023.0.20230210', self.output)
        self.assertIn('release_after=2023.1.20230809', self.output)
        self.assertIn('packages_changed=7', self.output)
        create, = self.creates()
        self.assertIn(f'InstanceId={HOST},ExcludeBootVolume=false', create['args'])
        commands = [c['args'] for c in self.calls]
        steps = [args[2] if args[1] == 'wait' else args[1] for args in commands
                 if args[1] not in ('describe-instances', 'describe-volumes')]
        self.assertEqual(steps, ['create-snapshots', 'snapshot-completed', 'describe-snapshots',
                                 'start-instances', 'instance-running', 'send-command',
                                 'get-command-invocation', 'get-command-invocation', 'instance-stopped'])
        for args in commands[self.ops().index('start-instances'):]:
            flag = '--instance-id' if args[1] == 'get-command-invocation' else '--instance-ids'
            self.assertEqual(args[args.index(flag) + 1], HOST)
            self.assertEqual(args[args.index('--region') + 1], 'us-west-2')
        for call in self.calls:
            if call['args'][1] in ('create-snapshots', 'start-instances', 'send-command'):
                self.assertEqual(call['max_attempts'], '1')

    def test_patch_retries_only_the_report_read(self):
        for change, success in (
            ({'read_errors': 1}, True),
            ({'read_errors': 3}, False),
            ({'report': 'packages_changed=7'}, False),
            ({'report': 'release_before=\nrelease_after=\npackages_changed='}, False),
            ({'report': 'release_before=2023.0.20230210\nrelease_after=2023.1.20230809\npackages_changed='}, False),
            ({'report': 'release_before=private\nrelease_after=2023.1.20230809\npackages_changed=1'}, False),
        ):
            with self.subTest(change):
                self.world = dict(world(), **change)
                self.assertEqual(self.patch() == 0, success, self.output)
                self.assertEqual(self.ops().count('send-command'), 1)
                self.assertEqual(self.ops().count('create-snapshots'), 1)
                self.assertNotIn('stop-instances', self.ops())
                self.assertIn('release_after=' if success else 'Could not read the patch report', self.output)
                self.assertNotIn('release_before=private', self.output)

    def test_patch_never_forces_a_stop_or_repeats_an_ambiguous_send(self):
        for change in ({'send': {'fail': 'lost response'}}, {'status': 'Failed'},
                       {'instance-stopped': {'fail': 'still running'}}):
            with self.subTest(change):
                self.world = dict(world(), **change)
                self.assertNotEqual(self.patch(), 0, self.output)
                self.assertEqual(self.ops().count('send-command'), 1)
                self.assertNotIn('stop-instances', self.ops())
                waits = [c['args'][2] for c in self.calls if c['args'][1] == 'wait']
                self.assertEqual('instance-stopped' in waits, 'instance-stopped' in change)

    def test_snapshots_the_rebuilt_host_by_its_current_id_once(self):
        self.assertEqual(self.run_task('host:snapshot'), 0, self.output)
        self.assert_one_request_only()
        create = self.creates()[0]
        args = create['args']
        self.assertEqual(args[args.index('--instance-specification') + 1], f'InstanceId={HOST},ExcludeBootVolume=false')
        self.assertEqual(args[args.index('--copy-tags-from-source') + 1], 'volume')
        self.assertEqual(args[args.index('--description') + 1], DESCRIPTION)
        self.assertEqual(create['max_attempts'], '1')
        find = self.calls[0]['args']
        self.assertIn('Name=tag:project,Values=foundry', find)
        self.assertIn('Name=tag:Name,Values=foundry', find)
        for call in self.calls:
            self.assertEqual(call['args'][0], 'ec2')
            self.assertEqual(call['args'][call['args'].index('--region') + 1], 'us-west-2')
        others = [c['max_attempts'] for c in self.calls if c['args'][1] != 'create-snapshots']
        self.assertEqual(set(others), {None})
        self.assertIn(f'root: {ROOT_VOL} -> {ROOT_SNAP}', self.output)
        self.assertIn(f'data: {DATA_VOL} -> {DATA_SNAP}', self.output)
        tagged, = json.loads(args[args.index('--tag-specifications') + 1])
        self.assertEqual(tagged['ResourceType'], 'snapshot')
        tag, = tagged['Tags']
        self.assertEqual(tag['Key'], 'foundry-request')
        self.assertEqual(self.recheck(), inspect(tag['Value']))
        wait, = [c['args'] for c in self.calls if c['args'][1] == 'wait']
        self.assertEqual(wait[2], 'snapshot-completed')
        pos = wait.index('--snapshot-ids')
        self.assertCountEqual(wait[pos + 1:pos + 3], [ROOT_SNAP, DATA_SNAP])
        self.assertIn('backup is ready', self.output)

    def test_no_host_or_several_hosts_request_nothing(self):
        for found in ([], [HOST, 'i-0another000000000']):
            with self.subTest(found=found):
                self.world['find'] = found
                self.assertNotEqual(self.run_task('host:snapshot'), 0, self.output)
                self.assertIn('Expected exactly one host', self.output)
                self.assertEqual(self.ops(), ['describe-instances'])

    def test_a_host_that_is_not_stopped_is_left_alone(self):
        for state in ('running', 'pending', 'stopping'):
            with self.subTest(state=state):
                self.world['instances']['Reservations'][0]['Instances'][0]['State']['Name'] = state
                self.assertNotEqual(self.run_task('host:snapshot'), 0, self.output)
                self.assert_no_request()
                self.assertIn(f'is {state}', self.output)
                if state == 'running':
                    self.assertIn('End session (task host:stop', self.output)

    def test_unexpected_layouts_request_nothing(self):
        def instance(w):
            return w['instances']['Reservations'][0]['Instances'][0]

        def extra_volume(w):
            instance(w)['BlockDeviceMappings'].append({'DeviceName': '/dev/sdg', 'Ebs': {'VolumeId': 'vol-0extra', 'Status': 'attached'}})

        def no_data_volume(w):
            del instance(w)['BlockDeviceMappings'][1]

        def repeated_volume(w):
            instance(w)['BlockDeviceMappings'][1]['Ebs']['VolumeId'] = ROOT_VOL

        def missing_root_device(w):
            del instance(w)['RootDeviceName']

        def data_on_other_device(w):
            instance(w)['BlockDeviceMappings'][1]['DeviceName'] = '/dev/sdg'

        def data_detaching(w):
            instance(w)['BlockDeviceMappings'][1]['Ebs']['Status'] = 'detaching'

        def labels_swapped(w):
            w['volumes']['Volumes'][0]['Tags'][0]['Value'] = 'foundry-data'
            w['volumes']['Volumes'][1]['Tags'][0]['Value'] = 'foundry-root'

        def not_project_foundry(w):
            w['volumes']['Volumes'][1]['Tags'][1]['Value'] = 'other'

        def host_not_foundry(w):
            instance(w)['Tags'][0]['Value'] = 'foundry-restore-test'

        def data_attached_elsewhere(w):
            w['volumes']['Volumes'][1]['Attachments'][0]['InstanceId'] = 'i-0another000000000'

        def data_volume_not_in_use(w):
            w['volumes']['Volumes'][1]['State'] = 'error'

        def data_volume_missing(w):
            del w['volumes']['Volumes'][1]

        for change in (extra_volume, no_data_volume, repeated_volume, missing_root_device, data_on_other_device,
                       data_detaching, labels_swapped,
                       not_project_foundry, host_not_foundry, data_attached_elsewhere, data_volume_not_in_use,
                       data_volume_missing):
            with self.subTest(change.__name__):
                self.world = world()
                change(self.world)
                self.assertNotEqual(self.run_task('host:snapshot'), 0, self.output)
                self.assert_no_request()
                self.assertIn('No snapshot was requested', self.output)

    def test_host_start_or_volume_swap_during_preflight_cancels_the_request(self):
        for change in ('start', 'swap'):
            with self.subTest(change):
                later = world()['instances']
                host = later['Reservations'][0]['Instances'][0]
                if change == 'start':
                    host['State']['Name'] = 'pending'
                else:
                    host['BlockDeviceMappings'][1]['Ebs']['VolumeId'] = 'vol-new'
                self.world['second_read'] = later
                self.assert_not_ready(self.run_task('host:snapshot'))
                self.assert_no_request()
                self.assertEqual(self.ops()[-2:], ['describe-volumes', 'describe-instances'])

    def test_answer_in_reversed_order_is_matched_by_volume(self):
        self.world['create']['snapshots'].reverse()
        self.world['snapshots'].reverse()
        self.assertEqual(self.run_task('host:snapshot'), 0, self.output)
        self.assertIn(f'root: {ROOT_VOL} -> {ROOT_SNAP}', self.output)
        self.assertIn(f'data: {DATA_VOL} -> {DATA_SNAP}', self.output)

    def test_partial_or_ambiguous_answers_are_not_repeated(self):
        cases = {
            'one snapshot': [snapshot(ROOT_SNAP, ROOT_VOL, 'pending')],
            'wrong volume': [snapshot(ROOT_SNAP, ROOT_VOL, 'pending'), snapshot(DATA_SNAP, 'vol-0other', 'pending')],
            'same snapshot twice': [snapshot(ROOT_SNAP, ROOT_VOL, 'pending'), snapshot(ROOT_SNAP, DATA_VOL, 'pending')],
            'failed snapshot': [snapshot(ROOT_SNAP, ROOT_VOL, 'error'), snapshot(DATA_SNAP, DATA_VOL, 'pending')],
            'three snapshots': world()['create']['snapshots'] + [snapshot('snap-0third', DATA_VOL, 'pending')],
        }
        for name, snapshots in cases.items():
            with self.subTest(name):
                self.world['create'] = {'snapshots': snapshots}
                self.assert_not_ready(self.run_task('host:snapshot'))
                self.assert_one_request_only()
                self.assertNotIn('wait', self.ops())
                self.recheck()

    def test_lost_answer_is_not_repeated(self):
        for create in ({'fail': 'Read timeout on endpoint URL: "https://ec2.us-west-2.amazonaws.com/"'},
                       {'raw': 'not json'}, {'raw': 'null'}, {'raw': '{"Snapshots": [null]}'}):
            with self.subTest(create=create):
                self.world['create'] = create
                self.assert_not_ready(self.run_task('host:snapshot'))
                self.assert_one_request_only()
                self.assertIn('outcome is unknown', self.output)
                command = self.recheck()
                self.assertEqual(self.run_task(*command), 0, self.output)
                self.assert_read_only()

    def test_interrupted_request_explains_the_recheck(self):
        self.world['create'] = {'interrupt': True}
        self.assert_not_ready(self.run_task('host:snapshot'))
        self.assert_one_request_only()
        self.assertIn('Interrupted during the snapshot request', self.output)
        self.recheck()

    def test_interrupted_wait_has_already_printed_the_ids(self):
        self.world['wait'] = {'interrupt': True}
        self.assert_not_ready(self.run_task('host:snapshot'))
        self.assert_one_request_only()
        self.assertIn('Stopped waiting', self.output)
        self.assertIn(f'data: {DATA_VOL} -> {DATA_SNAP}', self.output)

    def test_only_two_completed_snapshots_are_success(self):
        cases = {
            'waiter returned but one is pending': ({}, [snapshot(ROOT_SNAP, ROOT_VOL), snapshot(DATA_SNAP, DATA_VOL, 'pending')], 'Not complete yet'),
            'waiter timed out': ({'status': 255}, [snapshot(ROOT_SNAP, ROOT_VOL, 'pending'), snapshot(DATA_SNAP, DATA_VOL, 'pending')], 'Not complete yet'),
            'one failed': ({'status': 255}, [snapshot(ROOT_SNAP, ROOT_VOL), snapshot(DATA_SNAP, DATA_VOL, 'error')], 'did not complete'),
            'one missing': ({}, [snapshot(ROOT_SNAP, ROOT_VOL)], 'one snapshot of each'),
            'one replaced after the wait': ({}, [snapshot('snap-0other', ROOT_VOL), snapshot(DATA_SNAP, DATA_VOL)], 'IDs'),
            'one now of another volume': ({}, [snapshot(ROOT_SNAP, ROOT_VOL), snapshot(DATA_SNAP, 'vol-0other')], 'one snapshot of each'),
        }
        for name, (wait, snapshots, message) in cases.items():
            with self.subTest(name):
                self.world['wait'] = wait
                self.world['snapshots'] = snapshots
                self.assert_not_ready(self.run_task('host:snapshot'))
                self.assert_one_request_only()
                self.assertIn(message, self.output)

    def assert_read_only(self):
        self.assertTrue(self.calls, self.output)
        self.assertEqual(set(self.ops()), {'describe-snapshots'}, self.output)

    def test_inspection_ignores_the_current_host_and_other_requests(self):
        self.world['find'] = ['i-0replacement00000']
        self.world['instances'] = {'Reservations': []}
        self.world['snapshots'].append(snapshot('snap-other', ROOT_VOL, request='b' * 32))
        self.assertEqual(self.run_task(*inspect()), 0, self.output)
        self.assert_read_only()
        self.assertIn('backup is ready', self.output)
        self.assertNotIn('snap-other', self.output)

    def test_inspection_requires_both_completed_snapshots_of_the_same_request(self):
        root, data = self.world['snapshots']
        cases = {
            'none visible': [],
            'partial': [root],
            'unrelated pair': [snapshot(ROOT_SNAP, ROOT_VOL, request='b' * 32),
                               snapshot(DATA_SNAP, DATA_VOL, request='b' * 32)],
            'different requests': [root, snapshot(DATA_SNAP, DATA_VOL, request='b' * 32)],
            'wrong volume': [root, snapshot(DATA_SNAP, 'vol-0other')],
            'two root snapshots': [root, data, snapshot('snap-extra', ROOT_VOL)],
            'bad tags': [root, dict(data, Tags=root['Tags'])],
            'pending': [root, dict(data, State='pending')],
            'failed': [root, dict(data, State='error')],
            'other description': [root, dict(data, Description='Created for policy')],
        }
        for name, snapshots in cases.items():
            with self.subTest(name):
                self.world['snapshots'] = snapshots
                self.assert_not_ready(self.run_task(*inspect()))
                self.assert_read_only()

    def test_inspection_rejects_bad_input_without_calling_aws(self):
        for args in (inspect()[:-2], inspect(''), inspect('invalid'),
                     ['host:snapshot:inspect', '--', '--root', ROOT_VOL, '--data', ROOT_VOL, '--request', REQUEST]):
            with self.subTest(args=args):
                self.assertNotEqual(self.run_task(*args), 0, self.output)
                self.assertEqual(self.calls, [])

    def test_inspection_checks_the_request_tag_in_the_reply(self):
        self.world['ignore_filter'] = True
        self.assert_not_ready(self.run_task(*inspect('b' * 32)))
        self.assert_read_only()

    def test_each_invocation_has_its_own_request_tag(self):
        self.assertEqual(self.run_task('host:snapshot'), 0, self.output)
        first = self.recheck()
        self.assertEqual(self.run_task('host:snapshot'), 0, self.output)
        self.assertNotEqual(self.recheck(), first)
        self.assert_not_ready(self.run_task(*first))
        self.assert_read_only()


if __name__ == '__main__':
    unittest.main()
