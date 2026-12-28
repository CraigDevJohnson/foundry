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


# infra/host.tf fills this in.
BUCKET = '@PARTY_BUCKET@'
# With the status read, the last kill and the journal, a stop waits under 30.
SECONDS = 24
# Checks run this without root, against a copy of the host's tree.
ROOT = os.environ.get('PARTY_ROOT', '') if os.geteuid() else ''


def report(outcome):
    subprocess.run([ROOT + '/usr/bin/logger', '-t', 'foundry-party', outcome], timeout=1,
                   stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def open_world():
    sampler = runpy.run_path(ROOT + '/usr/local/sbin/foundry-users')
    return sampler['users_and_world']()[1]


def run(command, work, deadline, output=subprocess.DEVNULL):
    # Never root: the reader loads Foundry's own modules from the data volume.
    account = {} if os.geteuid() else {'user': 'foundry', 'group': 'foundry', 'extra_groups': []}
    child = subprocess.Popen(
        command, cwd=work, env={'PATH': os.defpath, 'HOME': '/nonexistent', 'AWS_PAGER': ''},
        stdin=subprocess.DEVNULL, stdout=output, stderr=subprocess.DEVNULL,
        start_new_session=True, **account)
    try:
        return child.wait(timeout=max(0, deadline - time.monotonic()))
    finally:
        # Stopping only the child would leave its own children running.
        try:
            os.killpg(child.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        child.wait(timeout=1)


def export(world):
    deadline = time.monotonic() + SECONDS
    outcome = 'not published'
    try:
        # Not /tmp: it is in memory, and the portraits can be large.
        with tempfile.TemporaryFile(dir=ROOT + '/var/tmp') as counts, \
                tempfile.TemporaryDirectory(prefix='foundry-party-', dir=ROOT + '/var/tmp') as work:
            if not os.geteuid():
                shutil.chown(work, 'foundry', 'foundry')
            staged = work + '/export'
            read = run([ROOT + '/usr/bin/node-24', ROOT + '/usr/local/sbin/foundry-party.cjs', world, work, staged,
                        ROOT + '/foundry/foundrydata/Data',
                        ROOT + '/foundry/foundryvtt/node_modules/classic-level'], work, deadline, counts)
            counts.seek(0)
            found = re.fullmatch(rb'members=\d{1,2} companions=\d{1,2} portraits=\d{1,2}\n', counts.read(100))
            if read == 0 and found:
                # S3 can finish an upload whose answer never arrives.
                outcome = 'upload unconfirmed'
                if run([ROOT + '/usr/bin/aws', 's3', 'cp', staged, f's3://{BUCKET}/exports/current/{world}',
                        '--region', 'us-west-2', '--content-type', 'application/octet-stream',
                        '--only-show-errors'], work, deadline) == 0:
                    outcome = 'published ' + found[0].decode().strip()
    except subprocess.TimeoutExpired:
        outcome += ', out of time'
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
        # A traceback could show private data.
        sys.exit(1)
