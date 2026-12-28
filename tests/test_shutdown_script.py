import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / 'infra/templates/foundry-shutdown.sh'

STOP = 'systemctl stop foundry.service'
PORT = 'ss -H -ltn sport = :30000'
SYNC = 'sync -f /foundry'
PARTY = '/usr/local/sbin/foundry-party-export'

# Stands in for the party export. It fails the way the test's scenario names,
# always with output that must not reach the stop's.
PARTY_DOUBLE = r'''#!/bin/sh
echo "party $*" >>calls
echo private >&2
case "$scenario:$1" in
  party-noworld:world) exit 0 ;;
  party-world-fails:world) echo demo-world; exit 1 ;;
  party-world-killed:world) echo demo-world; kill -KILL $$ ;;
  *:world) echo demo-world; exit 0 ;;
esac
echo private
case "$scenario" in
  party-fails) exit 1 ;;
  party-killed) kill -KILL $$ ;;
esac
'''

# Bash reads this before running the script. PATH contains only tr and readlink.
DOUBLES = r'''
command_not_found_handle() { echo "unexpected $*" >>calls; return 127; }
kill() { echo "kill $*" >>calls; return 1; }
systemctl() {
  echo "systemctl $*" >>calls
  [[ $proc_root == ./proc && $scenario != systemctl ]] || return 1
  if [[ -d proc/self ]]; then
    read -r _ rest <proc/self/stat
    echo "$$ $rest" >proc/self/stat
    /bin/mv proc/self "proc/$$"
  fi
}
sync() { echo "sync $*" >>calls; [[ $scenario != sync ]]; }
seq() { [[ $* == "1 90" ]] && echo 1 2; }
sleep() {
  echo "sleep $*" >>calls
  if [[ $scenario == drain ]]; then /bin/mv proc/1 proc/gone; fi
  if [[ -d proc/late ]]; then /bin/mv proc/late proc/2; fi
}
ss() {
  echo "ss $*" >>calls
  [[ $scenario != ss && $# == 3 ]] || return 1
  if [[ $scenario == listener || -d proc/late ]]; then echo 'LISTEN 0 128 *:30000 *:*'; fi
}
cat() {
  [[ $1 == ./proc/[0-9]*/stat ]] || return 1
  /bin/cat "$1" || return 1
  if [[ -f $1.next ]]; then /bin/mv "$1.next" "$1"; fi
  if [[ $scenario == vanish ]]; then /bin/mv "${1%/stat}" proc/gone; fi
}
'''


def process_stat(pid, state='S', flags=0, start=42, name='process name'):
    fields = [state] + ['0'] * 19
    fields[6] = str(flags)
    fields[19] = str(start)
    return f'{pid} ({name}) ' + ' '.join(fields) + '\n'


@unittest.skipIf(os.geteuid() == 0, 'Root always uses the real host paths')
class ShutdownScriptTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # macOS ships Bash 3.2. The shutdown script uses BASHPID and lowercase expansion.
        for bash in (shutil.which('bash'), '/opt/homebrew/bin/bash', '/usr/local/bin/bash'):
            if not bash or not os.access(bash, os.X_OK):
                continue
            if subprocess.run([bash, '-c', '(( BASH_VERSINFO[0] >= 4 ))'], env={}).returncode == 0:
                cls.bash = bash
                return
        raise unittest.SkipTest('Shutdown tests require Bash 4 or newer')

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        self.proc = self.directory / 'proc'
        self.proc.mkdir()
        (self.directory / 'doubles').write_text(DOUBLES)
        (self.directory / 'bin').mkdir()
        for name in ('readlink', 'tr'):
            (self.directory / 'bin' / name).symlink_to('/usr/bin/' + name)

    def process(self, args=('node', 'app.js'), cwd='/tmp', exe='/usr/bin/node',
                pid=1, state='S', flags=0):
        directory = self.proc / str(pid)
        directory.mkdir()
        (directory / 'stat').write_text(process_stat(pid, state, flags))
        (directory / 'cmdline').write_bytes(b''.join(os.fsencode(arg) + b'\0' for arg in args))
        (directory / 'cwd').symlink_to(cwd)
        (directory / 'exe').symlink_to(exe)
        return directory

    def shutdown(self, calls, error=None, scenario=''):
        # Check before Bash can expand a host glob or bypass the private PATH.
        source = '\n'.join(line for line in SCRIPT.read_text().splitlines()
                           if not line.lstrip().startswith('#'))
        self.assertEqual(source.count(PARTY), 1)
        source = source.replace(PARTY, '')
        self.assertNotRegex(source, r'/s?bin/')
        self.assertNotIn('/proc/', source)
        log = self.directory / 'calls'
        log.write_text('')
        result = subprocess.run(
            [self.bash, SCRIPT], cwd=self.directory, timeout=5, capture_output=True, text=True,
            env={'PATH': './bin', 'BASH_ENV': './doubles', 'PROC_ROOT': './proc', 'scenario': scenario,
                 'PARTY_EXPORT': './party-export'},
        )
        self.assertEqual(result.returncode, 1 if error else 0, result.stderr)
        self.assertEqual(log.read_text().splitlines(), calls, result.stderr)
        if error:
            self.assertIn(error, result.stderr)
            self.assertNotIn('Foundry is stopped', result.stdout)
        else:
            self.assertEqual((result.stdout, result.stderr), ('Foundry is stopped\n', ''))
        return result.stderr

    def install_party_double(self, mode=0o755):
        script = self.directory / 'party-export'
        script.write_text(PARTY_DOUBLE)
        script.chmod(mode)

    def test_clean_stop_syncs_the_data_volume(self):
        self.process(('node', '/srv/app/main.js'), exe='/usr/bin/node (deleted)')
        self.process(('bash',), cwd='/foundry', pid='self')
        for pid, state, flags in ((2, 'Z', 0), (3, 'S', 0x00200000), (4, 'X', 0), (5, 'x', 0)):
            process = self.process((), pid=pid, state=state, flags=flags)
            (process / 'cwd').unlink()
            (process / 'exe').unlink()
        self.shutdown([STOP, PORT, SYNC])

    def test_writers_block_shutdown_without_a_listener(self):
        app = '/foundry/foundryvtt'
        data = '/foundry/foundrydata'
        cases = (
            (('node', '/foundry/foundryvtt/main.js'), '/tmp', '/usr/bin/node'),
            (('node', 'main.js'), app, '/usr/bin/node'),
            (('node', './resources/app/main.js'), app, '/usr/bin/node'),
            (('node', '.'), app, '/usr/bin/node'),
            (('node', '/tmp/main.js', '--dataPath=' + data), '/tmp', '/usr/bin/node'),
            (('node', '/tmp/main.js', '--dataPath', data), '/tmp', '/usr/bin/node'),
            (('node', '/tmp/main.js', '--dataPath=../foundrydata'), app, '/usr/bin/node'),
            (('node', 'app.js', '--dataPath=../data'), '/tmp', '/usr/bin/node'),
            (('node', '/home/ec2-user/foundryvtt/resources/app/main.js'), '/tmp', '/usr/bin/node'),
            (('python3', 'writer.py'), data + '/Data/worlds/alpha', '/usr/bin/python3'),
            (('renamed',), '/tmp', '/opt/foundryvtt/foundryvtt'),
            (('renamed',), '/tmp', '/opt/FoundryVTT/server'),
            (('renamed',), '/tmp', '/foundry/bin/export'),
            (('bash',), '/foundry (deleted)', '/bin/bash'),
            (('node', '/foundry/tools/export.js'), '/tmp', '/usr/bin/node'),
            (('node', 'main.js'), app, '/usr/bin/node (deleted)'),
            (('node', 'main.js'), app + ' (deleted)', '/usr/bin/node'),
            (('renamed',), '/tmp', '/opt/foundry (deleted)'),
            (('python3', 'writer.py'), data + ' (deleted)', '/usr/bin/python3'),
        )
        self.check_writers(cases)

    def test_shutdown_also_blocks_operator_shells_wrappers_and_other_data_paths(self):
        app = '/foundry/foundryvtt'
        cases = (
            (('node', 'app.js', '--dataPath=/foundry/foundrydata-old'), '/tmp', '/usr/bin/node'),
            (('/bin/bash',), app, '/bin/bash'),
            (('python3', '/usr/local/sbin/maintenance-wrapper', 'start'), app, '/usr/bin/python3'),
        )
        self.check_writers(cases)

    def check_writers(self, cases):
        self.process(pid=1)
        for args, cwd, exe in cases:
            with self.subTest(args=args, cwd=cwd, exe=exe):
                process = self.process(args, cwd, exe, pid=2)
                try:
                    stderr = self.shutdown([STOP, PORT, 'sleep 1', PORT, 'sleep 1'],
                                           'Foundry is still running')
                    self.assertIn('2 ' + ' '.join(args), stderr)
                finally:
                    shutil.rmtree(process)

    def test_writer_with_a_closing_parenthesis_in_its_name_is_not_a_zombie(self):
        process = self.process(cwd='/foundry')
        (process / 'stat').write_text(process_stat(1, name='node) Z 0 0 0'))
        self.shutdown([STOP, PORT, 'sleep 1', PORT, 'sleep 1'], 'Foundry is still running')

    def test_uninspectable_live_process_blocks_shutdown(self):
        for detail in ('stat', 'cmdline', 'cwd', 'exe', 'empty cmdline', 'unreadable cmdline'):
            with self.subTest(detail=detail):
                process = self.process()
                try:
                    if detail == 'empty cmdline':
                        (process / 'cmdline').write_bytes(b'')
                    elif detail == 'unreadable cmdline':
                        (process / 'cmdline').chmod(0)
                    else:
                        (process / detail).unlink()
                    self.shutdown([STOP], 'Cannot inspect process 1')
                finally:
                    shutil.rmtree(process)

    def test_reused_pid_blocks_shutdown(self):
        process = self.process()
        (process / 'stat.next').write_text(process_stat(1, start=43))
        self.shutdown([STOP], 'Process 1 changed during inspection')

    def test_vanished_writer_is_skipped(self):
        process = self.process(cwd='/foundry')
        self.shutdown([STOP, PORT, SYNC], scenario='vanish')
        self.assertFalse(process.exists())

    def test_rechecks_before_sync_when_a_writer_exits(self):
        self.process(cwd='/foundry')
        self.shutdown([STOP, PORT, 'sleep 1', PORT, SYNC], scenario='drain')

    def test_new_writer_blocks_shutdown_after_the_listener_exits(self):
        self.process(cwd='/foundry', pid=2).rename(self.proc / 'late')
        error = self.shutdown([STOP, PORT, 'sleep 1', PORT, 'sleep 1'],
                              'Foundry is still running')
        self.assertIn('2 node app.js', error)
        self.assertNotIn('Listening on port 30000', error)

    def test_listener_blocks_shutdown(self):
        self.shutdown([STOP, PORT, 'sleep 1', PORT, 'sleep 1'],
                      'Listening on port 30000', scenario='listener')

    def test_party_is_exported_only_after_the_sync(self):
        self.install_party_double()
        self.process()
        self.shutdown(['party world', STOP, PORT, SYNC, 'party export demo-world'])

    def test_party_export_cannot_change_a_clean_stop(self):
        self.install_party_double()
        self.process()
        for scenario in ('party-fails', 'party-killed'):
            with self.subTest(scenario=scenario):
                self.shutdown(['party world', STOP, PORT, SYNC, 'party export demo-world'], scenario=scenario)
        for scenario in ('party-noworld', 'party-world-fails', 'party-world-killed'):
            with self.subTest(scenario=scenario):
                self.shutdown(['party world', STOP, PORT, SYNC], scenario=scenario)
        self.install_party_double(mode=0o644)
        self.shutdown([STOP, PORT, SYNC])

    def test_a_failed_stop_exports_no_party(self):
        self.install_party_double()
        self.process()
        world = 'party world'
        for scenario, calls, error in (
            ('systemctl', [STOP], 'systemctl stop foundry.service failed'),
            ('ss', [STOP, PORT], 'Could not check port 30000'),
            ('listener', [STOP, PORT, 'sleep 1', PORT, 'sleep 1'], 'Listening on port 30000'),
            ('sync', [STOP, PORT, SYNC], 'sync of /foundry failed'),
        ):
            with self.subTest(scenario=scenario):
                self.assertNotIn('private', self.shutdown([world, *calls], error, scenario))

    def test_command_failures_leave_host_running(self):
        self.shutdown([STOP], 'systemctl stop foundry.service failed', scenario='systemctl')
        self.shutdown([STOP, PORT], 'Could not check port 30000', scenario='ss')
        self.shutdown([STOP, PORT, SYNC], 'sync of /foundry failed', scenario='sync')
