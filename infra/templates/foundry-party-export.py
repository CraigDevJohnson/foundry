#!/usr/bin/python3 -IB
"""Publish the open world's party when Foundry stops (foundry-shutdown.sh).

`world` prints the world Foundry has open. `export WORLD` runs after Foundry
has stopped: the foundry account reads the party into one private file, and
the closed file replaces the world's export in S3. Nothing here may hold up or
change a stop, so everything is bounded, and only counts and fixed outcomes
reach the journal.
"""

import os
import re
import runpy
import shutil
import signal
import subprocess
import sys
import tempfile
import time


BUCKET = '@PARTY_BUCKET@'
READ_AND_UPLOAD_SECONDS = 24
TEST_ROOT = os.environ.get('PARTY_ROOT', '') if os.geteuid() != 0 else ''


def report(outcome):
    subprocess.run([TEST_ROOT + '/usr/bin/logger', '-t', 'foundry-party', outcome], timeout=1,
                   stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def open_world():
    sampler = runpy.run_path(TEST_ROOT + '/usr/local/sbin/foundry-users')
    return sampler['users_and_world']()[1]


def run(command, work, deadline, output=subprocess.DEVNULL):
    account = {} if os.geteuid() != 0 else {'user': 'foundry', 'group': 'foundry', 'extra_groups': []}
    child = subprocess.Popen(
        command, cwd=work, env={'PATH': os.defpath, 'HOME': '/nonexistent', 'AWS_PAGER': ''},
        stdin=subprocess.DEVNULL, stdout=output, stderr=subprocess.DEVNULL,
        start_new_session=True, **account)
    try:
        return child.wait(timeout=max(0, deadline - time.monotonic()))
    finally:
        try:
            os.killpg(child.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        child.wait(timeout=1)


class ExportInterrupted(Exception):
    pass


def interrupted(signum, frame):
    raise ExportInterrupted


def export(world):
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGHUP, interrupted)
    deadline = time.monotonic() + READ_AND_UPLOAD_SECONDS
    outcome = 'not published'
    try:
        # Amazon Linux mounts /tmp in memory. Keep the original images on disk.
        with tempfile.TemporaryFile(dir=TEST_ROOT + '/var/tmp') as counts, \
                tempfile.TemporaryDirectory(prefix='foundry-party-', dir=TEST_ROOT + '/var/tmp') as work:
            if os.geteuid() == 0:
                shutil.chown(work, 'foundry', 'foundry')
            staged = work + '/export'
            read = run([TEST_ROOT + '/usr/bin/node-24', TEST_ROOT + '/usr/local/sbin/foundry-party.cjs',
                        world, work, staged, TEST_ROOT + '/foundry/foundrydata/Data',
                        TEST_ROOT + '/foundry/foundryvtt/node_modules/classic-level'], work, deadline, counts)
            counts.seek(0)
            found = re.fullmatch(rb'members=\d{1,2} companions=\d{1,2} portraits=\d{1,2}\n', counts.read(100))
            if read == 0 and found:
                outcome = 'upload unconfirmed'
                if run([TEST_ROOT + '/usr/bin/aws', 's3', 'cp', staged, f's3://{BUCKET}/exports/current/{world}',
                        '--region', 'us-west-2', '--content-type', 'application/octet-stream',
                        '--only-show-errors'], work, deadline) == 0:
                    outcome = 'published ' + found[0].decode().strip()
    except subprocess.TimeoutExpired:
        outcome += ', out of time'
    except ExportInterrupted:
        outcome += ', interrupted'
    except Exception:
        outcome += ', internal error'
    report(outcome)


def main():
    if sys.argv[1:] == ['world']:
        world = open_world()
        if world:
            print(world)
        else:
            report('skipped, no world open' if world == '' else 'skipped, open world unknown')
    elif len(sys.argv) == 3 and sys.argv[1] == 'export':
        export(sys.argv[2])
    else:
        return 2
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except Exception:
        sys.exit(1)
