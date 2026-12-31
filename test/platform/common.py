"""Helpers restricted to the disposable scheduler-check namespace."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import time
import urllib.error
import urllib.request
import ssl

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / '.local' / 'validation'


def arguments(description):
    p = argparse.ArgumentParser(description=description)
    p.add_argument('--context', default='kind-scheduler-dev')
    p.add_argument('--namespace', default='scheduler-check')
    args = p.parse_args()
    if args.namespace != 'scheduler-check' or not args.context.startswith('kind-'):
        p.error('Only a kind context and the isolated scheduler-check namespace are supported.')
    os.umask(0o077)
    OUT.mkdir(parents=True, exist_ok=True)
    return args


def run(command, data=None, timeout=180):
    r = subprocess.run([str(s) for s in command], input=data, text=True, capture_output=True, timeout=timeout)
    if r.returncode:
        # Do not include stdin, which can carry fixture secrets.
        raise RuntimeError(f'{command[0]} {command[1]} failed: {r.stderr[-2000:]}')
    return r.stdout.strip()


def kub(args, *parts, data=None, timeout=180):
    return run(['kubectl', '--context', args.context, '-n', args.namespace, *parts], data, timeout)


def apply(args, items):
    return kub(args, 'apply', '-f', '-', data=json.dumps({'apiVersion': 'v1', 'kind': 'List', 'items': items}))


def sql(args, query):
    return kub(args, 'exec', '-i', 'postgres-0', '--', 'psql', '-U', 'scheduler', '-d', 'scheduler', '-At', '-v', 'ON_ERROR_STOP=1', data=query)


def wait(check, description, timeout=120):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if check():
            return
        time.sleep(1)
    raise AssertionError('Timed out: ' + description)


def origin(args, service='dashboard'):
    return f'https://{service}.{args.namespace}.127.0.0.1.sslip.io:8443'


def request(url, method='GET', body=None, headers=None, trusted=True):
    ctx = ssl.create_default_context(cafile=str(ROOT / '.local/k8s/ca/ca.crt')) if trusted else ssl.create_default_context()
    h = {'Content-Type': 'application/json', **(headers or {})}
    payload = json.dumps(body).encode() if body is not None and not isinstance(body, bytes) else body
    req = urllib.request.Request(url, method=method, data=payload, headers=h)
    # Local validation must not send fixture credentials through a host proxy.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ctx))
    try:
        response = opener.open(req, timeout=25)
    except urllib.error.HTTPError as e:
        response = e
    raw = response.read()
    try:
        raw = json.loads(raw)
    except (ValueError, UnicodeError):
        raw = raw.decode(errors='replace')
    return response.status, raw
