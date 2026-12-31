"""Controlled downstream fixture: delays, retryable/permanent failures, callbacks."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import time
from urllib.parse import urlparse, parse_qs


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        query = parse_qs(urlparse(self.path).query)
        time.sleep(min(float(query.get('delay', ['0'])[0]), 30))
        status = int(query.get('status', ['200'])[0])
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        if status == 429:
            self.send_header('Retry-After', '1')
        self.end_headers()
        try:
            self.wfile.write(json.dumps({'status': status}).encode())
        except BrokenPipeError:
            pass

    def do_POST(self):
        self.rfile.read(int(self.headers.get('Content-Length', '0')))
        self.send_response(204)
        self.end_headers()

    def log_message(self, *_):
        pass


class Receiver(ThreadingHTTPServer):
    # Keep the fixture's listen backlog above the maximum 40 worker slots.
    request_queue_size = 128


Receiver(('0.0.0.0', 8090), Handler).serve_forever()
