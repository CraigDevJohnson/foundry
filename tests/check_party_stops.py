"""Run both rendered stops as root with the real party export.

Only for a throwaway container with no network (.github/workflows/host.yml):
it replaces host programs such as aws and logger. Foundry, S3 and the power-off
are stand-ins. The sampler, the export, Node.js and the actor database are real.
"""

import http.server
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import threading
import time


REPO = Path(__file__).resolve().parents[1]
DATA = Path('/foundry/foundrydata/Data')
APP = Path('/foundry/foundryvtt')
SBIN = Path('/usr/local/sbin')
FOOTER_BYTES = 65536
OBSERVED = Path('/observed')
PRIVATE = ('privateMarker', 'demo-world', 'Cyan', 'HideThisOne', '00000abc', 'foundry-party-7')

STUBS = {
    'systemctl': '[ "$*" = "stop foundry.service" ] && [ "$(cat /observed/mode)" != stop-fails ] '
                 '&& ! flock -n /run/foundry-stop.lock true',
    'ss': '[ "$*" = "-H -ltn sport = :30000" ]',
    'sync': '[ "$*" = "-f /foundry" ] && [ "$(cat /observed/mode)" != sync-fails ]',
    'shutdown': '[ "$1 $2" = "--poweroff +1" ]',
}

AWS = r'''#!/usr/bin/python3 -IB
import os, shutil, subprocess, sys, time
from pathlib import Path
observed = Path('/observed')
mode = (observed / 'mode').read_text()
with (observed / 'events').open('a') as events:
    events.write('aws\n')
assert os.getuid() == os.getgid() == int((observed / 'account').read_text()) and os.getgroups() == []
assert not [fd for fd in os.listdir('/proc/self/fd') if 'foundry-stop' in os.path.realpath('/proc/self/fd/' + fd)]
assert sys.argv[1:3] == ['s3', 'cp']
print('privateMarker', file=sys.stderr)
print('privateMarker')
if mode == 'denied':
    sys.exit(1)
if mode == 'hangs':
    subprocess.Popen([sys.executable, '-c',
                      'import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(60)'])
    time.sleep(60)
shutil.copyfile(sys.argv[3], observed / 'published')
(observed / 'target').write_text(sys.argv[4])
if mode == 'answer-lost':
    sys.exit(1)
'''


class Foundry(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        mode = (OBSERVED / 'mode').read_text()
        # Once the service has been asked to stop, nobody can ask for the world.
        assert 'systemctl' not in (OBSERVED / 'events').read_text() and self.path == '/api/status'
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({
            'active': mode != 'no-world', 'users': 0,
            'world': '../privateMarker' if mode == 'bad-world' else 'demo-world'}).encode())

    def log_message(self, *args):
        pass


def install(path, text):
    path.write_text(text)
    path.chmod(0o755)


def set_up(rendered):
    subprocess.run(['useradd', '--system', '--user-group', '--uid', '992', '--shell', '/usr/sbin/nologin', 'foundry'],
                   check=True)
    OBSERVED.mkdir()
    OBSERVED.chmod(0o777)
    (OBSERVED / 'account').write_text('992')
    APP.mkdir(parents=True)
    shutil.copytree(REPO / 'tests/party/node_modules', APP / 'node_modules')
    for program in (rendered / 'usr/local/sbin').iterdir():
        shutil.copy(program, SBIN)
    Path('/usr/bin/node-24').symlink_to(shutil.which('node'))
    install(Path('/usr/bin/aws'), AWS)
    install(Path('/usr/bin/logger'), '#!/bin/sh\necho "$*" >>/observed/journal\n')
    stubs = Path('/stubs')
    stubs.mkdir()
    for name, body in STUBS.items():
        install(stubs / name, f'#!/bin/sh\necho {name} >>/observed/events\n{body}\n')
    os.environ['PATH'] = f'{stubs}:{os.environ["PATH"]}'


def write_world(phase):
    shutil.rmtree(DATA, ignore_errors=True)
    subprocess.run(['node', REPO / 'tests/party/world.cjs', DATA, 'demo-world', phase], check=True)
    if phase == 'damaged':
        (DATA / 'worlds/demo-world/data/actors/CURRENT').write_text('MANIFEST-privateMarker\n')
    subprocess.run(['chown', '-R', 'foundry:foundry', '/foundry/foundrydata'], check=True)


def foundry_processes():
    found = []
    for status in Path('/proc').glob('[0-9]*/status'):
        try:
            text = status.read_text()
        except (FileNotFoundError, ProcessLookupError):
            continue
        if '\nUid:\t992\t' in text and '\nState:\tZ' not in text:
            found.append(status.parent.name)
    return found


def stop(script, mode):
    for marker in Path('/run').glob('foundry-stop.*'):
        marker.unlink()
    for name in ('published', 'target'):
        (OBSERVED / name).unlink(missing_ok=True)
    for name, text in (('mode', mode), ('events', ''), ('journal', '')):
        (OBSERVED / name).write_text(text)
        (OBSERVED / name).chmod(0o666)
    before = {path for folder in ('/tmp', '/var/tmp') for path in Path(folder).iterdir()}
    started = time.monotonic()
    result = subprocess.run(['bash', script], capture_output=True, text=True, timeout=60)
    seconds = time.monotonic() - started
    after = {path for folder in ('/tmp', '/var/tmp') for path in Path(folder).iterdir()}
    assert before == after, after - before
    assert not foundry_processes()
    events = (OBSERVED / 'events').read_text().split()
    return (result.returncode, result.stdout, result.stderr, [e for e in events if e != 'aws']), events, seconds


def check_published(phase):
    blob = (OBSERVED / 'published').read_bytes()
    assert (OBSERVED / 'target').read_text().endswith('/exports/current/demo-world')
    footer = json.loads(blob[-FOOTER_BYTES:])
    assert sum(footer['lengths']) + FOOTER_BYTES == len(blob)
    names = [member['name'] for member in footer['manifest']['members']]
    assert names == (['Cyan River', 'Test Pine'] if phase == 'full' else []), names
    for private in ('privateMarker', '00000abc', 'HideThisOne', 'uploads/'):
        assert private.encode() not in blob


# mode, the world written, whether S3 holds a new export, the journal's line
FULL = 'published members=2 companions=2 portraits=3'
EMPTY = 'published members=0 companions=0 portraits=0'
CASES = [
    ('open', 'full', True, FULL),
    ('open', 'empty', True, EMPTY),
    ('open', 'absent', True, EMPTY),
    ('open', 'damaged', False, 'not published'),
    ('no-world', 'full', False, 'skipped, no world open'),
    ('bad-world', 'full', False, 'skipped, open world unknown'),
    ('denied', 'full', False, 'upload unconfirmed'),
    ('answer-lost', 'full', True, 'upload unconfirmed'),
    ('hangs', 'full', False, 'upload unconfirmed, out of time'),
    ('stop-fails', 'full', False, None),
    ('sync-fails', 'full', False, None),
]


def main(rendered):
    set_up(rendered)
    export = SBIN / 'foundry-party-export'
    source = export.read_text()
    limit = '\nREAD_AND_UPLOAD_SECONDS = 24\n'
    assert source.count(limit) == 1
    short_timeout = source.replace(limit, '\nREAD_AND_UPLOAD_SECONDS = 3\n')
    server = http.server.ThreadingHTTPServer(('127.0.0.1', 30000), Foundry)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    written = None
    for mode, phase, published, journal in CASES:
        if written != phase:
            write_world(phase)
            written = phase
        for name in ('standalone-shutdown.sh', 'stop.sh'):
            export.unlink(missing_ok=True)
            without, _, _ = stop(rendered / name, mode)
            # The time limit is real, but a check need not wait for all of it.
            install(export, short_timeout if mode == 'hangs' else source)
            result, events, seconds = stop(rendered / name, mode)
            label = f'{name} {mode} {phase}'
            assert result == without, (label, result, without)
            assert result[0] == (1 if journal is None else 0), (label, result)
            log = (OBSERVED / 'journal').read_text()
            assert log == ('' if journal is None else f'-t foundry-party {journal}\n'), (label, log)
            assert not [p for p in PRIVATE if p in log + result[1] + result[2]], label
            assert (OBSERVED / 'published').exists() == published, label
            if 'aws' in events:
                assert events[events.index('aws') - 1] == 'sync', (label, events)
            if published:
                check_published(phase)
            if mode == 'hangs':
                assert 3 <= seconds < 8, (label, seconds)
            print(f'{label}: exit {result[0]}, {journal}, {seconds:.1f} s', flush=True)
    server.shutdown()


if __name__ == '__main__':
    links = [name for _, name in socket.if_nameindex()
             if name != 'lo' and Path('/sys/class/net', name, 'operstate').read_text().strip() != 'down']
    if os.geteuid() or not Path('/.dockerenv').exists() or links:
        sys.exit('Run as root in a throwaway container with no network')
    main(Path(sys.argv[1]))
