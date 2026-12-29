#!/usr/bin/env python3
"""The stand-ins a verify-foundry run drives the controller against.

`control-foundry launch` starts this file; nothing else should. On loopback
ports the operating system picks, it serves:

- one endpoint for EC2, Systems Manager and S3. It answers only the calls the
  controller's role may make (docs/status-api.md) and refuses every other
  one. It also refuses to proxy anything, and records the attempt, so the
  controller can reach nothing outside this computer. party.py holds the
  bucket of party exports;
- Foundry's join page over HTTPS, with a certificate made for this run;
- the Lambda Runtime API, so the same binary runs as it does on Lambda;
- a control interface for control-foundry: it sets what the stand-in host
  looks like and reads what the controller asked for.

It starts the two controllers too, and stops them when it stops, so no
controller outlives its run. A run nobody cleaned up reaches its time limit:
then this file stops and has control-foundry clean the run up. Python standard
library only, 3.9 or newer.
"""
import argparse
import collections
import datetime
import http.server
import io
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import ssl
import struct
import subprocess
import sys
import threading
import time
import urllib.parse
import uuid
from xml.sax.saxutils import escape

sys.dont_write_bytecode = True

import party

ACCOUNT = '123456789012'
REGION = 'us-west-2'
SITE_ROLE = 'arn:aws:iam::' + ACCOUNT + ':role/site-dev-server'
STOP_DOCUMENT = 'foundry-stop'
STOP_COMMAND_TAG = 'foundry:stop-command'
STOP_REQUESTED_TAG = 'foundry:stop-requested'
STOP_BY_TAG = 'foundry:stop-by'
IDLE_SINCE_TAG = 'foundry:idle-since'
# The tags the controller's role may write (infra/controller.tf).
CONTROLLER_TAGS = {STOP_COMMAND_TAG, STOP_REQUESTED_TAG, STOP_BY_TAG, IDLE_SINCE_TAG}
# The tags the host's sampler writes (infra/host.tf).
SAMPLER_TAGS = {'foundry:users', 'foundry:world'}
HOST_STATES = {'pending': 0, 'running': 16, 'shutting-down': 32, 'terminated': 48,
               'stopping': 64, 'stopped': 80}
AGENT_STATES = ('online', 'offline', 'absent')
JOIN_PAGE_MODES = ('up', 'down', 'bad-gateway', 'license', 'oversize', 'slow', 'untrusted')
COMMAND_STATUSES = ('Pending', 'InProgress', 'Delayed', 'Cancelling', 'Success', 'Failed',
                    'TimedOut', 'Cancelled', 'Unheard-of')
# What `world stop-command` can make the record of a command say it is about.
RECORD_FIELDS = {'document': 'DocumentName', 'command_id': 'CommandId', 'instance': 'InstanceId'}
OPERATIONS = ('DescribeInstances', 'StartInstances', 'CreateTags',
              'DescribeInstanceInformation', 'SendCommand', 'GetCommandInvocation') + party.OPERATIONS
# The probe reads at most 64 KiB of the join page (internal/status/http.go).
OVERSIZE_BYTES = 64 * 1024 + 1
# Longer than the 3 seconds each provider call and the probe get.
HANG_SECONDS = 8
LAMBDA_TIMEOUT_SECONDS = 10


def utc_now():
    return datetime.datetime.now(datetime.timezone.utc)


def rfc3339(moment):
    return moment.astimezone(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


class ControlError(Exception):
    """A request to the control interface that can't be carried out."""


class World:
    """What the stand-in host looks like to EC2 and Systems Manager, and the party exports S3 holds."""

    def __init__(self, instance_id):
        self.instance_id = instance_id
        self.reset()

    def reset(self):
        """A host stopped two hours after it last started, with no stop on
        record and no party export."""
        self.host = 'stopped'
        self.launched = utc_now() - datetime.timedelta(hours=2)
        self.tags = {'Name': 'foundry', 'project': 'foundry'}
        self.agent = 'online'
        self.join_page = 'up'
        self.commands = collections.OrderedDict()
        self.records = {}
        self.faults = {}
        self.deferred = None
        self.party = party.PartyBucket()

    def view(self):
        command = None
        if self.commands:
            command_id = next(reversed(self.commands))
            command = {'id': command_id, 'status': self.commands[command_id]}
        deferred = None
        if self.deferred:
            wanted = ','.join('%s=%s' % item for item in sorted((self.deferred.get('after_params') or {}).items()))
            deferred = '%s after the next %s' % (
                'host ' + self.deferred['state'] if self.deferred['op'] == 'host'
                else 'party ' + self.deferred['action'],
                self.deferred['after'] + (' with ' + wanted if wanted else ''))
        return {
            'instance_id': self.instance_id,
            'host': self.host,
            'launched': rfc3339(self.launched) if self.launched else None,
            'tags': dict(self.tags),
            'agent': self.agent,
            'join_page': self.join_page,
            'stop_command': command,
            'faults': dict(self.faults),
            'deferred': deferred,
            'party': self.party.view(),
        }

    def called(self, operation, params):
        """Apply a change that was set to follow the next such call: someone
        else changing the host or the export between two of the controller's
        calls."""
        if self.deferred and self.deferred['after'] == operation and all(
                str(params.get(key)) == value for key, value in (self.deferred.get('after_params') or {}).items()):
            change, self.deferred = dict(self.deferred, after=None), None
            self.change(change)

    def defer(self, request):
        """Keep a change that waits for a call. False when it waits for none."""
        if not request.get('after'):
            return False
        if request['after'] not in OPERATIONS:
            raise ControlError('--after takes one of: ' + ', '.join(OPERATIONS))
        self.deferred = dict(request)
        return True

    def change(self, request):
        op = request.get('op')
        if op == 'reset':
            self.reset()
        elif op == 'host':
            state = request.get('state')
            if state != 'absent' and state not in HOST_STATES:
                raise ControlError('host must be absent or one of: ' + ', '.join(HOST_STATES))
            if self.defer(request):
                return
            if request.get('no_launch_time'):
                self.launched = None
            elif request.get('launched_ago') is not None:
                self.launched = utc_now() - datetime.timedelta(seconds=float(request['launched_ago']))
            elif state in ('pending', 'running') and self.host not in ('pending', 'running'):
                # EC2 resets the launch time on every start.
                self.launched = utc_now()
            self.host = state
        elif op == 'agent':
            if request.get('value') not in AGENT_STATES:
                raise ControlError('agent must be one of: ' + ', '.join(AGENT_STATES))
            self.agent = request['value']
        elif op == 'join-page':
            if request.get('value') not in JOIN_PAGE_MODES:
                raise ControlError('join-page must be one of: ' + ', '.join(JOIN_PAGE_MODES))
            self.join_page = request['value']
        elif op == 'stop-command':
            self.change_stop_command(request)
        elif op == 'tag':
            if request.get('key') not in CONTROLLER_TAGS | SAMPLER_TAGS or not request.get('value'):
                raise ControlError('tag needs a stop, idle, user-count or world key and a value')
            self.tags[request['key']] = str(request['value'])
        elif op == 'idle-since':
            moment = utc_now() - datetime.timedelta(seconds=float(request['ago']))
            self.tags[IDLE_SINCE_TAG] = rfc3339(moment)
        elif op == 'party':
            self.party.check(request)
            if not self.defer(request):
                self.party.change(request)
        elif op == 'fault':
            operation, code = request.get('operation'), request.get('code')
            if operation not in OPERATIONS:
                raise ControlError('fault takes one of: ' + ', '.join(OPERATIONS))
            if code in (None, '', 'ok'):
                self.faults.pop(operation, None)
            else:
                self.faults[operation] = {'code': code, 'http': int(request.get('http') or 400)}
        else:
            raise ControlError('unknown world change: ' + repr(op))

    def change_stop_command(self, request):
        """Move the stop the controller sent to another status, as Systems Manager
        would report it, or forget it, as Systems Manager does when its history
        expires. requested_ago moves the time on the host's tag, to stand in
        for time passing."""
        if not self.commands:
            raise ControlError('no stop has been sent since the last world reset: POST /server/stop first')
        command_id = self.tags.get(STOP_COMMAND_TAG)
        if command_id not in self.commands:
            command_id = next(reversed(self.commands))
        status = request.get('status')
        if status == 'forget':
            self.commands[command_id] = 'forgotten'
        elif status in COMMAND_STATUSES:
            self.commands[command_id] = status
        else:
            raise ControlError('stop-command takes forget or one of: ' + ', '.join(COMMAND_STATUSES))
        self.records[command_id] = {field: request[name] for name, field in RECORD_FIELDS.items() if request.get(name)}
        if request.get('requested_ago') is not None:
            if STOP_REQUESTED_TAG not in self.tags:
                raise ControlError('the host has no ' + STOP_REQUESTED_TAG + ' tag to move')
            moment = utc_now() - datetime.timedelta(seconds=float(request['requested_ago']))
            self.tags[STOP_REQUESTED_TAG] = rfc3339(moment)


class App:
    """The run's shared state: the world, what was asked of it, and the queue of
    Lambda invocations."""

    def __init__(self, scratch, instance_id):
        self.scratch = scratch
        self.lock = threading.RLock()
        self.world = World(instance_id)
        self.calls = []
        self.join_requests = []
        self.blocked = []
        self.reset_call = 0
        # While control-foundry reads for itself (doctor, and the read behind
        # an expect), the calls that read causes are marked quiet: they set off
        # no world change that waits for a call, and expect does not count them.
        self.quiet_until = 0.0
        self.token = secrets.token_hex(16)
        self.stopping = threading.Event()
        # Lambda Runtime API state.
        self.invocations = threading.Condition()
        self.pending = collections.deque()
        self.results = {}
        self.polling = 0
        self.controllers = {}
        self.ports = {}
        self.started = utc_now()

    def quiet(self):
        return time.monotonic() < self.quiet_until

    def record_call(self, service, operation, params, http_status, outcome, quiet=False):
        with self.lock:
            record = {'seq': len(self.calls) + 1, 'time': rfc3339(utc_now()), 'service': service,
                      'operation': operation, 'params': params, 'http_status': http_status,
                      'outcome': outcome}
            if quiet:
                record['quiet'] = True
            self.calls.append(record)
            self.append('aws-calls.jsonl', record)

    def record_join(self, method, path, mode, outcome):
        with self.lock:
            record = {'seq': len(self.join_requests) + 1, 'time': rfc3339(utc_now()), 'method': method,
                      'path': path, 'mode': mode, 'outcome': outcome}
            self.join_requests.append(record)
            self.append('join-page.jsonl', record)

    def record_blocked(self, target):
        with self.lock:
            record = {'time': rfc3339(utc_now()), 'target': target}
            self.blocked.append(record)
            self.append('blocked.jsonl', record)

    def append(self, name, record):
        with open(self.scratch / 'logs' / name, 'a') as stream:
            stream.write(json.dumps(record, sort_keys=True) + '\n')

    def state(self):
        with self.lock:
            controllers = {name: {'pid': process.pid, 'exit_code': process.poll()}
                           for name, process in self.controllers.items()}
            return {'world': self.world.view(), 'ports': dict(self.ports), 'controllers': controllers,
                    'calls': len(self.calls), 'reset_call': self.reset_call,
                    'join_requests': len(self.join_requests), 'blocked': list(self.blocked),
                    'pid': os.getpid(), 'started': rfc3339(self.started)}


class QuietHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    @property
    def app(self):
        return self.server.app

    def log_message(self, format, *args):
        pass

    def read_body(self):
        """The request body, with chunked encoding and its trailers decoded: the
        Lambda runtime client sends its responses chunked."""
        self.trailers = {}
        if 'chunked' not in self.headers.get('Transfer-Encoding', '').lower():
            return self.rfile.read(int(self.headers.get('Content-Length') or 0))
        return self.read_chunks(self.rfile)

    def read_chunks(self, stream):
        chunks = []
        while True:
            size = int(stream.readline().split(b';', 1)[0].strip() or b'0', 16)
            if size == 0:
                break
            chunks.append(stream.read(size))
            stream.readline()
        while True:
            line = stream.readline()
            if line in (b'\r\n', b'\n', b''):
                break
            name, _, value = line.decode('latin-1').partition(':')
            self.trailers[name.strip().lower()] = value.strip()
        return b''.join(chunks)

    def reply(self, status, body=b'', content_type='application/json', headers=None):
        if isinstance(body, (dict, list)):
            body = (json.dumps(body, sort_keys=True) + '\n').encode()
        try:
            self.send_response(status)
            self.send_header('Content-Type', content_type)
            self.send_header('Content-Length', str(len(body)))
            for name, value in (headers or {}).items():
                self.send_header(name, value)
            self.end_headers()
            if self.command != 'HEAD':
                self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError, ssl.SSLError):
            # The caller gave up first, as the controller does at its time limits.
            self.close_connection = True


class AWSHandler(QuietHandler):
    """EC2 (Query protocol, XML answers), Systems Manager (JSON 1.1) and S3
    (REST, the bucket in the path) at one address, as AWS_ENDPOINT_URL points
    all three clients here. EC2 and Systems Manager take only POST /."""

    def do_POST(self):
        body = self.read_body()
        if not self.path.startswith('/'):
            return self.refuse_proxy(self.path)
        if self.path != '/':
            return self.answer_s3(body)
        target = self.headers.get('X-Amz-Target', '')
        if target.startswith('AmazonSSM.'):
            try:
                params = json.loads(body or b'{}')
            except ValueError:
                params = {}
            status, answer = self.answer('ssm', target.split('.', 1)[1], params)
            return self.reply(status, answer, 'application/x-amz-json-1.1')
        form = {key: values[0] for key, values in urllib.parse.parse_qs(body.decode(), keep_blank_values=True).items()}
        action = form.pop('Action', '')
        form.pop('Version', None)
        status, answer = self.answer('ec2', action, form)
        self.reply(status, answer.encode(), 'text/xml;charset=UTF-8')

    def do_CONNECT(self):
        self.refuse_proxy(self.path)

    def do_GET(self):
        body = self.read_body()
        if self.path.startswith('/'):
            return self.answer_s3(body)
        self.refuse_proxy(self.path)

    do_HEAD = do_PUT = do_DELETE = do_GET

    def answer_s3(self, body):
        if 'aws-chunked' in self.headers.get('Content-Encoding', ''):
            body = self.read_chunks(io.BytesIO(body))
        self.asked = party.Asked(self.command, self.path, self.headers, body)
        status, (content, headers) = self.answer('s3', self.asked.operation, self.asked.params)
        headers = dict(headers, **{'x-amz-request-id': uuid.uuid4().hex[:16].upper()})
        self.reply(status, content, headers.pop('Content-Type', 'application/xml'), headers)

    def refuse_proxy(self, target):
        """The controllers name this address as their proxy, so anything they
        send to another computer arrives here and stops here."""
        self.app.record_blocked(target)
        self.reply(403, {'refused': 'the verify-foundry stand-in proxies nothing'})

    def answer(self, service, operation, params):
        app = self.app
        with app.lock:
            quiet = app.quiet()
            fault = app.world.faults.get(operation)
            if fault and fault['code'] == 'hang':
                app.record_call(service, operation, params, 0,
                                'fault hang: no answer for %d seconds' % HANG_SECONDS, quiet)
            elif fault:
                status, code, message = fault['http'], fault['code'], 'fault set by control-foundry world fault'
                outcome = 'fault ' + code
            else:
                handler = getattr(self, service + '_' + operation, None)
                if handler is None:
                    # The controller's role allows no other call.
                    status, code = {'ec2': (403, 'UnauthorizedOperation'), 'ssm': (400, 'AccessDeniedException'),
                                    's3': (403, 'AccessDenied')}[service]
                    message, outcome = 'the controller role may not call ' + operation, 'refused ' + code
                else:
                    status, code, message, outcome = handler(app.world, params)
            if not quiet:
                app.world.called(operation, params)
        if fault and fault['code'] == 'hang':
            # The caller's own time limit is shorter, so it gives up on this call.
            time.sleep(HANG_SECONDS)
            return 500, self.error(service, 'InternalError', 'answered too late')
        app.record_call(service, operation, params, status, outcome, quiet)
        return status, code if message is None else self.error(service, code, message)

    @staticmethod
    def error(service, code, message):
        if service == 's3':
            return ('<?xml version="1.0" encoding="UTF-8"?>\n<Error><Code>%s</Code><Message>%s</Message></Error>'
                    % (escape(code), escape(message))).encode(), {}
        if service == 'ec2':
            return ('<?xml version="1.0" encoding="UTF-8"?>\n<Response><Errors><Error><Code>%s</Code>'
                    '<Message>%s</Message></Error></Errors><RequestID>%s</RequestID></Response>'
                    % (escape(code), escape(message), uuid.uuid4()))
        return {'__type': code, 'message': message}

    # Each handler returns (status, answer, None, outcome) or (status, code, message, outcome).

    def ec2_DescribeInstances(self, world, params):
        if world.host == 'absent' or params.get('InstanceId.1') != world.instance_id:
            return self.no_instance(params.get('InstanceId.1'))
        launched = ''
        if world.launched:
            launched = '<launchTime>%s</launchTime>' % world.launched.strftime('%Y-%m-%dT%H:%M:%S.000Z')
        tags = ''.join('<item><key>%s</key><value>%s</value></item>' % (escape(key), escape(value))
                       for key, value in sorted(world.tags.items()))
        answer = ('<?xml version="1.0" encoding="UTF-8"?>\n'
                  '<DescribeInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">'
                  '<requestId>%s</requestId><reservationSet><item>'
                  '<reservationId>r-0123456789abcdef0</reservationId><ownerId>%s</ownerId><groupSet/>'
                  '<instancesSet><item><instanceId>%s</instanceId>%s%s<tagSet>%s</tagSet></item></instancesSet>'
                  '</item></reservationSet></DescribeInstancesResponse>'
                  % (uuid.uuid4(), ACCOUNT, world.instance_id, self.state_xml('instanceState', world.host),
                     launched, tags))
        return 200, answer, None, 'host ' + world.host

    def ec2_StartInstances(self, world, params):
        if world.host == 'absent' or params.get('InstanceId.1') != world.instance_id:
            return self.no_instance(params.get('InstanceId.1'))
        previous = world.host
        if previous in ('stopping', 'shutting-down', 'terminated'):
            return (400, 'IncorrectInstanceState',
                    "The instance '%s' is not in a state from which it can be started." % world.instance_id,
                    'refused IncorrectInstanceState (host ' + previous + ')')
        if previous == 'stopped':
            world.host, world.launched = 'pending', utc_now()
        answer = ('<?xml version="1.0" encoding="UTF-8"?>\n'
                  '<StartInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">'
                  '<requestId>%s</requestId><instancesSet><item><instanceId>%s</instanceId>%s%s</item>'
                  '</instancesSet></StartInstancesResponse>'
                  % (uuid.uuid4(), world.instance_id, self.state_xml('currentState', world.host),
                     self.state_xml('previousState', previous)))
        return 200, answer, None, 'host %s -> %s' % (previous, world.host)

    def ec2_CreateTags(self, world, params):
        if world.host == 'absent' or params.get('ResourceId.1') != world.instance_id or 'ResourceId.2' in params:
            return self.no_instance(params.get('ResourceId.1'))
        tags = {}
        index = 1
        while 'Tag.%d.Key' % index in params:
            tags[params['Tag.%d.Key' % index]] = params.get('Tag.%d.Value' % index, '')
            index += 1
        if not tags or set(tags) - CONTROLLER_TAGS:
            return (403, 'UnauthorizedOperation',
                    'the controller role may write only ' + ', '.join(sorted(CONTROLLER_TAGS)),
                    'refused UnauthorizedOperation')
        world.tags.update(tags)
        answer = ('<?xml version="1.0" encoding="UTF-8"?>\n'
                  '<CreateTagsResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">'
                  '<requestId>%s</requestId><return>true</return></CreateTagsResponse>' % uuid.uuid4())
        return 200, answer, None, 'tags written'

    def ssm_DescribeInstanceInformation(self, world, params):
        records = []
        if world.agent != 'absent':
            records.append({'InstanceId': world.instance_id,
                            'PingStatus': 'Online' if world.agent == 'online' else 'ConnectionLost',
                            'LastPingDateTime': time.time() - (20 if world.agent == 'online' else 900),
                            'PlatformType': 'Linux', 'ResourceType': 'EC2Instance'})
        return 200, {'InstanceInformationList': records}, None, 'agent ' + world.agent

    def ssm_SendCommand(self, world, params):
        if params.get('DocumentName') != STOP_DOCUMENT or params.get('Parameters'):
            return (400, 'AccessDeniedException', 'the controller role may send only ' + STOP_DOCUMENT,
                    'refused AccessDeniedException')
        if params.get('InstanceIds') != [world.instance_id] or world.host != 'running' or world.agent != 'online':
            return (400, 'InvalidInstanceId', 'Instances not in a valid state for account ' + ACCOUNT,
                    'refused InvalidInstanceId (host %s, agent %s)' % (world.host, world.agent))
        command_id = str(uuid.uuid4())
        world.commands[command_id] = 'InProgress'
        now = time.time()
        answer = {'Command': {'CommandId': command_id, 'DocumentName': STOP_DOCUMENT,
                              'DocumentVersion': params.get('DocumentVersion', ''),
                              'Comment': params.get('Comment', ''), 'InstanceIds': [world.instance_id],
                              'RequestedDateTime': now, 'ExpiresAfter': now + 360, 'Status': 'Pending',
                              'StatusDetails': 'Pending', 'TimeoutSeconds': params.get('TimeoutSeconds', 3600)}}
        return 200, answer, None, 'command ' + command_id

    def ssm_GetCommandInvocation(self, world, params):
        status = world.commands.get(params.get('CommandId'))
        if status in (None, 'forgotten') or params.get('InstanceId') != world.instance_id:
            return 400, 'InvocationDoesNotExist', 'no such invocation', 'refused InvocationDoesNotExist'
        answer = {'CommandId': params['CommandId'], 'InstanceId': world.instance_id, 'DocumentName': STOP_DOCUMENT,
                  'DocumentVersion': '1', 'PluginName': 'aws:runShellScript', 'Status': status,
                  'StatusDetails': status, 'StandardOutputContent': '', 'StandardErrorContent': ''}
        answer.update(world.records.get(params['CommandId'], {}))
        return 200, answer, None, 'status ' + status

    def s3_ListObjectsV2(self, world, params):
        return world.party.list(self.asked)

    def s3_GetObject(self, world, params):
        return world.party.get(self.asked)

    s3_HeadObject = s3_GetObject

    def s3_PutObject(self, world, params):
        return world.party.put(self.asked)

    @staticmethod
    def no_instance(instance_id):
        return (400, 'InvalidInstanceID.NotFound', "The instance ID '%s' does not exist" % instance_id,
                'refused InvalidInstanceID.NotFound')

    @staticmethod
    def state_xml(element, state):
        return '<%s><code>%d</code><name>%s</name></%s>' % (element, HOST_STATES[state], state, element)


class JoinServer(http.server.ThreadingHTTPServer):
    """Foundry's join page. The mode decides each connection: which certificate
    it shows, or whether it is dropped before any is shown."""
    daemon_threads = True

    def get_request(self):
        connection, address = self.socket.accept()
        mode = self.app.world.join_page
        if mode == 'down':
            # Reset the connection: Foundry is not answering.
            connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack('ii', 1, 0))
            connection.close()
            self.app.record_join('-', '-', mode, 'connection reset')
            raise OSError('the join page is down')
        context = self.untrusted if mode == 'untrusted' else self.trusted
        return context.wrap_socket(connection, server_side=True, do_handshake_on_connect=False), address


class JoinHandler(QuietHandler):
    def setup(self):
        self.mode = self.app.world.join_page
        self.request.settimeout(15)
        try:
            self.request.do_handshake()
            self.shaken = True
        except (ssl.SSLError, OSError) as error:
            self.shaken = False
            self.app.record_join('-', '-', self.mode, 'TLS handshake refused by the caller: %s' % error)
        super().setup()

    def handle(self):
        if self.shaken:
            super().handle()

    def do_GET(self):
        mode = self.app.world.join_page
        # One request to a connection, so a change of mode holds for the next
        # probe instead of the controller reusing a connection made before it.
        self.close_connection = True
        headers = {'Connection': 'close'}
        if mode == 'bad-gateway':
            status, body = 502, b'<html>502 Bad Gateway</html>\n'
        elif mode == 'license' and self.path == '/join':
            status, body = 302, b''
            headers['Location'] = '/license'
        elif mode == 'oversize' and self.path == '/join':
            status, body = 200, b'x' * OVERSIZE_BYTES
        elif self.path == '/join' or (mode == 'license' and self.path == '/license'):
            status, body = 200, b'<html>verify-foundry stand-in for the join page</html>\n'
        else:
            status, body = 404, b'<html>not found</html>\n'
        if mode == 'slow':
            self.app.record_join(self.command, self.path, mode, 'no answer for %d seconds' % HANG_SECONDS)
            time.sleep(HANG_SECONDS)
        else:
            self.app.record_join(self.command, self.path, mode, str(status))
        self.reply(status, body, 'text/html; charset=utf-8', headers)

    do_HEAD = do_GET


class RuntimeHandler(QuietHandler):
    """The Lambda Runtime API (https://docs.aws.amazon.com/lambda/latest/dg/runtimes-api.html):
    the controller asks for the next invocation and posts its answer."""
    prefix = '/2018-06-01/runtime/'

    def do_GET(self):
        app = self.app
        if self.path != self.prefix + 'invocation/next':
            return self.reply(404, {'error': 'unknown runtime path'})
        with app.invocations:
            app.polling += 1
            app.invocations.notify_all()
            try:
                while not app.pending and not app.stopping.is_set():
                    app.invocations.wait(0.5)
                if app.stopping.is_set():
                    return self.reply(500, {'error': 'the stand-in is stopping'})
                invocation_id, event = app.pending.popleft()
            finally:
                app.polling -= 1
        deadline = int((time.time() + LAMBDA_TIMEOUT_SECONDS) * 1000)
        self.reply(200, event, 'application/json', {
            'Lambda-Runtime-Aws-Request-Id': invocation_id,
            'Lambda-Runtime-Deadline-Ms': str(deadline),
            'Lambda-Runtime-Invoked-Function-Arn':
                'arn:aws:lambda:%s:%s:function:foundry-dev-controller' % (REGION, ACCOUNT),
            'Lambda-Runtime-Trace-Id': 'Root=1-00000000-000000000000000000000000;Sampled=0',
        })

    def do_POST(self):
        app = self.app
        body = self.read_body()
        parts = self.path[len(self.prefix):].split('/') if self.path.startswith(self.prefix) else []
        if len(parts) != 3 or parts[0] != 'invocation' or parts[2] not in ('response', 'error'):
            return self.reply(404, {'error': 'unknown runtime path'})
        failed = parts[2] == 'error' or 'lambda-runtime-function-error-type' in self.trailers
        with app.invocations:
            app.results[parts[1]] = {'kind': 'error' if failed else 'response',
                                     'body': body.decode('utf-8', 'replace')}
            app.invocations.notify_all()
        self.reply(202, {'status': 'OK'})


class ControlHandler(QuietHandler):
    """What control-foundry talks to. Every request carries the run's token."""

    def allowed(self):
        if secrets.compare_digest(self.headers.get('X-Control-Token', ''), self.app.token):
            return True
        self.reply(403, {'error': 'missing or wrong control token'})
        return False

    def do_GET(self):
        if not self.allowed():
            return
        app = self.app
        url = urllib.parse.urlsplit(self.path)
        since = int(urllib.parse.parse_qs(url.query).get('since', ['0'])[0])
        if url.path == '/state':
            return self.reply(200, app.state())
        if url.path == '/calls':
            with app.lock:
                return self.reply(200, [call for call in app.calls if call['seq'] > since])
        if url.path == '/join-requests':
            with app.lock:
                return self.reply(200, [request for request in app.join_requests if request['seq'] > since])
        self.reply(404, {'error': 'unknown control path'})

    def do_POST(self):
        if not self.allowed():
            return
        app = self.app
        try:
            request = json.loads(self.read_body() or b'{}')
        except ValueError:
            return self.reply(400, {'error': 'the body is not JSON'})
        if self.path == '/world':
            try:
                with app.lock:
                    app.world.change(request)
                    if request.get('op') == 'reset':
                        app.reset_call = len(app.calls)
            except (ControlError, ValueError, TypeError) as error:
                return self.reply(400, {'error': str(error)})
            return self.reply(200, app.state())
        if self.path == '/quiet':
            # control-foundry opens this window around its own reads and closes
            # it with 0 seconds. The limit closes one that a killed helper left open.
            try:
                seconds = max(0.0, min(float(request.get('seconds') or 0), 60.0))
            except (TypeError, ValueError):
                return self.reply(400, {'error': 'seconds must be a number'})
            with app.lock:
                app.quiet_until = time.monotonic() + seconds
            return self.reply(200, {'quiet': seconds > 0})
        if self.path == '/invoke':
            return self.invoke(request)
        if self.path == '/shutdown':
            self.reply(200, {'stopping': True})
            app.stopping.set()
            return
        self.reply(404, {'error': 'unknown control path'})

    def invoke(self, request):
        """Hand one event to the controller on Lambda and wait for its answer."""
        app = self.app
        invocation = (str(uuid.uuid4()), json.dumps(request.get('event')).encode())
        invocation_id = invocation[0]
        deadline = time.monotonic() + LAMBDA_TIMEOUT_SECONDS + 5
        with app.invocations:
            app.pending.append(invocation)
            app.invocations.notify_all()
            while invocation_id not in app.results:
                left = deadline - time.monotonic()
                if left <= 0 or app.stopping.is_set():
                    if invocation in app.pending:
                        app.pending.remove(invocation)
                    return self.reply(504, {'error': 'The controller on Lambda did not answer in time. '
                                                     'Run: control-foundry doctor'})
                app.invocations.wait(min(left, 0.5))
            result = app.results.pop(invocation_id)
        self.reply(200, {'invocation_id': invocation_id, 'result': result})


def serve(app, handler, server_class=http.server.ThreadingHTTPServer):
    server = server_class(('127.0.0.1', 0), handler)
    server.daemon_threads = True
    server.app = app
    return server


def free_port():
    with socket.socket() as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


def controller_environment(args, app, extra):
    """Only what the controller needs: nothing of the caller's AWS setup, home
    folder or trust store reaches it, and its one way out is the stand-in."""
    aws = 'http://127.0.0.1:%d' % app.ports['aws']
    environment = {
        'PATH': '/usr/bin:/bin',
        'HOME': str(args.scratch / 'home'),
        'FOUNDRY_AWS_REGION': REGION,
        'FOUNDRY_INSTANCE_ID': args.instance_id,
        'FOUNDRY_HTTPS_URL': 'https://127.0.0.1:%d/join' % app.ports['join'],
        'FOUNDRY_PARTY_BUCKET': party.BUCKET,
        'AWS_ENDPOINT_URL': aws,
        'AWS_IGNORE_CONFIGURED_ENDPOINT_URLS': 'false',
        'AWS_ACCESS_KEY_ID': 'standin',
        'AWS_SECRET_ACCESS_KEY': 'standin',
        'AWS_CONFIG_FILE': str(args.scratch / 'aws' / 'config'),
        'AWS_SHARED_CREDENTIALS_FILE': str(args.scratch / 'aws' / 'credentials'),
        'AWS_EC2_METADATA_DISABLED': 'true',
        'SSL_CERT_FILE': str(args.cert),
        'SSL_CERT_DIR': str(args.scratch / 'tls' / 'no-certs'),
        'HTTPS_PROXY': aws,
        'HTTP_PROXY': aws,
        'NO_PROXY': '127.0.0.1,localhost',
    }
    environment.update(extra)
    return environment


def start_controller(args, app, name, extra):
    log = open(args.scratch / 'logs' / ('controller-%s.log' % name), 'ab')
    process = subprocess.Popen([str(args.binary)], env=controller_environment(args, app, extra),
                               stdin=subprocess.DEVNULL, stdout=log, stderr=log, cwd=str(args.scratch))
    app.controllers[name] = process
    return process


def start_local_controller(args, app):
    """The controller as `task run` serves it, on a free loopback port. A port
    taken between the check and the bind makes the controller exit, so try
    another."""
    for _ in range(5):
        port = free_port()
        process = start_controller(args, app, 'local', {'FOUNDRY_ADDR': '127.0.0.1:%d' % port})
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and process.poll() is None:
            try:
                with socket.create_connection(('127.0.0.1', port), timeout=0.2):
                    app.ports['controller'] = port
                    return
            except OSError:
                time.sleep(0.05)
    raise RuntimeError('the controller did not start listening; read logs/controller-local.log')


def start_lambda_controller(args, app):
    """The same binary as Lambda runs it: it asks the Runtime API for work."""
    process = start_controller(args, app, 'lambda', {
        'AWS_LAMBDA_RUNTIME_API': '127.0.0.1:%d' % app.ports['runtime'],
        'AWS_LAMBDA_FUNCTION_NAME': 'foundry-dev-controller',
        'AWS_REGION': REGION,
        'FOUNDRY_SITE_ROLE_ARN': SITE_ROLE,
    })
    deadline = time.monotonic() + 10
    with app.invocations:
        while not app.polling:
            if time.monotonic() >= deadline or process.poll() is not None:
                raise RuntimeError('the controller did not ask the Runtime API for work; '
                                   'read logs/controller-lambda.log')
            app.invocations.wait(0.1)


def stop_controllers(app):
    for process in app.controllers.values():
        if process.poll() is None:
            process.terminate()
    for process in app.controllers.values():
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('--scratch', type=Path, required=True)
    parser.add_argument('--binary', type=Path, required=True)
    parser.add_argument('--instance-id', required=True)
    parser.add_argument('--cert', type=Path, required=True)
    parser.add_argument('--key', type=Path, required=True)
    parser.add_argument('--untrusted-cert', type=Path, required=True)
    parser.add_argument('--untrusted-key', type=Path, required=True)
    parser.add_argument('--ttl-seconds', type=float, required=True)
    parser.add_argument('--run-id', required=True)
    parser.add_argument('--helper', type=Path, required=True,
                        help='control-foundry, which cleans the run up when it reaches its time limit')
    args = parser.parse_args()

    app = App(args.scratch, args.instance_id)
    signal.signal(signal.SIGTERM, lambda *_: app.stopping.set())
    signal.signal(signal.SIGINT, lambda *_: app.stopping.set())

    servers = {'aws': serve(app, AWSHandler), 'join': serve(app, JoinHandler, JoinServer),
               'runtime': serve(app, RuntimeHandler), 'control': serve(app, ControlHandler)}
    for name, (cert, key) in (('trusted', (args.cert, args.key)),
                              ('untrusted', (args.untrusted_cert, args.untrusted_key))):
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(str(cert), str(key))
        setattr(servers['join'], name, context)
    for name, server in servers.items():
        app.ports[name] = server.server_address[1]
        threading.Thread(target=server.serve_forever, name=name, daemon=True).start()

    status, expired = 0, False
    try:
        start_local_controller(args, app)
        start_lambda_controller(args, app)
        ready = dict(app.state(), token=app.token)
        partial = args.scratch / 'standin.json.partial'
        partial.write_text(json.dumps(ready, indent=2, sort_keys=True) + '\n')
        partial.chmod(0o600)
        partial.rename(args.scratch / 'standin.json')
        deadline = time.monotonic() + args.ttl_seconds
        while not app.stopping.wait(1):
            if time.monotonic() >= deadline:
                print('the run reached its time limit and cleans itself up', file=sys.stderr, flush=True)
                expired = True
                break
    except Exception as error:  # Report any start failure where launch reads it.
        print('stand-in failed: %s' % error, file=sys.stderr, flush=True)
        status = 1
    finally:
        app.stopping.set()
        stop_controllers(app)
    if expired:
        # Nobody cleaned this run up, so it does it itself: control-foundry copies
        # the logs to the evidence, removes the scratch folder and marks the run
        # expired. It runs apart from this process, which it waits out.
        subprocess.Popen([sys.executable, str(args.helper), 'cleanup', '--run', args.run_id, '--time-limit'],
                         stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                         cwd='/', start_new_session=True)
    return status


if __name__ == '__main__':
    sys.exit(main())
