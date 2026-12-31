"""Live release checks, restricted to scheduler-check, including destructive fault fixtures."""
from common import *
import secrets
import uuid
from urllib.parse import urlencode


def runtime_pod(name, labels, command):
    return {'apiVersion': 'v1', 'kind': 'Pod', 'metadata': {'name': name, 'labels': labels}, 'spec': {
        'automountServiceAccountToken': False, 'restartPolicy': 'Never', 'terminationGracePeriodSeconds': 1,
        'securityContext': {'runAsNonRoot': True, 'runAsUser': 10001, 'seccompProfile': {'type': 'RuntimeDefault'}},
        'containers': [{'name': name, 'image': 'python:3.13-alpine', 'command': command,
            'securityContext': {'allowPrivilegeEscalation': False, 'readOnlyRootFilesystem': True, 'capabilities': {'drop': ['ALL']}},
            'resources': {'requests': {'cpu': '10m', 'memory': '16Mi'}, 'limits': {'cpu': '500m', 'memory': '64Mi'}}}]}}


def receiver(args):
    kub(args, 'delete', 'pod/check-receiver', '--ignore-not-found', '--wait=true')
    pod = runtime_pod('check-receiver', {'app': 'check-receiver'}, ['python3', '/fixture/receiver.py'])
    pod['spec']['containers'][0]['volumeMounts'] = [{'name': 'code', 'mountPath': '/fixture', 'readOnly': True}]
    pod['spec']['volumes'] = [{'name': 'code', 'configMap': {'name': 'check-receiver'}}]
    apply(args, [
        {'apiVersion': 'v1', 'kind': 'ConfigMap', 'metadata': {'name': 'check-receiver'}, 'data': {'receiver.py': (ROOT / 'test/platform/receiver.py').read_text()}}, pod,
        {'apiVersion': 'v1', 'kind': 'Service', 'metadata': {'name': 'check-receiver'}, 'spec': {'selector': {'app': 'check-receiver'}, 'ports': [{'port': 8090}]}},
        {'apiVersion': 'networking.k8s.io/v1', 'kind': 'NetworkPolicy', 'metadata': {'name': 'check-receiver'}, 'spec': {
            'podSelector': {'matchLabels': {'app': 'check-receiver'}}, 'policyTypes': ['Ingress'],
            'ingress': [{'from': [{'podSelector': {'matchExpressions': [{'key': 'app', 'operator': 'In', 'values': ['api-service', 'worker-service', 'notifier-service']}]}}], 'ports': [{'port': 8090}]}]}}
    ])
    kub(args, 'wait', '--for=condition=Ready', 'pod/check-receiver', '--timeout=120s')
    return kub(args, 'get', 'service/check-receiver', '-o', 'jsonpath={.spec.clusterIP}')


def probe(args, app, host, port, expected):
    name = 'check-network'
    kub(args, 'delete', 'pod/' + name, '--ignore-not-found', '--wait=true')
    pod = runtime_pod(name, {'app': app}, ['python3', '-c', 'import time; time.sleep(600)'])
    # Keep a matching application ReplicaSet from adopting a probe pod.
    owner = json.loads(kub(args, 'get', 'configmap/check-receiver', '-o', 'json'))
    pod['metadata']['ownerReferences'] = [{'apiVersion': 'v1', 'kind': 'ConfigMap', 'name': 'check-receiver', 'uid': owner['metadata']['uid'], 'controller': True}]
    apply(args, [pod])
    kub(args, 'wait', '--for=condition=Ready', 'pod/' + name, '--timeout=120s')
    code = "import socket\ntry:\n socket.create_connection(('" + host + "'," + str(port) + "),2).close(); print('allowed')\nexcept OSError:\n print('denied')"
    observed = kub(args, 'exec', name, '--', 'python3', '-c', code)
    assert observed == expected, (app, host, port, observed)
    kub(args, 'delete', 'pod/' + name, '--wait=false')


def fixture(args):
    team = json.loads(kub(args, 'exec', 'deployment/api-service', '--', './access-admin', 'team', '--name', 'Release checks', '--slug', 'release-' + secrets.token_hex(4)))['result']
    app = json.loads(kub(args, 'exec', 'deployment/api-service', '--', './access-admin', 'application', '--name', 'Release receiver', '--slug', 'receiver', '--team', team))['result']
    key = json.loads(kub(args, 'exec', 'deployment/api-service', '--', './access-admin', 'key', '--application', app, '--days', '1'))['api_key']
    f = {'team': team, 'app': app, 'key': key, 'origin': origin(args)}
    (OUT / 'application.json').write_text(json.dumps(f))
    return f


def submit(f, kind='noop', query='', token=None):
    body = {'type': kind, 'application_id': f['app'], 'max_retries': 3, 'timeout_seconds': 20}
    if kind == 'http_call':
        body['payload'] = {'url': 'http://check-receiver:8090/' + query}
    status, response = request(f['origin'] + '/api/jobs', 'POST', body, {'Authorization': 'Bearer ' + f['key'], 'Idempotency-Key': token or str(uuid.uuid4())})
    assert status in [200, 201], (status, response)
    return response['id']


def completed(args, ids, timeout=180):
    values = ','.join("'" + str(uuid.UUID(value)) + "'" for value in ids)
    wait(lambda: sql(args, f"SELECT count(*) FROM jobs WHERE id IN ({values}) AND status='completed'") == str(len(ids)), 'all accepted jobs completed', timeout)


def identity(args):
    identity_origin = origin(args, 'identity')
    credentials = json.loads((ROOT / '.local/k8s' / args.namespace / 'secrets.json').read_text())
    code, token = request(identity_origin + '/realms/master/protocol/openid-connect/token', 'POST',
        urlencode({'client_id': 'admin-cli', 'grant_type': 'password', 'username': 'admin', 'password': credentials['identity_admin']}).encode(),
        {'Content-Type': 'application/x-www-form-urlencoded'})
    assert code == 200, 'Keycloak operator authentication failed'
    username, password = 'check-' + secrets.token_hex(5), secrets.token_urlsafe(32)
    body = {'username': username, 'email': username + '@example.test', 'firstName': 'Release', 'lastName': 'Check', 'emailVerified': True,
        'enabled': True, 'credentials': [{'type': 'password', 'value': password, 'temporary': False}]}
    code, _ = request(identity_origin + '/admin/realms/scheduler/users', 'POST', body, {'Authorization': 'Bearer ' + token['access_token']})
    assert code == 201, 'Could not create isolated identity fixture'
    browser = {'origin': origin(args), 'username': username, 'password': password, 'email': body['email'], 'screenshot': str(OUT / 'login.png')}
    path = OUT / 'browser.json'; path.write_text(json.dumps(browser))
    print(run(['node', ROOT / 'test/platform/browser/login.cjs', path], timeout=120), flush=True)


def check(args):
    assert request(origin(args) + '/healthz')[0] == 200
    try:
        request(origin(args) + '/healthz', trusted=False)
    except urllib.error.URLError as error:
        assert isinstance(error.reason, ssl.SSLCertVerificationError)
    else:
        raise AssertionError('Untrusted local CA unexpectedly accepted')
    assert request(origin(args) + '/api/jobs')[0] == 401
    print('PASS Verified HTTPS chain and hostname; untrusted CA and anonymous job access rejected', flush=True)
    identity(args)
    ip = receiver(args)
    # Remove a previous fixture allowance when repeating the check.
    kub(args, 'delete', 'networkpolicy/check-receiver-egress', '--ignore-not-found')
    for app, target, port, expected in [
        ('unrelated', 'postgres', 5432, 'denied'), ('unrelated', 'redis', 6379, 'denied'),
        ('frontend', 'postgres', 5432, 'denied'), ('frontend', 'api-service', 9090, 'denied'),
        ('frontend', 'api-service', 3001, 'allowed'), ('worker-service', 'postgres', 5432, 'allowed'),
        ('worker-service', 'check-receiver', 8090, 'denied')]:
        probe(args, app, target, port, expected)
    print('PASS Default deny blocks store/metrics access and unapproved worker egress; explicit API/store paths work', flush=True)
    apply(args, [{'apiVersion': 'networking.k8s.io/v1', 'kind': 'NetworkPolicy', 'metadata': {'name': 'check-receiver-egress'}, 'spec': {
        'podSelector': {'matchExpressions': [{'key': 'app', 'operator': 'In', 'values': ['api-service', 'worker-service', 'notifier-service']}]},
        'policyTypes': ['Egress'], 'egress': [{'to': [{'podSelector': {'matchLabels': {'app': 'check-receiver'}}}], 'ports': [{'port': 8090}]}]}}])
    config = json.loads(kub(args, 'get', 'configmap/app-config', '-o', 'json'))
    config['data']['EXECUTION_ALLOWED_DESTINATIONS'] = json.dumps([{'origin': 'http://check-receiver:8090', 'cidrs': [ip + '/32']}])
    apply(args, [config])
    for app in ['api-service', 'worker-service', 'notifier-service']:
        kub(args, 'rollout', 'restart', 'deployment/' + app)
        kub(args, 'rollout', 'status', 'deployment/' + app, '--timeout=180s')
    f = fixture(args)
    ids = [submit(f), submit(f, 'http_call', '?delay=0.1')]
    completed(args, ids)
    permanent = submit(f, 'http_call', '?status=400')
    transient = submit(f, 'http_call', '?status=503')
    for job, attempts in [(permanent, 1), (transient, 4)]:
        wait(lambda: sql(args, f"SELECT status FROM jobs WHERE id='{job}'") == 'failed', 'receiver failure classification', timeout=120)
        assert sql(args, f"SELECT count(*) FROM job_attempts WHERE job_id='{job}'") == str(attempts)
    ids.append(submit(f, 'http_call'))
    completed(args, ids)
    print('PASS Permanent receiver failure stopped immediately; retryable failure exhausted exactly four attempts', flush=True)
    assert int(sql(args, "SELECT count(*) FROM pg_stat_ssl s JOIN pg_stat_activity a USING(pid) WHERE a.usename='scheduler' AND s.ssl")) > 0
    pg_ip = kub(args, 'get', 'service/postgres', '-o', 'jsonpath={.spec.clusterIP}')
    for invalid in ['DB_HOST=' + pg_ip, 'DB_SSLROOTCERT=/etc/ssl/certs/ca-certificates.crt']:
        try:
            kub(args, 'exec', 'deployment/api-service', '--', 'env', invalid, './access-admin', 'team', '--name', 'Invalid TLS', '--slug', 'invalid-' + secrets.token_hex(4))
        except RuntimeError:
            pass
        else:
            raise AssertionError('PostgreSQL accepted invalid certificate trust or hostname')
    print('PASS Scoped application key submits through HTTPS; running services use PostgreSQL TLS', flush=True)
    pvcs = {p['metadata']['name']: p['metadata']['uid'] for p in json.loads(kub(args, 'get', 'pvc', '-o', 'json'))['items']}
    marker = secrets.token_hex(16)
    kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'SET', 'release-check-marker', marker)
    kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'DEL', 'release-check-stream')
    kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'XADD', 'release-check-stream', '*', 'body', marker)
    kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'XGROUP', 'CREATE', 'release-check-stream', 'check', '0')
    kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'XREADGROUP', 'GROUP', 'check', 'reader', 'COUNT', '1', 'STREAMS', 'release-check-stream', '>')
    pending = kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'XPENDING', 'release-check-stream', 'check')
    time.sleep(2)  # Redis AOF everysec fsync before graceful replacement.
    for name in ['postgres', 'redis']:
        old = kub(args, 'get', 'pod/' + name + '-0', '-o', 'jsonpath={.metadata.uid}')
        kub(args, 'delete', 'pod/' + name + '-0', '--wait=true')
        kub(args, 'rollout', 'status', 'statefulset/' + name, '--timeout=180s')
        assert old != kub(args, 'get', 'pod/' + name + '-0', '-o', 'jsonpath={.metadata.uid}')
    assert kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'GET', 'release-check-marker') == marker
    assert kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'XPENDING', 'release-check-stream', 'check') == pending
    assert pvcs == {p['metadata']['name']: p['metadata']['uid'] for p in json.loads(kub(args, 'get', 'pvc', '-o', 'json'))['items']}
    completed(args, ids)
    print('PASS PostgreSQL and Redis replacement reused PVC UIDs and preserved durable job/Redis data', flush=True)
    try:
        kub(args, 'scale', 'statefulset/redis', '--replicas=0')
        wait(lambda: not json.loads(kub(args, 'get', 'pods', '-l', 'app=redis', '-o', 'json'))['items'], 'Redis stopped')
        queued = [submit(f) for _ in range(12)]
        assert sql(args, "SELECT count(*) FROM job_outbox WHERE published_at IS NULL") != '0'
    finally:
        kub(args, 'scale', 'statefulset/redis', '--replicas=1')
        kub(args, 'rollout', 'status', 'statefulset/redis', '--timeout=180s')
    completed(args, queued)
    print('PASS API accepted durable jobs during Redis outage; outbox delivered them after recovery', flush=True)
    try:
        kub(args, 'scale', 'deployment/worker-service', '--replicas=0')
        wait(lambda: not json.loads(kub(args, 'get', 'pods', '-l', 'app=worker-service', '-o', 'json'))['items'], 'workers drained')
        lost = [submit(f) for _ in range(12)]
        wait(lambda: sql(args, "SELECT count(*) FROM job_outbox WHERE published_at IS NULL") == '0', 'publication receipts')
        kub(args, 'exec', 'redis-0', '--', 'redis-cli', 'FLUSHDB')
    finally:
        kub(args, 'scale', 'deployment/worker-service', '--replicas=1')
        kub(args, 'rollout', 'status', 'deployment/worker-service', '--timeout=180s')
    completed(args, lost)
    print('PASS Total Redis queue loss repaired from PostgreSQL; every accepted job reconciled', flush=True)
    job, recovery = worker_failure(args, f)
    (OUT / 'runtime-results.json').write_text(json.dumps({'accepted': ids + queued + lost + [permanent, transient, job], 'reconciled_completed': len(ids + queued + lost + [job]), 'reconciled_expected_failed': 2, 'worker_recovery_seconds': recovery, 'dead_worker_connections_released': True, 'pvc_uids_preserved': True}, indent=2))


def worker_failure(args, f):
    job = submit(f, 'http_call', '?delay=5')
    wait(lambda: sql(args, f"SELECT status FROM jobs WHERE id='{job}'") == 'running', 'worker claimed fault fixture')
    owner = json.loads(kub(args, 'get', 'pods', '-l', 'app=worker-service', '-o', 'json'))['items'][0]
    pod, old_ip = owner['metadata']['name'], owner['status']['podIP']
    start = time.monotonic()
    kub(args, 'delete', 'pod/' + pod, '--grace-period=0', '--force', '--wait=false')
    completed(args, [job])
    recovery = round(time.monotonic() - start, 2)
    assert int(sql(args, f"SELECT count(*) FROM job_attempts WHERE job_id='{job}'")) >= 2
    print(f'PASS Interrupted worker recovered through a fenced new attempt in {recovery}s', flush=True)
    wait(lambda: sql(args, f"SELECT count(*) FROM pg_stat_activity WHERE client_addr='{old_ip}'::inet") == '0',
        'dead worker database connections released', timeout=90)
    print('PASS PostgreSQL released the dead worker connections within the keepalive budget', flush=True)
    return job, recovery


if __name__ == '__main__':
    check(arguments(__doc__))
