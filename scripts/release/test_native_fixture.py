import importlib.util
import json
from pathlib import Path
import threading
import unittest
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer

spec = importlib.util.spec_from_file_location('native_fixture', Path(__file__).with_name('native_fixture.py'))
f = importlib.util.module_from_spec(spec)
spec.loader.exec_module(f)


class FixtureTest(unittest.TestCase):
    def setUp(self):
        f.STATE.update(mode='ok', requests=0, rejected=0)
        self.server = ThreadingHTTPServer(('127.0.0.1', 0), f.Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, kwargs={'poll_interval': 0.01}, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.base = f'http://127.0.0.1:{self.server.server_port}'

    def request(self, path, body=None, headers=None):
        req = urllib.request.Request(self.base + path, data=json.dumps(body).encode() if body is not None else None, headers=headers or {})
        try:
            response = urllib.request.urlopen(req, timeout=3)
        except urllib.error.HTTPError as response:
            with response:
                return response.code, json.loads(response.read())
        with response:
            payload = response.read().decode()
            return response.status, payload

    def test_rejects_nonfixture_credentials_without_recording_them(self):
        status, _ = self.request('/v1/responses', {}, {'Authorization': 'Bearer not-a-real-token'})
        self.assertEqual(status, 401)
        self.assertEqual(f.STATE, {'mode': 'ok', 'requests': 1, 'rejected': 1})

    def test_three_protocols_return_marker_and_usage(self):
        for path in ('/v1/responses', '/v1/messages', '/v1/messages?beta=true', '/v1/chat/completions'):
            with self.subTest(path=path):
                status, body = self.request(path, {'model': 'fixture-model'}, {'Authorization': 'Bearer ' + f.KEY})
                self.assertEqual(status, 200)
                self.assertIn(f.TEXT, body)
                self.assertIn('usage', json.loads(body))

    def test_streams_complete_for_all_protocols(self):
        for path, end in (('/v1/responses', 'response.completed'), ('/v1/messages', 'message_stop'), ('/v1/chat/completions', '[DONE]')):
            with self.subTest(path=path):
                status, body = self.request(path, {'stream': True}, {'Authorization': 'Bearer ' + f.KEY})
                self.assertEqual(status, 200)
                self.assertIn(f.TEXT, body)
                self.assertIn(end, body)

    def test_controlled_failures_are_not_a_model_proxy(self):
        for mode, expected in (('unauthorized', 401), ('unavailable', 503), ('ok', 200)):
            status, _ = self.request('/control/' + mode, {}, {'X-Release-Smoke-Control': 'fixture-control'})
            self.assertEqual(status, 200)
            status, _ = self.request('/v1/responses', {}, {'Authorization': 'Bearer ' + f.KEY})
            self.assertEqual(status, expected)


if __name__ == '__main__':
    unittest.main()
