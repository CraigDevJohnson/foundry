"""Take or check a pre-upgrade backup of the stopped Foundry host."""
import argparse
import json
import os
import re
import subprocess
import sys
from uuid import uuid4


DESCRIPTION = 'foundry pre-upgrade'
REQUEST_TAG = 'foundry-request'
VOLUME_NAMES = {'root': 'foundry-root', 'data': 'foundry-data'}


class SnapshotError(Exception):
    pass


def ec2(region, operation, *args):
    env = os.environ.copy()
    if operation == 'create-snapshots':
        # CreateSnapshots has no idempotency token. A retry can create another pair.
        env['AWS_MAX_ATTEMPTS'] = '1'
    response = subprocess.run(['aws', 'ec2', operation, '--region', region, '--output', 'json', *args],
                              env=env, capture_output=True, text=True)
    if response.returncode:
        raise SnapshotError(response.stderr.strip() or f'{operation} exited with status {response.returncode}')
    try:
        result = json.loads(response.stdout)
    except json.JSONDecodeError:
        raise SnapshotError(f'Could not read the {operation} reply.') from None
    if not isinstance(result, dict):
        raise SnapshotError(f'Unexpected {operation} reply.')
    return result


def tagged(resource, name, request=None):
    tags = {tag.get('Key'): tag.get('Value') for tag in resource.get('Tags') or []}
    return (tags.get('Name') == name and tags.get('project') == 'foundry'
            and (request is None or tags.get(REQUEST_TAG) == request))


def stopped_layout(region, instance_id):
    answer = ec2(region, 'describe-instances', '--instance-ids', instance_id)
    instances = [i for r in answer.get('Reservations', []) for i in r.get('Instances', [])]
    if len(instances) != 1 or instances[0].get('InstanceId') != instance_id or not tagged(instances[0], 'foundry'):
        raise SnapshotError(f'Expected one host {instance_id} tagged Name=foundry and project=foundry.')
    instance = instances[0]
    state = instance.get('State', {}).get('Name')
    if state != 'stopped':
        if state in ('running', 'pending'):
            raise SnapshotError(f'Host {instance_id} is {state}. Once nobody is playing, run End session '
                                '(task host:stop, Host control or The Lobby). Wait for the host to stop.')
        raise SnapshotError(f'Host {instance_id} is {state}. Wait for it to stop before taking a snapshot.')

    devices = {'root': instance.get('RootDeviceName'), 'data': '/dev/sdf'}
    mappings = instance.get('BlockDeviceMappings', [])
    attached = {m.get('DeviceName'): m.get('Ebs', {}) for m in mappings}
    if (not devices['root'] or len(mappings) != 2 or set(attached) != set(devices.values())
            or any(ebs.get('Status') != 'attached' for ebs in attached.values())):
        raise SnapshotError('Expected only the attached root device and the data volume at /dev/sdf.')
    volumes = {role: attached[device].get('VolumeId') for role, device in devices.items()}
    if not all(volumes.values()) or len(set(volumes.values())) != 2:
        raise SnapshotError('Expected two distinct volumes.')
    return devices, volumes


def stopped_volumes(region, instance_id):
    devices, volumes = stopped_layout(region, instance_id)
    described = ec2(region, 'describe-volumes', '--volume-ids', *volumes.values()).get('Volumes', [])
    by_id = {volume.get('VolumeId'): volume for volume in described}
    if len(described) != 2 or set(by_id) != set(volumes.values()):
        raise SnapshotError('EC2 did not confirm both volumes.')
    for role, volume_id in volumes.items():
        volume = by_id[volume_id]
        attachments = volume.get('Attachments', [])
        if (volume.get('State') != 'in-use' or not tagged(volume, VOLUME_NAMES[role])
                or len(attachments) != 1 or attachments[0].get('InstanceId') != instance_id
                or attachments[0].get('Device') != devices[role] or attachments[0].get('State') != 'attached'):
            raise SnapshotError(f'Check the tags and attachment of the {role} volume {volume_id} at {devices[role]}.')
    if stopped_layout(region, instance_id) != (devices, volumes):
        raise SnapshotError('The attached volumes changed during the check.')
    return volumes


def snapshot_pair(volumes, reply) -> dict[str, dict]:
    snapshots = reply.get('Snapshots')
    if not isinstance(snapshots, list) or len(snapshots) != 2 or not all(
        isinstance(s, dict) and isinstance(s.get('VolumeId'), str) and isinstance(s.get('SnapshotId'), str)
        for s in snapshots
    ):
        raise SnapshotError('Expected one snapshot of each volume. Recheck this request before starting another.')
    by_volume = {s.get('VolumeId'): s for s in snapshots}
    ids = {s.get('SnapshotId') for s in snapshots}
    if set(by_volume) != set(volumes.values()) or len(ids) != 2 or not all(ids):
        raise SnapshotError('Expected one snapshot of each volume with distinct snapshot IDs.')
    return {role: by_volume[volume_id] for role, volume_id in volumes.items()}


def inspect(region, volumes, request, expected_ids=None):
    filters = [{'Name': f'tag:{REQUEST_TAG}', 'Values': [request]}]
    reply = ec2(region, 'describe-snapshots', '--owner-ids', 'self', '--filters', json.dumps(filters))
    pair = snapshot_pair(volumes, reply)
    if expected_ids and {role: s['SnapshotId'] for role, s in pair.items()} != expected_ids:
        raise SnapshotError('The snapshot IDs differ from the pair EC2 returned.')
    for role, snapshot in pair.items():
        if snapshot.get('Description') != DESCRIPTION or not tagged(snapshot, VOLUME_NAMES[role], request):
            raise SnapshotError(f'The {role} snapshot does not match the pre-upgrade backup.')
        print(f'{role}: {volumes[role]} -> {snapshot["SnapshotId"]} ({snapshot.get("State")})')
    states = {s.get('State') for s in pair.values()}
    if states == {'completed'}:
        print('Both snapshots completed. The pre-upgrade backup is ready. Keep it until the upgrade is verified.')
    elif states <= {'pending', 'completed'}:
        raise SnapshotError('Not complete yet. Check this request again before starting another.')
    else:
        raise SnapshotError('A snapshot did not complete. Do not use this pair for an upgrade.')


def create(region, instance_id, recheck_stopped):
    try:
        volumes = stopped_volumes(region, instance_id)
    except SnapshotError as error:
        raise SnapshotError(f'{error} No snapshot was requested.') from None
    request = uuid4().hex
    command = f'task host:snapshot:inspect -- --root {volumes["root"]} --data {volumes["data"]} --request {request}'
    print(f'Host {instance_id} is stopped. To recheck this request, run\n  {command}', flush=True)
    tags = [{'ResourceType': 'snapshot', 'Tags': [{'Key': REQUEST_TAG, 'Value': request}]}]
    try:
        reply = ec2(region, 'create-snapshots',
                    '--instance-specification', f'InstanceId={instance_id},ExcludeBootVolume=false',
                    '--copy-tags-from-source', 'volume', '--tag-specifications', json.dumps(tags),
                    '--description', DESCRIPTION)
        pair = snapshot_pair(volumes, reply)
    except KeyboardInterrupt:
        print('Interrupted during the snapshot request. Check it before trying again.', file=sys.stderr)
        raise
    except SnapshotError as error:
        raise SnapshotError(f'{error} The outcome is unknown. Check this request before trying again.') from None
    ids = {role: s['SnapshotId'] for role, s in pair.items()}
    for role in volumes:
        print(f'{role}: {volumes[role]} -> {ids[role]}')
    if any(s.get('State') not in ('pending', 'completed') for s in pair.values()):
        raise SnapshotError('EC2 did not accept both snapshots. Check this request before trying again.')
    print('Waiting for both snapshots. Interrupting stops only the wait.', flush=True)
    try:
        subprocess.run(['aws', 'ec2', 'wait', 'snapshot-completed', '--region', region, '--snapshot-ids', *ids.values()])
    except KeyboardInterrupt:
        print('Stopped waiting. Check this request again with the command above.', file=sys.stderr)
        raise
    inspect(region, volumes, request, ids)
    if recheck_stopped and stopped_volumes(region, instance_id) != volumes:
        raise SnapshotError('The attached volumes changed during the snapshot wait. Do not patch this host.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--region', required=True)
    commands = parser.add_subparsers(dest='command', required=True)
    make = commands.add_parser('create', help='snapshot the stopped host, then wait for both snapshots')
    make.add_argument('--instance-id', required=True)
    make.add_argument('--recheck-stopped', action='store_true', help='verify the stopped host again before patching')
    check = commands.add_parser('inspect', help='read the two snapshots of one request')
    check.add_argument('--root', required=True, metavar='VOLUME')
    check.add_argument('--data', required=True, metavar='VOLUME')
    check.add_argument('--request', required=True, metavar='ID')
    args = parser.parse_args()
    try:
        if args.command == 'create':
            create(args.region, args.instance_id, args.recheck_stopped)
        else:
            if not re.fullmatch('[a-f0-9]{32}', args.request):
                parser.error('Use the request ID printed by task host:snapshot.')
            if args.root == args.data or not all(re.fullmatch('vol-[a-f0-9]+', v) for v in (args.root, args.data)):
                parser.error('Use two different volume IDs for --root and --data.')
            inspect(args.region, {'root': args.root, 'data': args.data}, args.request)
    except (OSError, SnapshotError) as error:
        print(error, file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        return 130
    return 0


if __name__ == '__main__':
    sys.exit(main())
