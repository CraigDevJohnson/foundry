"""Exercise task ci without putting sample secrets in the checkout or logs."""
from pathlib import Path
import shutil
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[1]


def check(directory, rule, value):
    result = subprocess.run(['task', 'ci'], cwd=directory, capture_output=True, text=True)
    output = result.stdout + result.stderr
    if not result.returncode or rule not in output or 'REDACTED' not in output or value in output:
        raise SystemExit(f'task ci must reject and redact the synthetic {rule}')


with tempfile.TemporaryDirectory() as tmp:
    directory = Path(tmp)
    for name in ('Taskfile.yml', '.gitleaks-version'):
        shutil.copy(ROOT / name, directory)
    subprocess.run(['git', 'init', '--quiet'], cwd=directory, check=True)
    sample = directory / 'notes.txt'
    key = 'AKIA' + 'P6ZTM4NH6BQPU47J'
    sample.write_text(f'aws_access_key_id = {key}\n')
    check(directory, 'aws-access-token', key)

    # The index can hold a secret even after the working copy is clean.
    body = 'c3ludGhldGljLW9ubHkt' * 8
    sample.write_text(f'-----BEGIN PRIVATE KEY-----\n{body}\n-----END PRIVATE KEY-----\n')
    subprocess.run(['git', 'add', sample.name], cwd=directory, check=True)
    sample.unlink()
    check(directory, 'private-key', body)
