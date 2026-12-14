"""Run the fixed Foundry report and restore a host we started."""
import argparse
import json
import os
import re
import subprocess
import sys
import time

from infra.templates.foundry_diagnose import validate_report


RUNNING_SECONDS = 55
BOOT_SECONDS = 300


def remaining(deadline):
    seconds = deadline - time.monotonic()
    if seconds <= 0:
        raise TimeoutError
    return seconds


def aws(region, deadline, service, operation, *args, retry=None):
    env = os.environ.copy()
    if operation in ('start-instances', 'send-command'):
        # A lost first response makes ownership of the start ambiguous.
        env['AWS_MAX_ATTEMPTS'] = '1'
    while True:
        reply = subprocess.run(
            ['aws', service, operation, '--region', region, '--output', 'json', *args],
            env=env, capture_output=True, timeout=remaining(deadline),
        )
        if not reply.returncode:
            return None if operation == 'wait' else json.loads(reply.stdout)
        if not retry or retry not in reply.stderr:
            raise ValueError
        time.sleep(min(1, remaining(deadline)))


def find_host(region, deadline):
    answer = aws(region, deadline, 'ec2', 'describe-instances', '--filters',
                 'Name=tag:Name,Values=foundry', 'Name=tag:project,Values=foundry',
                 'Name=instance-state-name,Values=pending,running,stopping,stopped')
    host, = [i for r in answer['Reservations'] for i in r['Instances']]
    tags = {tag['Key']: tag['Value'] for tag in host['Tags']}
    if tags.get('Name') != 'foundry' or tags.get('project') != 'foundry':
        raise ValueError
    instance = host['InstanceId']
    if not re.fullmatch(r'i-(?:[0-9a-f]{8}|[0-9a-f]{17})', instance):
        raise ValueError
    return instance, host['State']['Name']


def report(region, instance, deadline):
    command = aws(region, deadline, 'ssm', 'send-command', '--instance-ids', instance,
                  '--document-name', 'foundry-diagnose', '--document-version', '$LATEST',
                  '--timeout-seconds', '60', retry=b'(InvalidInstanceId)')
    command_id = command['Command']['CommandId']
    if not re.fullmatch(r'[0-9a-fA-F-]{36}', command_id):
        raise ValueError
    while True:
        result = aws(region, deadline, 'ssm', 'get-command-invocation', '--instance-id', instance,
                     '--command-id', command_id, retry=b'(InvocationDoesNotExist)')
        if result['Status'] not in ('Pending', 'InProgress', 'Delayed'):
            break
        time.sleep(min(1, remaining(deadline)))
    if (result['Status'] != 'Success' or result['CommandId'] != command_id
            or result['InstanceId'] != instance or result['DocumentName'] != 'foundry-diagnose'):
        raise ValueError
    return validate_report(result['StandardOutputContent'])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--region', required=True)
    parser.add_argument('--task', required=True)
    args = parser.parse_args()
    region = args.region
    started = False
    status = 0
    deadline = time.monotonic() + RUNNING_SECONDS
    try:
        if not re.fullmatch(r'[a-z]{2}(?:-[a-z]+)+-[0-9]+', region):
            raise ValueError
        instance, state = find_host(region, deadline)
        if state not in ('running', 'pending', 'stopped'):
            raise ValueError
        if state != 'running':
            deadline = time.monotonic() + BOOT_SECONDS
            if state == 'stopped':
                start = aws(region, deadline, 'ec2', 'start-instances', '--instance-ids', instance)
                change, = start['StartingInstances']
                # A different operator may have started it since discovery.
                if (change['InstanceId'] != instance or change['PreviousState']['Name'] != 'stopped'
                        or change['CurrentState']['Name'] not in ('pending', 'running')):
                    raise ValueError
                started = True
            aws(region, deadline, 'ec2', 'wait', 'instance-running', '--instance-ids', instance)
        print(report(region, instance, deadline), flush=True)
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError, KeyboardInterrupt):
        print('Could not obtain a verified Foundry report. Check the host state before retrying.',
              file=sys.stderr)
        status = 1
    finally:
        if started:
            # A fresh Task reads the new state. Its task-local INSTANCE_ID
            # overrides CLI variables, so pin the lookup it uses instead.
            try:
                subprocess.run([args.task, 'host:stop', f'FIND_HOST=echo {instance}', f'AWS_REGION={region}'],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True, timeout=1200)
            except (OSError, subprocess.SubprocessError, KeyboardInterrupt):
                print('Could not confirm safe shutdown. Check the host state.', file=sys.stderr)
                status = 1
    return status


if __name__ == '__main__':
    sys.exit(main())
