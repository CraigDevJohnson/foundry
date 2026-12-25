#!/usr/bin/python3

from http.client import HTTPResponse
import json
import math
import os
import re
import socket
import subprocess
import sys
import time


MAX_BYTES = 64 * 1024
MAX_USERS = (1 << 53) - 1
UNKNOWN = 'unknown'


class StatusSocket(socket.socket):
    # A fixed socket timeout restarts with each read. HTTPResponse reads
    # headers and chunks through the socket's buffered file (recv_into).
    def __init__(self):
        super().__init__(socket.AF_INET, socket.SOCK_STREAM)
        self.deadline = time.monotonic() + 2
        self.remaining = MAX_BYTES + 16 * 1024
        self.settimeout(2)

    def bound_timeout(self):
        left = self.deadline - time.monotonic()
        if left <= 0:
            raise TimeoutError
        self.settimeout(left)

    def recv_into(self, buffer, *args):
        self.bound_timeout()
        received = super().recv_into(buffer, *args)
        self.remaining -= received
        if self.remaining < 0:
            raise ValueError
        return received


def read_status():
    with StatusSocket() as sock:
        sock.connect(('127.0.0.1', 30000))
        sock.bound_timeout()
        # Ask for HTTP/1.0 so a response never needs chunked decoding.
        # Python 3.9 accepts a missing final chunk delimiter.
        sock.sendall(b'GET /api/status HTTP/1.0\r\nHost: 127.0.0.1:30000\r\nConnection: close\r\n\r\n')
        with HTTPResponse(sock) as response:
            response.begin()
            if response.status != 200 or response.headers.defects or 'Transfer-Encoding' in response.headers:
                raise ValueError
            length = response.getheader('Content-Length')
            if length is not None:
                length = length.strip(' \t')
                if not length.isdecimal() or int(length) > MAX_BYTES:
                    raise ValueError
            body = response.read(MAX_BYTES + 1)
            if time.monotonic() >= sock.deadline or len(body) > MAX_BYTES or response.length:
                raise ValueError
            return body.decode('utf-8')


def unique_object(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError
    return obj


def integer(token):
    if token == '-0' or len(token) > 100:
        raise ValueError
    return int(token)


def check_values(value):
    if isinstance(value, dict):
        for key, item in value.items():
            check_values(key)
            check_values(item)
    elif isinstance(value, list):
        for item in value:
            check_values(item)
    elif isinstance(value, str) and re.search(r'[\x00-\x1f\x7f-\x9f\ud800-\udfff]', value):
        raise ValueError
    elif isinstance(value, float) and not math.isfinite(value):
        raise ValueError


# The connected count and the open world's ID, each None when it can't tell.
# The ID is empty when Foundry answered that it has no world open.
def users_and_world():
    try:
        data = json.loads(read_status(), object_pairs_hook=unique_object, parse_int=integer)
        check_values(data)
        if not isinstance(data, dict):
            return None, None
        if data.get('active') is False:
            return None, ''
        if data.get('active') is not True:
            return None, None
        users, world = data.get('users'), data.get('world')
        if type(users) is not int or not 0 <= users <= MAX_USERS:
            users = None
        if not isinstance(world, str) or not re.fullmatch('[a-z0-9][a-z0-9-]{0,63}', world):
            world = None
        return users, world
    except Exception:
        # Transport and parser errors can include private response data.
        return None, None


def remember(busy):
    # systemd never runs two samples at once, so the new file's name can be fixed.
    try:
        path = os.environ['RUNTIME_DIRECTORY'] + '/last-busy'
        with open(path + '.new', 'w', encoding='ascii') as state:
            state.write(str(busy))
        os.replace(path + '.new', path)
    except Exception:
        pass


def remembered(timestamp):
    try:
        path = os.environ['RUNTIME_DIRECTORY'] + '/last-busy'
        with open(path, encoding='ascii') as state:
            text = state.read(20)
        if re.fullmatch('[1-9][0-9]{0,18}', text) and int(text) <= timestamp:
            return int(text)
        # A time after this sample is from a clock that has since been set
        # back. Left in place, it would count as a visit once the clock passed it.
        os.unlink(path)
    except Exception:
        pass
    return None


def sample():
    timestamp = int(time.time())
    users, world = users_and_world() if timestamp > 0 else (None, None)
    if users:
        remember(timestamp)
    busy = timestamp if users else remembered(timestamp)
    value = UNKNOWN if users is None else f'{timestamp}:{users}'
    return {
        'foundry:users': value if busy is None else f'{value}:{busy}',
        'foundry:world': UNKNOWN if world is None else f'{timestamp}:{world}',
    }


def main():
    if len(sys.argv) != 2 or not re.fullmatch(r'i-(?:[0-9a-f]{8}|[0-9a-f]{17})', sys.argv[1]):
        return 2
    tags = [f'Key={key},Value={value}' for key, value in sample().items()]
    subprocess.run(
        ['/usr/bin/aws', 'ec2', 'create-tags', '--region', 'us-west-2',
         '--resources', sys.argv[1], '--tags', *tags],
        # The unit's dynamic user has no passwd entry, and the AWS CLI stops at
        # import when it can't find a home directory.
        env={'PATH': os.defpath, 'HOME': '/nonexistent', 'AWS_MAX_ATTEMPTS': '1', 'AWS_PAGER': ''},
        stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        timeout=5, check=True)
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except Exception:
        sys.exit(1)
