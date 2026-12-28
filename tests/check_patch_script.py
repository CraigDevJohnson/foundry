import fcntl
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


OLD = '2023.9.20251001'
TEMPLATES = Path(__file__).resolve().parents[1] / 'infra/templates'

DOUBLES = r'''
command_not_found_handle() { echo "unexpected $*" >>events; return 127; }
kill() { echo "kill $*" >>events; return 1; }
flock() {
  echo "flock $*" >>events
  [[ $* == '-n 9' ]] && python3 -I -c '
import fcntl, os, sys
assert os.path.samestat(os.fstat(9), os.stat("run/foundry-stop.lock"))
try:
    fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit(1)'
}
stat() { [[ $* == '-c %Y run/foundry-stop.succeeded' ]] && echo 100; }
date() {
  [[ $1 == +%s ]] || return 1
  if [[ $scenario == stale ]]; then echo 220; else echo 150; fi
}
systemctl() {
  echo "systemctl $*" >>events
  [[ $0 == patch ]] || echo private >&2
  [[ $proc_root == ./proc && $scenario != stop ]] && cmp -s "$0" expected-shutdown
}
seq() { [[ $* == '1 90' ]] && echo 1; }
ss() {
  echo "ss $*" >>events
  [[ $# == 3 ]] || return 1
  if [[ $scenario == listener ]]; then echo LISTEN; fi
}
sleep() { [[ $1 == 1 ]]; }
sync() { echo "sync $*" >>events; [[ $scenario != sync ]]; }
rpm() {
  local phase=before
  [[ -e upgraded ]] && phase=after
  echo "rpm $phase" >>events
  [[ $# == 3 && $1 == -qa && $2 == --qf &&
     $3 == '%{NAME} %{VERSION} %{EPOCHNUM} %{RELEASE} %{ARCH}\n' ]] || return 1
  echo private >&2
  cat "$phase"
  [[ $scenario != "$phase" ]]
}
dnf() {
  echo "dnf $*" >>events
  echo private
  echo private >&2
  [[ $# == 3 && $scenario != dnf ]] && : >upgraded
}
shutdown() {
  echo "shutdown $*" >>events
  echo private
  [[ $# == 3 && -f run/foundry-stop.succeeded && $scenario != poweroff ]]
}
'''

LOCK = ['flock -n 9']
STOP = LOCK + ['systemctl stop foundry.service']
CHECK = STOP + ['ss -H -ltn sport = :30000']
SYNC = CHECK + ['sync -f /foundry']
PARTY = '/usr/local/sbin/foundry-party-export'
# Fails with output. It writes to the stop's lock and the patch's saved
# stderr if it still has them, which it must not.
PARTY_DOUBLE = '''#!/bin/sh
echo "party $*" >>party
echo private >&2
(echo private >&9) 2>/dev/null && echo "holds the lock" >>party
(echo private >&3) 2>/dev/null && echo "holds stderr" >>party
[ "$1" = world ] && echo demo-world && exit 0
echo private
exit 1
'''
POWER = ['shutdown --poweroff +1 Foundry is stopped; the host powers off for The Lobby']


class PatchTests(unittest.TestCase):
    def setUp(self):
        self.upgrade = SYNC + ['rpm before', f'dnf upgrade --releasever={self.pin} -y']
        self.report = self.upgrade + ['rpm after', f'release_before={OLD}',
                                      f'release_after={self.pin}', 'packages_changed=2']

    def check(self, scenario, expected, success=False, standalone=False):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'bin').mkdir()
            # macOS needs a newer Bash than /bin/bash for the real shutdown.
            bash = shutil.which('bash', path='/opt/homebrew/bin:/usr/local/bin:' + os.defpath)
            (root / 'bin/bash').symlink_to(bash)
            (root / 'bin/python3').symlink_to(sys.executable)
            for name in ('cat', 'cmp', 'tr', 'readlink', 'mktemp', 'rm', 'sort', 'awk', 'comm'):
                (root / 'bin' / name).symlink_to(shutil.which(name, path=os.defpath))
            (root / 'run').mkdir()
            marker = root / 'run/foundry-stop.succeeded'
            if scenario in ('pending', 'stale'):
                marker.touch()
            if scenario == 'stop-requested':
                (root / 'run/foundry-stop.requested').touch()
            (root / 'proc').mkdir()
            if scenario == 'writer':
                process = root / 'proc/1'
                process.mkdir()
                (process / 'stat').write_text('1 (node) S' + ' 0' * 19 + '\n')
                (process / 'cmdline').write_bytes(b'node\0--dataPath=private\0')
                (process / 'cwd').symlink_to('work')
                (process / 'exe').symlink_to('node')

            quarter = int(self.pin.split('.')[1])
            before = f'2023.{quarter + 1}.20991231' if scenario == 'downgrade' else OLD
            after = OLD if scenario == 'wrong' else self.pin
            for phase, release, version in [('before', before, 1), ('after', after, 2)]:
                (root / phase).write_text(
                    f'system-release {release} 0 1 noarch\n'
                    f'private-kernel {version} 0 1 aarch64\n'
                    'private-kernel 0 0 1 aarch64\n')

            if scenario == 'stale':
                shutil.copyfile(root / 'after', root / 'before')
            if scenario == 'malformed':
                (root / 'after').write_text('missing fields\n')
            if scenario == 'install-remove':
                for phase in ('before', 'after'):
                    with (root / phase).open('a') as packages:
                        packages.write(f'private-{phase} 1 0 1 noarch\n')

            expected_script = root / 'expected-shutdown'
            if standalone:
                expected_script.write_text(self.standalone)
            else:
                shutil.copyfile(TEMPLATES / 'foundry-shutdown.sh', expected_script)
            (root / 'doubles').write_text(DOUBLES)
            (root / 'patch').write_text(self.standalone if standalone else self.script)
            (root / 'party-export').write_text(PARTY_DOUBLE)
            (root / 'party-export').chmod(0o755)
            events = root / 'events'
            with events.open('a') as log, (root / 'run/foundry-stop.lock').open('a') as lock:
                if scenario == 'busy':
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                result = subprocess.run(
                    ['./bin/bash', 'patch'], cwd=root, timeout=5, stdout=log, stderr=log,
                    env={'PATH': './bin', 'TMPDIR': str(root), 'BASH_ENV': './doubles',
                         'PROC_ROOT': './proc', 'PARTY_EXPORT': './party-export',
                         'scenario': scenario, 'host_os_release': 'latest'},
                )
            lines = events.read_text().splitlines()
            self.assertEqual(result.returncode, 0 if success else 1, lines)
            self.assertEqual(marker.exists(), (success and not standalone) or scenario == 'pending', lines)
            self.assertNotIn('private', events.read_text())
            party = root / 'party'
            self.assertEqual(party.read_text().splitlines() if party.exists() else [],
                             ([] if STOP[1] not in lines else ['party world']) +
                             (['party export demo-world'] if SYNC[-1] in lines and scenario != 'sync' else []))
            if standalone:
                self.assertEqual(lines, expected)
                self.assertEqual((root / 'run/foundry-stop.requested').exists(), success)
            elif success:
                self.assertEqual(lines, expected + ['The host powers off in a minute'])
            else:
                self.assertRegex(lines[-1], r'^Foundry patch failed: .+')
                self.assertEqual(lines[:-1], expected)

    def test_standalone_stop_claims_the_lock_before_shutdown(self):
        self.check('busy', LOCK + ['Another stop or patch is running. Leaving the host on.'], standalone=True)
        self.check('stop', STOP + ['systemctl stop foundry.service failed; leaving the host running'], standalone=True)
        self.check('standalone', SYNC + ['Foundry is stopped'], success=True, standalone=True)

    def test_upgrade_reports_changed_names_before_poweroff(self):
        self.check('success', self.report + POWER, success=True)
        self.check('install-remove', self.report[:-1] + ['packages_changed=4'] + POWER, success=True)

    def test_retry_after_stale_stop_reports_no_changes(self):
        report = ['rpm after', f'release_before={self.pin}', f'release_after={self.pin}', 'packages_changed=0']
        self.check('stale', self.upgrade + report + POWER, success=True)

    def test_failure_stops_at_the_failed_step(self):
        for scenario, expected in [
            ('busy', LOCK), ('pending', LOCK), ('stop-requested', LOCK),
            ('stop', STOP), ('writer', CHECK), ('listener', CHECK),
            ('sync', SYNC), ('before', SYNC + ['rpm before']), ('downgrade', SYNC + ['rpm before']),
            ('dnf', self.upgrade), ('after', self.upgrade + ['rpm after']),
            ('malformed', self.upgrade + ['rpm after']),
            ('wrong', self.upgrade + ['rpm after', f'release_before={OLD}', f'release_after={OLD}',
                                      'packages_changed=1']),
            ('poweroff', self.report + POWER),
        ]:
            with self.subTest(scenario=scenario):
                self.check(scenario, expected)


def offline_script(path):
    source = path.read_text().replace('/run/foundry-stop.', 'run/foundry-stop.')
    code = '\n'.join(line for line in source.splitlines() if not line.lstrip().startswith('#'))
    if code.count(PARTY) != 1:
        sys.exit(f'Expected one party export path in {path.name}')
    code = code.replace(PARTY, '')
    if any(part in code for part in ('/bin/', '/sbin/', '/proc/', '/run/')):
        sys.exit(f'Unexpected absolute path in {path.name}')
    return source


if __name__ == '__main__':
    if os.geteuid() == 0:
        sys.exit('Run as a non-root user so shutdown uses the fake process list')
    rendered = Path(sys.argv.pop(1))
    PatchTests.pin = (rendered / 'host-os-release').read_text()
    PatchTests.script = offline_script(rendered / 'patch.sh')
    PatchTests.standalone = offline_script(rendered / 'standalone-shutdown.sh')
    unittest.main()
