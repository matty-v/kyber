#!/usr/bin/env python3
"""Synthetic upstream for disposable native-client smoke tests. Never a model proxy.

Accepts only an obvious fixture credential, records no prompts/headers, makes no
outbound calls, and replies with a fixed marker. Deploy only in a test namespace.
"""
import json
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

STATE = {'mode': 'ok', 'requests': 0, 'rejected': 0}
KEY = 'release-smoke-fixture-only'
TEXT = 'RELEASE_SMOKE_READY'


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def log_message(self, *args):
        pass

    def reply(self, code, body):
        data = json.dumps(body).encode()
        self.send_response(code)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Connection', 'close')
        self.close_connection = True
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.path = self.path.split("?", 1)[0]
        if self.path == '/healthz':
            return self.reply(200, {'fixture': True})
        if self.path == '/stats':
            return self.reply(200, STATE)
        if self.path.endswith('/models'):
            return self.reply(200, {'object': 'list', 'data': [{'id': 'fixture-model', 'object': 'model', 'type': 'model', 'display_name': 'Synthetic fixture', 'created_at': '2026-12-04T00:00:00Z'}], 'has_more': False})
        self.reply(404, {'error': {'message': 'fixture route not found'}})

    def do_POST(self):
        self.path = self.path.split("?", 1)[0]
        if self.path.startswith('/control/'):
            if self.headers.get('X-Release-Smoke-Control') != 'fixture-control':
                return self.reply(403, {'error': 'fixture control required'})
            mode = self.path.rsplit('/', 1)[-1]
            if mode not in ('ok', 'unauthorized', 'unavailable'):
                return self.reply(400, {'error': 'unknown fixture mode'})
            STATE['mode'] = mode
            return self.reply(200, {'mode': mode})
        STATE['requests'] += 1
        if self.headers.get('Authorization') != 'Bearer ' + KEY and self.headers.get('x-api-key') != KEY:
            STATE['rejected'] += 1
            return self.reply(401, {'type': 'error', 'error': {'type': 'authentication_error', 'message': 'invalid fixture API key'}})
        if STATE['mode'] != 'ok':
            return self.reply(401 if STATE['mode'] == 'unauthorized' else 503, {'type': 'error', 'error': {'type': 'authentication_error' if STATE['mode'] == 'unauthorized' else 'overloaded_error', 'message': 'controlled fixture failure'}})
        try:
            length = int(self.headers.get('Content-Length', '0'))
            if length < 0 or length > 2 * 1024 * 1024:
                return self.reply(413, {'error': 'fixture request too large'})
            request = json.loads(self.rfile.read(length) or b'{}')
        except (ValueError, TypeError):
            return self.reply(400, {'error': 'invalid fixture JSON'})
        model = request.get('model', 'fixture-model')
        if self.path.endswith('/messages/count_tokens'):
            return self.reply(200, {'input_tokens': 10})
        if self.path.endswith('/messages'):
            message = {'id': 'msg_' + uuid.uuid4().hex, 'type': 'message', 'role': 'assistant', 'model': model, 'content': [{'type': 'text', 'text': TEXT}], 'stop_reason': 'end_turn', 'stop_sequence': None, 'usage': {'input_tokens': 10, 'output_tokens': 3}}
            if not request.get('stream'):
                return self.reply(200, message)
            initial = dict(message, content=[], stop_reason=None, usage={'input_tokens': 10, 'output_tokens': 1})
            events = [('message_start', {'type': 'message_start', 'message': initial}), ('content_block_start', {'type': 'content_block_start', 'index': 0, 'content_block': {'type': 'text', 'text': ''}}), ('content_block_delta', {'type': 'content_block_delta', 'index': 0, 'delta': {'type': 'text_delta', 'text': TEXT}}), ('content_block_stop', {'type': 'content_block_stop', 'index': 0}), ('message_delta', {'type': 'message_delta', 'delta': {'stop_reason': 'end_turn', 'stop_sequence': None}, 'usage': {'output_tokens': 3}}), ('message_stop', {'type': 'message_stop'})]
        elif self.path.endswith('/responses'):
            item = {'id': 'msg_' + uuid.uuid4().hex, 'type': 'message', 'status': 'completed', 'role': 'assistant', 'content': [{'type': 'output_text', 'text': TEXT, 'annotations': []}]}
            response = {'id': 'resp_' + uuid.uuid4().hex, 'object': 'response', 'created_at': int(time.time()), 'status': 'completed', 'model': model, 'output': [item], 'usage': {'input_tokens': 10, 'output_tokens': 3, 'total_tokens': 13}, 'error': None, 'incomplete_details': None}
            if not request.get('stream'):
                return self.reply(200, response)
            events = [('response.created', {'response': dict(response, status='in_progress', output=[])}), ('response.output_item.added', {'output_index': 0, 'item': dict(item, status='in_progress', content=[])}), ('response.content_part.added', {'item_id': item['id'], 'output_index': 0, 'content_index': 0, 'part': {'type': 'output_text', 'text': '', 'annotations': []}}), ('response.output_text.delta', {'item_id': item['id'], 'output_index': 0, 'content_index': 0, 'delta': TEXT}), ('response.output_text.done', {'item_id': item['id'], 'output_index': 0, 'content_index': 0, 'text': TEXT}), ('response.content_part.done', {'item_id': item['id'], 'output_index': 0, 'content_index': 0, 'part': item['content'][0]}), ('response.output_item.done', {'output_index': 0, 'item': item}), ('response.completed', {'response': response})]
            events = [(name, dict(data, type=name, sequence_number=index)) for index, (name, data) in enumerate(events)]
        elif self.path.endswith('/chat/completions'):
            response = {'id': 'chatcmpl_' + uuid.uuid4().hex, 'object': 'chat.completion', 'created': int(time.time()), 'model': model, 'choices': [{'index': 0, 'message': {'role': 'assistant', 'content': TEXT}, 'finish_reason': 'stop'}], 'usage': {'prompt_tokens': 10, 'completion_tokens': 3, 'total_tokens': 13}}
            if not request.get('stream'):
                return self.reply(200, response)
            chunk = dict(response, object='chat.completion.chunk')
            events = [(None, dict(chunk, choices=[{'index': 0, 'delta': {'role': 'assistant', 'content': TEXT}, 'finish_reason': None}])), (None, dict(chunk, choices=[{'index': 0, 'delta': {}, 'finish_reason': 'stop'}])), (None, '[DONE]')]
        else:
            return self.reply(404, {'error': {'message': 'fixture route not found'}})
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.send_header('Cache-Control', 'no-cache')
        self.send_header('Connection', 'close')
        self.end_headers()
        for name, data in events:
            prefix = f'event: {name}\n' if name else ''
            payload = data if isinstance(data, str) else json.dumps(data)
            self.wfile.write((prefix + 'data: ' + payload + '\n\n').encode())
            self.wfile.flush()
        self.close_connection = True


if __name__ == '__main__':
    ThreadingHTTPServer(('0.0.0.0', 8088), Handler).serve_forever()
