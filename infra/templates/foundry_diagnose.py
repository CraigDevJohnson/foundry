from datetime import datetime
from decimal import Decimal
import errno
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess


UNKNOWN = 'unknown'
STATE = r'active|reloading|inactive|failed|activating|deactivating|maintenance|refreshing'
COUNT = r'0|[1-9][0-9]{0,19}'
PERCENT = r'100|[1-9]?[0-9]'
VERSION = r'[0-9]{1,10}(?:\.[0-9]{1,10}){1,2}'
UTC = r'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z'
DEPLOY = '/usr/local/sbin/foundry-cert-deploy'
FILES = {
    'unit_sha256': '/etc/systemd/system/foundry.service',
    'renew_override_sha256': '/etc/systemd/system/certbot-renew.timer.d/override.conf',
    'proxy_setup_sha256': '/usr/local/sbin/foundry-proxy-setup',
    'proxy_options_sha256': '/usr/local/sbin/foundry-proxy-options',
    'cert_deploy_sha256': DEPLOY,
}
FIELDS = {
    'foundry_state': STATE,
    'foundry_restarts': COUNT,
    'foundry_started_utc': UTC,
    'nginx_state': STATE,
    'nginx_restarts': COUNT,
    'nginx_started_utc': UTC,
    'renew_persistent': 'yes|no',
    'renew_last_utc': UTC,
    'renew_next_utc': UTC,
    'deploy_hook_linked': 'yes|no',
    'certificate_expires_utc': UTC,
    'root_used_percent': PERCENT,
    'foundry_used_percent': PERCENT,
    'backups_bytes': COUNT,
    'memory_total_kib': COUNT,
    'memory_used_kib': COUNT,
    'swap_total_kib': COUNT,
    'swap_used_kib': COUNT,
    'oom_kills': COUNT,
    'node_major': COUNT,
    'foundry_active': 'true|false',
    'foundry_version': VERSION,
    'system_version': VERSION,
    'boot_to_foundry_seconds': COUNT,
    'release_update_available': 'yes|no',
    **dict.fromkeys(FILES, r'[0-9a-f]{64}'),
}


def valid(pattern, value):
    if value == UNKNOWN:
        return True
    if not isinstance(value, str) or not re.fullmatch(pattern, value):
        return False
    if pattern == UTC:
        try:
            datetime.fromisoformat(value[:-1])
        except ValueError:
            return False
    return True


def validate_report(text: str) -> str:
    if not isinstance(text, str):
        raise ValueError('Invalid host report')
    report = text.removesuffix('\n')
    lines = report.split('\n')
    if len(lines) != len(FIELDS):
        raise ValueError('Invalid host report')
    for line, (key, pattern) in zip(lines, FIELDS.items()):
        name, _, value = line.partition('=')
        if name != key or not valid(pattern, value):
            raise ValueError('Invalid host report')
    return report


def run(*args, timeout=2):
    try:
        return subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True,
                              env={'PATH': os.defpath, 'LC_ALL': 'C', 'TZ': 'UTC'},
                              timeout=timeout)
    except (OSError, subprocess.TimeoutExpired):
        return None


def query(*args, timeout=2):
    result = run(*args, timeout=timeout)
    if result is None or result.returncode:
        return ''
    return result.stdout.decode(errors='replace').removesuffix('\n')


def release_available():
    result = run('dnf', 'check-release-update', timeout=8)
    if result is None or result.returncode not in (0, 100):
        return UNKNOWN
    output = (result.stdout + b'\n' + result.stderr).decode(errors='replace')
    if ('A newer release of "Amazon Linux" is available.' in output
            or 'A new version of "Amazon Linux" is available!' in output
            or re.search(r'^ *Version 20[0-9]{2}\.[0-9]+\.[0-9]+:', output, re.M)):
        return 'yes'
    if result.returncode == 0 and (
            not output.strip() or re.search(r'^\s*No (newer releases?|release updates?)\b', output, re.M)):
        return 'no'
    return UNKNOWN


def read_proc(name):
    try:
        return Path('/proc/' + name).read_text(encoding='ascii')
    except (OSError, UnicodeError):
        return ''


def utc(text, fmt='%a %Y-%m-%d %H:%M:%S UTC'):
    try:
        return datetime.strptime(text, fmt).isoformat() + 'Z'
    except ValueError:
        return UNKNOWN


def properties(unit, names):
    output = query('systemctl', 'show', '--no-pager', '--property=LoadState,' + names, unit)
    values = dict(line.split('=', 1) for line in output.split('\n') if '=' in line)
    return values if values.get('LoadState') == 'loaded' else {}


def hook_linked():
    try:
        link = Path('/etc/letsencrypt/renewal-hooks/deploy/foundry.sh')
        return 'yes' if str(link.readlink()) == DEPLOY and Path(DEPLOY).is_file() else 'no'
    except OSError as error:
        return 'no' if error.errno in (errno.ENOENT, errno.EINVAL) else UNKNOWN


def disk_percent(mount):
    output = query('df', '--output=pcent,target', '--', mount)
    match = re.fullmatch(r'[^\n]+\n *([0-9]+)% +' + mount, output)
    return match[1] if match else UNKNOWN


def file_hash(path):
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, 'rb') as source:
            if not stat.S_ISREG(os.fstat(fd).st_mode):
                return UNKNOWN
            digest = hashlib.sha256()
            while chunk := source.read(65536):
                digest.update(chunk)
            return digest.hexdigest()
    except OSError:
        return UNKNOWN


def status():
    output = query('curl', '-q', '--noproxy', '*', '--silent', '--max-time', '2',
                   '--max-filesize', '65536', '--write-out', '\n%{http_code}',
                   'http://127.0.0.1:30000/api/status', timeout=3)
    body, _, code = output.rpartition('\n')
    if code != '200' or len(body) > 65536:
        return {}
    try:
        data = json.loads(body)
    except (ValueError, RecursionError):
        return {}
    return data if isinstance(data, dict) else {}


def collect():
    facts = {}
    for service in ('foundry', 'nginx'):
        unit = properties(service + '.service', 'ActiveState,NRestarts,ExecMainStartTimestamp')
        facts[service + '_state'] = unit.get('ActiveState')
        facts[service + '_restarts'] = unit.get('NRestarts')
        if unit.get('ActiveState') in ('active', 'reloading'):
            facts[service + '_started_utc'] = utc(unit.get('ExecMainStartTimestamp', ''))

    timer = properties('certbot-renew.timer', 'Persistent,LastTriggerUSec,NextElapseUSecRealtime')
    facts['renew_persistent'] = timer.get('Persistent')
    facts['renew_last_utc'] = utc(timer.get('LastTriggerUSec', ''))
    facts['renew_next_utc'] = utc(timer.get('NextElapseUSecRealtime', ''))
    facts['deploy_hook_linked'] = hook_linked()
    certificate = query('openssl', 'x509', '-noout', '-enddate', '-in',
                        '/etc/letsencrypt/live/foundry.craigdevjohnson.com/fullchain.pem')
    facts['certificate_expires_utc'] = utc(certificate, 'notAfter=%b %d %H:%M:%S %Y GMT')

    facts['root_used_percent'] = disk_percent('/')
    facts['foundry_used_percent'] = disk_percent('/foundry')
    if facts['foundry_used_percent'] != UNKNOWN:
        backups = '/foundry/foundrydata/Backups'
        size = query('du', '-s', '-B1', '--', backups, timeout=4)
        amount, _, directory = size.partition('\t')
        if directory == backups:
            facts['backups_bytes'] = amount

    memory = dict(re.findall(r'^([A-Za-z]+): +([0-9]{1,20}) kB$', read_proc('meminfo'), re.M))
    for name, total, free in (('memory', 'MemTotal', 'MemAvailable'),
                              ('swap', 'SwapTotal', 'SwapFree')):
        facts[name + '_total_kib'] = memory.get(total)
        if total in memory and free in memory:
            facts[name + '_used_kib'] = str(int(memory[total]) - int(memory[free]))
    oom = re.search(r'^oom_kill ([0-9]+)$', read_proc('vmstat'), re.M)
    if oom:
        facts['oom_kills'] = oom[1]

    node = re.fullmatch(r'v([0-9]+)\.[0-9]+\.[0-9]+', query('node-24', '--version'))
    if node:
        facts['node_major'] = node[1]
    api = status()
    if isinstance(api.get('active'), bool):
        facts['foundry_active'] = 'true' if api['active'] else 'false'
    facts['foundry_version'] = api.get('version')
    facts['system_version'] = api.get('systemVersion')
    host = read_proc('uptime').partition(' ')[0]
    ms = api.get('uptime')
    if re.fullmatch(r'[0-9]{1,12}(?:\.[0-9]{1,6})?', host) and type(ms) in (int, float):
        seconds = Decimal(host)
        if 0 <= ms <= seconds * 1000:
            facts['boot_to_foundry_seconds'] = str(int(seconds - Decimal(str(ms)) / 1000))

    facts['release_update_available'] = release_available()
    for key, filename in FILES.items():
        facts[key] = file_hash(Path(filename))

    for key, pattern in FIELDS.items():
        value = facts.get(key)
        print(f'{key}={value if valid(pattern, value) else UNKNOWN}')


if __name__ == '__main__':
    collect()
