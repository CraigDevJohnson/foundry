"""The bucket of party exports, as S3 holds it for the controllers.

standin.py answers S3 from here, and control-foundry reads a portrait's
structure with it. Everything is invented and made in memory: the names, the
pictures and the exports. Python standard library only, 3.9 or newer.
"""
import base64
import datetime
import email.utils
import hashlib
import json
import re
import struct
import urllib.parse
from xml.sax.saxutils import escape
import zlib

BUCKET = 'foundry-party-123456789012'
CURRENT = 'exports/current/'
SMALL = 'exports/small/'
FOOTER_BYTES = 64 * 1024
PORTRAIT_SIZE = 384
MAX_COPY_BYTES = 100_000
# S3 may end a page before MaxKeys. This one does early, so three worlds take two pages.
PAGE_KEYS = 2
OPERATIONS = ('ListObjectsV2', 'GetObject', 'HeadObject', 'PutObject')
BROKEN = ('footer', 'lengths', 'portrait')
WORLD = re.compile(r'[a-z0-9][a-z0-9-]{0,63}')
EXPORT = re.compile(r'[A-Za-z0-9-]{1,40}')
SMALL_KEY = re.compile(r'exports/small/%s/%s/m(?:[1-9]|1[0-2])(?:c[1-4])?\.jpg' % (WORLD.pattern, EXPORT.pattern))
# In every original and every broken export. No answer or log line may hold it.
PRIVATE_TEXT = 'verify-foundry-private-text'

# The quarters of the square a portrait must be cropped to. What lies outside
# that square is another color.
COLORS = {'red': (220, 30, 30), 'green': (30, 180, 30), 'blue': (30, 30, 220), 'yellow': (220, 220, 30)}
OUTSIDE = (230, 30, 230)

MEMBERS = [
    {'id': 'm1', 'name': 'Brindle Oakhollow', 'summary': 'Level 5 dwarf cleric', 'portrait': True,
     'companions': [{'id': 'm1c1', 'name': 'Pebble', 'portrait': True}]},
    {'id': 'm2', 'name': 'Sella Marsh', 'portrait': False, 'companions': []},
    {'id': 'm3', 'name': 'Tamsin Reed', 'summary': 'Level 5 human wizard', 'portrait': True, 'companions': []},
]


def png_chunk(kind, data):
    return struct.pack('>I', len(data)) + kind + data + struct.pack('>I', zlib.crc32(kind + data))


def draw_portrait(index):
    """A PNG 300 wide and 500 high, or 500 wide and 300 high, in turn. The right
    crop, top centre or centre, shows four colors in quarters. Each index
    starts at another color, so one portrait can't pass for the next."""
    width, height = (300, 500) if index % 2 == 0 else (500, 300)
    left = (width - 300) // 2
    colors = list(COLORS.values())
    top_left, top_right, bottom_left, bottom_right = (bytes(colors[(index + turn) % 4]) for turn in range(4))
    side = bytes(OUTSIDE) * left
    top = b'\0' + side + top_left * 150 + top_right * 150 + side
    bottom = b'\0' + side + bottom_left * 150 + bottom_right * 150 + side
    beyond = b'\0' + bytes(OUTSIDE) * width
    rows = top * 150 + bottom * 150 + beyond * (height - 300)
    return (b'\x89PNG\r\n\x1a\n' + png_chunk(b'IHDR', struct.pack('>IIBBBBB', width, height, 8, 2, 0, 0, 0))
            + png_chunk(b'tEXt', b'Comment\0' + PRIVATE_TEXT.encode())
            + png_chunk(b'IDAT', zlib.compress(rows)) + png_chunk(b'IEND', b''))


def build_export(export, members=MEMBERS, broken=None):
    """One export object: the originals in member order, then the footer that
    says how long each is, padded with spaces to 64 KiB."""
    shown = [entry for member in members for entry in [member] + member['companions'] if entry['portrait']]
    originals = [draw_portrait(index) for index in range(len(shown))]
    if broken == 'portrait':
        originals[0] = PRIVATE_TEXT.encode()
    lengths = [len(original) for original in originals]
    if broken == 'lengths':
        lengths[0] += 1
    exported_at = datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    manifest = {'export': export, 'exported_at': exported_at, 'members': members}
    footer = json.dumps({'manifest': manifest, 'lengths': lengths}).encode()
    if broken == 'footer':
        footer = b'{"manifest": "' + PRIVATE_TEXT.encode()
    return b''.join(originals) + footer.ljust(FOOTER_BYTES)


def jpeg_facts(data):
    """The width, height and segment markers of a whole baseline JPEG with one
    scan. ValueError says what else the bytes are."""
    if not data.startswith(b'\xff\xd8'):
        raise ValueError('no JPEG signature')
    if not data.endswith(b'\xff\xd9'):
        raise ValueError('no JPEG end marker')
    position, size, markers = 2, None, []
    while position + 4 <= len(data) and data[position] == 0xff:
        marker, length = data[position + 1], struct.unpack('>H', data[position + 2:position + 4])[0]
        markers.append(marker)
        if marker == 0xc0 and length >= 8:
            size = struct.unpack('>HH', data[position + 5:position + 9])
        position += 2 + length
        if marker == 0xda:
            if size is None:
                raise ValueError('no baseline frame before the scan')
            if re.search(b'\xff[^\0]', data[position:-2]):
                raise ValueError('more than one scan, or bytes after the picture')
            return {'width': size[1], 'height': size[0], 'markers': markers}
    raise ValueError('no JPEG scan')


def metadata(facts):
    """The segments of a JPEG that are not needed to draw it."""
    return ['0x%02x' % marker for marker in facts['markers'] if marker not in (0xdb, 0xc0, 0xc4, 0xda)]


class Asked:
    """One S3 request with the bucket in its path, as AWS_ENDPOINT_URL makes the SDK send it."""

    def __init__(self, method, target, headers, body):
        path, _, query = target.partition('?')
        bucket, _, key = path.lstrip('/').partition('/')
        self.bucket, self.key = urllib.parse.unquote(bucket), urllib.parse.unquote(key)
        self.query = {name: values[0] for name, values
                      in urllib.parse.parse_qs(query, keep_blank_values=True).items() if name != 'x-id'}
        self.headers, self.body = headers, body
        self.operation = self.name(method)
        self.params = {'Bucket': self.bucket}
        if self.key:
            self.params['Key'] = self.key
        for name, parameter in (('prefix', 'Prefix'), ('max-keys', 'MaxKeys'),
                                ('continuation-token', 'ContinuationToken')):
            if name in self.query:
                self.params[parameter] = self.query[name]
        for header in ('Range', 'If-Match', 'Content-Type'):
            if headers.get(header):
                self.params[header.replace('-', '')] = headers[header]
        if method == 'PUT':
            self.params['ContentLength'] = len(body)

    def name(self, method):
        """The operation, or for one the controllers have no use for, a name that says what was asked."""
        if method == 'GET' and self.bucket and not self.key and self.query.get('list-type') == '2':
            return 'ListObjectsV2'
        if self.key and not self.query:
            if method == 'PUT' and self.headers.get('x-amz-copy-source'):
                return 'CopyObject'
            if method in ('GET', 'HEAD', 'PUT', 'DELETE'):
                return method.capitalize() + 'Object'
        if method == 'GET' and not self.bucket:
            return 'ListBuckets'
        return ' '.join(['S3', method] + sorted(self.query))


def refused(status, code, message):
    return status, code, message, 'refused %s: %s' % (code, message)


class PartyBucket:
    """What the bucket holds. Each answer is (status, (body, headers), None,
    outcome) or (status, code, message, outcome), as AWSHandler expects."""

    def __init__(self):
        self.objects = {}
        self.missing_key = 403

    def exports(self):
        return {key[len(CURRENT):]: stored['export'] for key, stored in sorted(self.objects.items())
                if key.startswith(CURRENT)}

    def small_copies(self):
        return [key for key in self.objects if key.startswith(SMALL)]

    def view(self):
        return {'exports': self.exports(), 'small_copies': len(self.small_copies()), 'missing_key': self.missing_key}

    def store(self, key, body, content_type, **more):
        self.objects[key] = dict(more, body=body, content_type=content_type,
                                 etag='"%s-1"' % hashlib.sha256(body).hexdigest()[:32],
                                 modified=datetime.datetime.now(datetime.timezone.utc))

    def check(self, request):
        """ValueError unless the change can be made. A change that waits for a call is checked first."""
        action = request.get('action')
        if action in ('export', 'remove') and not WORLD.fullmatch(request.get('world') or ''):
            raise ValueError('a world is 1 to 64 lowercase letters, digits and hyphens')
        if action == 'export' and not EXPORT.fullmatch(request.get('export') or ''):
            raise ValueError('an export ID is 1 to 40 letters, digits and hyphens')
        if action == 'export' and request.get('broken') not in (None,) + BROKEN:
            raise ValueError('an export can be broken in: ' + ', '.join(BROKEN))
        if action == 'missing-key' and request.get('status') not in (403, 404):
            raise ValueError('missing-key takes 403 or 404')
        if action not in ('export', 'remove', 'spoil-copies', 'missing-key'):
            raise ValueError('unknown party change: %r' % action)
        if action == 'remove' and CURRENT + request['world'] not in self.objects:
            raise ValueError('no export of %s to remove' % request['world'])
        if action == 'spoil-copies' and not self.small_copies():
            raise ValueError('the controller has kept no small copy since the last world reset')

    def change(self, request):
        self.check(request)
        action = request['action']
        if action == 'export':
            members = [] if request.get('empty') else MEMBERS
            self.store(CURRENT + request['world'], build_export(request['export'], members, request.get('broken')),
                       'application/octet-stream', export=request['export'])
        elif action == 'remove':
            del self.objects[CURRENT + request['world']]
        elif action == 'spoil-copies':
            comment = PRIVATE_TEXT.encode()
            segment = b'\xff\xfe' + struct.pack('>H', len(comment) + 2) + comment
            for key in self.small_copies():
                body = self.objects[key]['body']
                self.store(key, body[:2] + segment + body[2:], 'image/jpeg')
        else:
            self.missing_key = request['status']

    def unsupported(self, asked, parameters=()):
        """A refusal of what the role may not reach or this file does not model, or None."""
        if asked.bucket != BUCKET:
            return refused(403, 'AccessDenied', 'the controller role may use only its party bucket')
        for name in ('If-None-Match', 'If-Modified-Since', 'If-Unmodified-Since'):
            if asked.headers.get(name):
                return refused(501, 'NotImplemented', 'the stand-in does not model ' + name)
        for name in sorted(set(asked.query) - set(parameters)):
            return refused(501, 'NotImplemented', 'the stand-in does not model ' + name)
        return None

    def list(self, asked):
        refusal = self.unsupported(asked, ('list-type', 'prefix', 'max-keys', 'continuation-token'))
        if refusal:
            return refusal
        prefix = asked.query.get('prefix', '')
        if not prefix.startswith('exports/'):
            return refused(403, 'AccessDenied', 'the controller role may list only exports/')
        most = asked.query.get('max-keys', '1000')
        if not most.isdigit() or int(most) < 1:
            return refused(400, 'InvalidArgument', 'max-keys must be 1 or more here')
        token = asked.query.get('continuation-token')
        if token is not None and token[::-1] not in self.objects:
            return refused(400, 'InvalidArgument', 'the continuation token is not one this listing gave')
        keys = sorted(key for key in self.objects if key.startswith(prefix) and (token is None or key > token[::-1]))
        page = keys[:min(int(most), PAGE_KEYS)]
        contents = ''.join(
            '<Contents><Key>%s</Key><LastModified>%s</LastModified><ETag>%s</ETag><Size>%d</Size>'
            '<StorageClass>STANDARD</StorageClass></Contents>'
            % (escape(key), self.objects[key]['modified'].strftime('%Y-%m-%dT%H:%M:%S.000Z'),
               escape(self.objects[key]['etag']), len(self.objects[key]['body'])) for key in page)
        more = len(keys) > len(page)
        # The last key, reversed: a client has to hand it back as it got it.
        following = '<NextContinuationToken>%s</NextContinuationToken>' % escape(page[-1][::-1]) if more else ''
        answer = ('<?xml version="1.0" encoding="UTF-8"?>\n'
                  '<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>%s</Name><Prefix>%s</Prefix>'
                  '<KeyCount>%d</KeyCount><MaxKeys>%s</MaxKeys><IsTruncated>%s</IsTruncated>%s%s</ListBucketResult>'
                  % (BUCKET, escape(prefix), len(page), most, str(more).lower(), following, contents))
        return (200, (answer.encode(), {'Content-Type': 'application/xml'}), None,
                '%d keys%s' % (len(page), ', more to come' if more else ''))

    def get(self, asked):
        """GetObject, and HeadObject: the caller leaves the body out."""
        refusal = self.unsupported(asked)
        if refusal:
            return refusal
        if not asked.key.startswith('exports/'):
            return refused(403, 'AccessDenied', 'the controller role may read only exports/')
        stored = self.objects.get(asked.key)
        wanted = asked.headers.get('If-Match')
        if wanted:
            asked.params['IfMatch'] = 'current' if stored and wanted in ('*', stored['etag']) else 'stale'
        if stored is None:
            code = 'AccessDenied' if self.missing_key == 403 else 'NoSuchKey'
            return self.missing_key, code, 'no such object', 'no such object, answered as ' + code
        if asked.params.get('IfMatch') == 'stale':
            return 412, 'PreconditionFailed', 'the object is another one now', 'refused PreconditionFailed'
        body, status = stored['body'], 200
        headers = {'Content-Type': stored['content_type'], 'ETag': stored['etag'], 'Accept-Ranges': 'bytes',
                   'Last-Modified': email.utils.format_datetime(stored['modified'], usegmt=True)}
        span = re.fullmatch(r'bytes=(\d*)-(\d*)', asked.headers.get('Range') or '')
        if span and any(span.groups()):
            size = len(body)
            first = int(span[1]) if span[1] else max(size - int(span[2]), 0)
            last = min(int(span[2]), size - 1) if span[1] and span[2] else size - 1
            if first > last:
                return refused(416, 'InvalidRange', 'the range is outside the object')
            body, status = body[first:last + 1], 206
            headers['Content-Range'] = 'bytes %d-%d/%d' % (first, last, size)
        elif stored.get('crc32') and asked.headers.get('x-amz-checksum-mode', '').upper() == 'ENABLED':
            headers['x-amz-checksum-crc32'] = stored['crc32']
        return status, (body, headers), None, '%d bytes' % len(body)

    def put(self, asked):
        """Only what the role may write and the contract allows: a small portrait."""
        refusal = self.unsupported(asked)
        if refusal:
            return refusal
        if not asked.key.startswith(SMALL):
            return refused(403, 'AccessDenied', 'the controller role may write only ' + SMALL)
        if not SMALL_KEY.fullmatch(asked.key) or asked.headers.get('Content-Type') != 'image/jpeg':
            return refused(400, 'InvalidRequest', 'not the key and content type of a small copy')
        checksum = base64.b64encode(struct.pack('>I', zlib.crc32(asked.body))).decode()
        if asked.headers.get('x-amz-checksum-crc32', checksum) != checksum:
            return refused(400, 'BadDigest', 'the CRC32 is not that of the body')
        try:
            facts = jpeg_facts(asked.body)
        except ValueError as error:
            return refused(400, 'InvalidRequest', 'not a small JPEG: %s' % error)
        if (len(asked.body) > MAX_COPY_BYTES or (facts['width'], facts['height']) != (PORTRAIT_SIZE, PORTRAIT_SIZE)
                or metadata(facts)):
            return refused(400, 'InvalidRequest', 'not a small JPEG: %d bytes, %d by %d, metadata %s' % (
                len(asked.body), facts['width'], facts['height'], ', '.join(metadata(facts)) or 'none'))
        self.store(asked.key, asked.body, 'image/jpeg', crc32=checksum)
        return 200, (b'', {'ETag': self.objects[asked.key]['etag']}), None, 'small copy kept'
