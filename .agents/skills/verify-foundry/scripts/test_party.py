"""Offline tests of the S3 stand-in and of the controller response checks.

A plain HTTP client asks the endpoint that the controllers' SDK asks. Needs
Python 3.9 or newer and Go. From the repository root:

  python3 .agents/skills/verify-foundry/scripts/test_party.py -v
"""
import base64
import datetime
import http.client
import importlib.machinery
import importlib.util
import json
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import threading
import types
import unittest
from unittest import mock
import urllib.parse
import xml.etree.ElementTree as ElementTree
import zlib

sys.dont_write_bytecode = True

import party
import standin

SCRIPTS = Path(__file__).resolve().parent
loader = importlib.machinery.SourceFileLoader('control_foundry', str(SCRIPTS / 'control-foundry'))
control = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
loader.exec_module(control)

CURRENT = 'exports/current/test-world'
SMALL = 'exports/small/test-world/test-1/m1.jpg'
SPACE = '{http://s3.amazonaws.com/doc/2006-03-01/}'
# Draws the square of the picture on standard input that starts at the given
# left and top, 384 by 384, as the controller has to.
RENDER = '''package main

import (
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"strconv"
)

func main() {
	src, err := png.Decode(os.Stdin)
	if err != nil {
		os.Exit(1)
	}
	left, _ := strconv.Atoi(os.Args[1])
	top, _ := strconv.Atoi(os.Args[2])
	dst := image.NewRGBA(image.Rect(0, 0, 384, 384))
	for y := range 384 {
		for x := range 384 {
			dst.Set(x, y, src.At(left+x*300/384, top+y*300/384))
		}
	}
	if err := jpeg.Encode(os.Stdout, dst, nil); err != nil {
		os.Exit(1)
	}
}
'''


class PartyTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        folder = tempfile.TemporaryDirectory()
        cls.addClassCleanup(folder.cleanup)
        cls.scratch = Path(folder.name)
        (cls.scratch / 'bin').mkdir()
        (cls.scratch / 'logs').mkdir()
        (cls.scratch / 'render.go').write_text(RENDER)
        subprocess.run(['go', 'build', '-o', str(cls.scratch / 'bin' / 'render'), str(cls.scratch / 'render.go')],
                       check=True)
        control.build_portrait_reader(types.SimpleNamespace(scratch=cls.scratch))

    def setUp(self):
        self.app = standin.App(self.scratch, 'i-0123456789abcdef0')
        self.server = standin.serve(self.app, standin.AWSHandler)
        threading.Thread(target=self.server.serve_forever, args=(0.01,), daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def ask(self, method, path, body=None, **headers):
        connection = http.client.HTTPConnection('127.0.0.1', self.server.server_address[1], timeout=20)
        try:
            connection.request(method, path, body, {name.replace('_', '-'): value for name, value in headers.items()})
            response = connection.getresponse()
            return response.status, response.headers, response.read()
        finally:
            connection.close()

    def object(self, method, key, body=None, **headers):
        return self.ask(method, '/%s/%s' % (party.BUCKET, key), body, **headers)

    def world(self, **change):
        self.app.world.change(dict(change, op='party'))

    def export(self, export='test-1', world='test-world', **more):
        self.world(action='export', export=export, world=world, **more)

    def last_call(self):
        return self.app.calls[-1]

    def footer(self):
        status, headers, content = self.object('GET', CURRENT + '?x-id=GetObject', Range='bytes=-65536')
        self.assertEqual((status, len(content)), (206, 65536))
        return headers, json.loads(content)

    def render(self, original, left, top):
        return subprocess.run([str(self.scratch / 'bin' / 'render'), str(left), str(top)], input=original,
                              capture_output=True, check=True).stdout

    def portrait(self, index=0):
        return self.render(party.draw_portrait(index), *((0, 0) if index % 2 == 0 else (100, 0)))

    def put(self, body, key=SMALL, **headers):
        return self.object('PUT', key + '?x-id=PutObject', body, **dict({'Content_Type': 'image/jpeg'}, **headers))

    def test_footer_and_lengths_give_each_original(self):
        self.export()
        headers, footer = self.footer()
        total = sum(footer['lengths']) + 65536
        self.assertEqual(headers['Content-Range'], 'bytes %d-%d/%d' % (total - 65536, total - 1, total))
        self.assertRegex(headers['ETag'], r'^"[0-9a-f]{32}-1"$')
        self.assertEqual([member['id'] for member in footer['manifest']['members']], ['m1', 'm2', 'm3'])
        start = 0
        for index, length in enumerate(footer['lengths']):
            status, _, original = self.object('GET', CURRENT, Range='bytes=%d-%d' % (start, start + length - 1),
                                              If_Match=headers['ETag'])
            self.assertEqual((status, original), (206, party.draw_portrait(index)))
            self.assertEqual(self.last_call()['params']['IfMatch'], 'current')
            start += length

    def test_an_empty_party_is_a_footer_alone(self):
        self.export(empty=True)
        headers, footer = self.footer()
        self.assertEqual(headers['Content-Range'], 'bytes 0-65535/65536')
        self.assertEqual((footer['manifest']['members'], footer['lengths']), ([], []))

    def test_a_replaced_export_refuses_the_old_etag(self):
        self.export()
        etag = self.footer()[0]['ETag']
        self.assertEqual(self.object('HEAD', CURRENT, If_Match=etag)[0], 200)
        self.export('test-2')
        self.assertEqual(self.object('HEAD', CURRENT, If_Match=etag)[::2], (412, b''))
        self.assertEqual(self.object('GET', CURRENT, If_Match=etag, Range='bytes=0-9')[0], 412)
        self.assertEqual(self.last_call()['params']['IfMatch'], 'stale')

    def test_a_change_waits_for_the_call_it_names(self):
        self.export()
        self.export('test-2', after='GetObject', after_params={'Key': SMALL})
        self.assertIn('party export after the next GetObject with Key=' + SMALL, self.app.world.view()['deferred'])
        self.assertEqual(self.footer()[1]['manifest']['export'], 'test-1')
        self.object('GET', SMALL)
        self.assertEqual(self.footer()[1]['manifest']['export'], 'test-2')

    def test_a_missing_key_answers_as_told(self):
        for status, code in ((403, b'AccessDenied'), (404, b'NoSuchKey')):
            self.world(action='missing-key', status=status)
            answer = self.object('GET', CURRENT)
            self.assertEqual(answer[0], status)
            self.assertIn(code, answer[2])
            self.assertEqual(self.object('HEAD', CURRENT)[::2], (status, b''))

    def test_listing_has_pages(self):
        for world in ('third-world', 'test-world', 'other-world'):
            self.export(world=world)
        keys, token, pages = [], None, 0
        while pages == 0 or token:
            query = {'list-type': '2', 'prefix': 'exports/current/'}
            if token:
                query['continuation-token'] = token
            status, _, content = self.ask('GET', '/%s?%s' % (party.BUCKET, urllib.parse.urlencode(query)))
            self.assertEqual(status, 200)
            tree = ElementTree.fromstring(content)
            keys += [key.text for key in tree.iter(SPACE + 'Key')]
            token, pages = tree.findtext(SPACE + 'NextContinuationToken'), pages + 1
        self.assertEqual(pages, 2)
        self.assertEqual(keys, ['exports/current/' + world for world in ('other-world', 'test-world', 'third-world')])
        _, _, content = self.ask('GET', '/%s?list-type=2&max-keys=1&prefix=%s' % (party.BUCKET, CURRENT))
        self.assertEqual([key.text for key in ElementTree.fromstring(content).iter(SPACE + 'Key')], [CURRENT])

    def test_only_a_small_jpeg_is_kept(self):
        portrait = self.portrait()
        checksum = base64.b64encode(struct.pack('>I', zlib.crc32(portrait))).decode()
        comment = portrait[:2] + b'\xff\xfe\x00\x04hi' + portrait[2:]
        for body, more in ((party.draw_portrait(0), {}), (comment, {}), (portrait + b'\0', {}), (portrait[:-2], {}),
                           (portrait, {'key': SMALL.replace('m1', 'm13')}), (portrait, {'Content_Type': 'image/png'}),
                           (portrait, {'x_amz_checksum_crc32': 'AAAAAA=='})):
            self.assertEqual(self.put(body, **more)[0], 400, more)
        self.assertEqual(self.put(portrait, key=CURRENT)[0], 403)
        self.assertEqual(self.app.world.view()['party']['small_copies'], 0)
        self.assertEqual(self.put(portrait, x_amz_checksum_crc32=checksum)[0], 200)
        status, headers, content = self.object('GET', SMALL, x_amz_checksum_mode='ENABLED')
        self.assertEqual((status, content, headers['x-amz-checksum-crc32']), (200, portrait, checksum))
        self.world(action='spoil-copies')
        self.assertEqual(party.metadata(party.jpeg_facts(self.object('GET', SMALL)[2])), ['0xfe'])

    def test_a_chunked_upload_is_decoded(self):
        portrait = self.portrait()
        body = b'%x\r\n%s\r\n0\r\nx-amz-checksum-crc32:AAAAAA==\r\n\r\n' % (len(portrait), portrait)
        self.assertEqual(self.put(body, Content_Encoding='aws-chunked')[0], 200)
        self.assertEqual(self.object('GET', SMALL)[2], portrait)

    def test_everything_else_is_refused_and_recorded(self):
        self.export()
        for method, path, operation in (
                ('DELETE', '/%s/%s' % (party.BUCKET, CURRENT), 'DeleteObject'), ('GET', '/', 'ListBuckets'),
                ('GET', '/%s/%s?tagging' % (party.BUCKET, CURRENT), 'S3 GET tagging'),
                ('POST', '/%s/%s?uploads' % (party.BUCKET, SMALL), 'S3 POST uploads'),
                ('GET', '/another-bucket/' + CURRENT, 'GetObject'),
                ('GET', '/%s/private' % party.BUCKET, 'GetObject'),
                ('GET', '/%s?list-type=2' % party.BUCKET, 'ListObjectsV2')):
            self.assertEqual(self.ask(method, path)[0], 403, path)
            self.assertEqual(self.last_call()['operation'], operation)
            self.assertIn('refused AccessDenied', self.last_call()['outcome'])
        self.assertEqual(self.app.world.view()['party']['exports'], {'test-world': 'test-1'})

    def test_a_fault_answers_for_the_object(self):
        self.export()
        self.app.world.change({'op': 'fault', 'operation': 'GetObject', 'code': 'SlowDown', 'http': 503})
        status, _, content = self.object('GET', CURRENT, Authorization='not-for-the-log')
        self.assertEqual(status, 503)
        self.assertIn(b'<Code>SlowDown</Code>', content)
        self.assertNotIn('not-for-the-log', (self.scratch / 'logs' / 'aws-calls.jsonl').read_text())

    def test_other_services_and_the_proxy_answer_as_before(self):
        status, _, content = self.ask('POST', '/', 'Action=DescribeInstances&InstanceId.1=i-0123456789abcdef0')
        self.assertEqual((status, b'<name>stopped</name>' in content), (200, True))
        self.assertEqual(self.ask('GET', 'http://outside.example/')[0], 403)
        self.assertEqual(self.app.blocked[0]['target'], 'http://outside.example/')

    def test_broken_exports_are_broken_where_they_say(self):
        whole = party.build_export('test-1')
        lengths = json.loads(whole[-65536:])['lengths']
        with self.assertRaises(ValueError):
            json.loads(party.build_export('test-1', broken='footer')[-65536:])
        broken = party.build_export('test-1', broken='lengths')
        self.assertNotEqual(sum(json.loads(broken[-65536:])['lengths']) + 65536, len(broken))
        broken = party.build_export('test-1', broken='portrait')
        self.assertEqual(sum(json.loads(broken[-65536:])['lengths']) + 65536, len(broken))
        self.assertFalse(broken.startswith(whole[:8]))
        self.assertEqual(sum(lengths) + 65536, len(whole))

    def failed(self, wanted, content, encoded=True):
        run = types.SimpleNamespace(scratch=self.scratch)
        return [what for what, passed, _ in control.portrait_results(run, wanted.split(','), content, encoded)
                if not passed]

    def test_expect_portrait_wants_the_right_crop(self):
        colors = 'red,green,blue,yellow'
        tall = party.draw_portrait(0)
        self.assertEqual(self.failed(colors, self.portrait(0)), [])
        self.assertEqual(self.failed('green,blue,yellow,red', self.portrait(1)), [])
        self.assertEqual(self.failed('blue,yellow,red,green', self.portrait(2)), [])
        self.assertIn('the portrait\'s bottom left quarter is blue to its corner',
                      self.failed(colors, self.render(tall, 0, 100)))
        self.assertEqual(len(self.failed(colors, self.portrait(1))), 4)
        self.assertEqual(self.failed(colors, tall), ['the portrait is a whole JPEG'])
        self.assertEqual(self.failed(colors, self.portrait(0), False), ['the portrait came base64-encoded'])

    def check_response(self, command, content, *checks, binary=False):
        kind = 'image/jpeg' if binary else 'application/json'
        self.app.world.party.store(CURRENT, content, kind, export='test-1')
        path = '/%s/%s' % (party.BUCKET, CURRENT)
        args = control.parser().parse_args([command, 'GET', path, '--expect-status', '200', *checks])
        reply = {'statusCode': 200, 'headers': {'Content-Type': kind}, 'isBase64Encoded': binary,
                 'body': base64.b64encode(content).decode() if binary else content.decode()}
        with mock.patch.object(control.Run, 'select') as select, mock.patch.object(control, 'Window') as window:
            run = select.return_value
            run.record = {'ports': {'controller': self.server.server_address[1]}}
            run.control.return_value = {'result': {'kind': 'response', 'body': json.dumps(reply)}}
            window.return_value.refused.return_value = []
            window.return_value.lines.return_value = []
            code = args.handler(args)
            lines = run.step.call_args.args[3]
        return code, lines[lines.index('<') + 1]

    def test_response_checks_use_the_whole_body_even_when_the_display_is_hidden(self):
        name = 'Brindle\u200d Oakhollow'
        content = json.dumps({'name': name, 'code': 'ok', 'state': 'ready', 'checks': {'host': 'running'}},
                             ensure_ascii=False).encode()
        for command in ('request', 'invoke'):
            with self.subTest(command=command):
                code, shown = self.check_response(command, content, '--expect-body', 'Oakhollow',
                                                  '--expect-absent', 'sha256 ', '--expect-code', 'ok',
                                                  '--expect-state', 'ready', '--expect-checks', 'host=running')
                self.assertEqual(code, 0)
                self.assertIn('bytes that are not text, sha256', shown)
                self.assertNotIn(name, shown)
                self.assertEqual(self.check_response(command, content, '--expect-absent', 'Oakhollow')[0], 1)

    def test_binary_body_checks_find_private_text_without_printing_the_picture(self):
        content = b'\xff\xd8\xff' + party.PRIVATE_TEXT.encode() + b'\xff\xd9'
        for command in ('request', 'invoke'):
            with self.subTest(command=command):
                code, shown = self.check_response(command, content, '--expect-absent', party.PRIVATE_TEXT, binary=True)
                self.assertEqual(code, 1)
                self.assertIn('bytes that are not text, sha256', shown)
                self.assertNotIn(party.PRIVATE_TEXT, shown)
                self.assertEqual(self.check_response(command, content, '--expect-absent', 'sha256 ', binary=True)[0], 0)

    def test_checks_search_past_the_display_limit(self):
        content = json.dumps({'padding': 'x' * 5000, 'tail': 'Oakhollow'}).encode()
        for command in ('request', 'invoke'):
            with self.subTest(command=command):
                code, shown = self.check_response(command, content, '--expect-body', 'Oakhollow')
                self.assertEqual(code, 0)
                self.assertNotIn('Oakhollow', shown)
                self.assertEqual(self.check_response(command, content, '--expect-absent', 'Oakhollow')[0], 1)

    def test_binary_never_reaches_the_evidence(self):
        portrait = self.portrait()
        for content in (portrait, portrait.decode('utf-8', 'replace').encode()):
            self.assertRegex(control.body_text(content), r'^<\d+ bytes that are not text, sha256 [0-9a-f]{16}>$')
        self.assertEqual(control.body_text(b'{"name":"\xc3\x89lan"}\n'), '{"name":"Élan"}\n')
        lines = control.exchange_lines('GET', '/parties', [], None, 200, [], 'x' * 9000)
        self.assertLess(len(lines[-1]), 4100)


class IdleStopTest(unittest.TestCase):
    def test_expect_idle_stop_at_wants_the_timer_and_the_request(self):
        sent = datetime.datetime(2026, 12, 24, 5, 0, 0, 900000, tzinfo=datetime.timezone.utc)
        ended = sent + datetime.timedelta(milliseconds=200)

        def verdicts(wanted, stop_at, timer):
            return [passed for _, passed, _ in control.idle_stop_results(wanted, stop_at, timer, sent, ended)]

        self.assertEqual(verdicts('request', '2026-12-24T06:00:00Z', '2026-12-24T05:00:00Z'), [True, True])
        self.assertEqual(verdicts('request', '2026-12-24T06:00:01Z', '2026-12-24T05:00:01Z'), [True, True])
        self.assertEqual(verdicts('timer', '2026-12-24T05:40:00Z', '2026-12-24T04:40:00Z'), [True])
        self.assertEqual(verdicts('request', '2026-12-24T05:40:00Z', '2026-12-24T04:40:00Z'), [True, False])
        self.assertEqual(verdicts('request', '2026-12-24T06:00:02Z', '2026-12-24T05:00:02Z'), [True, False])
        self.assertEqual(verdicts('request', '2026-12-24T05:40:00Z', '2026-12-24T05:00:00Z'), [False, True])
        for stop_at, timer in ((None, '2026-12-24T05:00:00Z'), (None, None), (None, ''),
                               ('2026-12-24T06:00:00Z', 'not-a-time')):
            self.assertIn(False, verdicts('timer', stop_at, timer))


if __name__ == '__main__':
    unittest.main()
