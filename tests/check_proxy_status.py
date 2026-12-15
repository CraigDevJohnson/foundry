import subprocess
import sys
import tempfile
import time
from pathlib import Path


def check_proxy(source, root):
    def server(name, port):
        start = f'cat >"${name}_conf" <<CONF\n'
        block = source.split(start)[1].split('\nCONF\n')[0]
        return (block.replace(r'\$', '$').replace('$hostname', 'localhost')
                .replace('$lineage/', '').replace('$webroot', str(root))
                .replace(f'listen {port}', f'listen unix:{root}/{name}.sock')
                .replace('http://127.0.0.1:30000', f'http://unix:{root}/app.sock'))

    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                    '-subj', '/CN=localhost', '-keyout', 'privkey.pem', '-out', 'fullchain.pem'],
                   cwd=root, stderr=subprocess.DEVNULL, check=True)
    (root / 'nginx.conf').write_text(f"""
pid nginx.pid;
events {{}}
http {{
    access_log off;
    client_body_temp_path body;
    proxy_temp_path proxy;
    fastcgi_temp_path fastcgi;
    scgi_temp_path scgi;
    uwsgi_temp_path uwsgi;
    map $http_upgrade $connection_upgrade {{ default upgrade; '' close; }}
    server {{ listen unix:{root}/app.sock; return 200; }}
    {server('http', 80)}
    {server('https', 443)}
}}
""")
    proc = subprocess.Popen(['nginx', '-p', str(root), '-c', 'nginx.conf', '-e', 'stderr',
                             '-g', 'daemon off; master_process off;'], cwd=root)
    try:
        for _ in range(100):
            if proc.poll() is not None:
                sys.exit('nginx failed to start')
            if all((root / f'{name}.sock').exists() for name in ('app', 'http', 'https')):
                break
            time.sleep(0.02)
        else:
            sys.exit('nginx did not open the test sockets')
        for scheme in ('https', 'http'):
            for path in ('/join', '/api/status', '/api/status?check=1', '/api/status/',
                         '/API/STATUS', '/api//status', '/api/%73tatus'):
                result = subprocess.check_output(
                    ['curl', '-q', '--silent', '--show-error', '--noproxy', '*', '--max-time', '2',
                     '--unix-socket', f'{scheme}.sock', '--cacert', 'fullchain.pem',
                     '-o', '/dev/null', '-w', '%{http_code}', f'{scheme}://localhost{path}'],
                    cwd=root, text=True)
                expected = ('301' if scheme == 'http' else '200') if path == '/join' else '404'
                if result != expected:
                    sys.exit(f'{scheme} {path} returned {result}, expected {expected}')
    finally:
        proc.terminate()
        proc.wait(timeout=5)


if __name__ == '__main__':
    with tempfile.TemporaryDirectory(dir='/tmp') as directory:
        check_proxy((Path(sys.argv[1]) / 'foundry-proxy-setup.sh').read_text(), Path(directory))
