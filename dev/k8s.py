#!/usr/bin/env python3
"""Reproducible local deployment and migration-first release tooling.

Requires Python 3, kubectl, kind, Docker and openssl. Secrets never enter Git or
command-line arguments. Existing clusters/volumes are never deleted by this tool.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
LOCAL = ROOT / '.local' / 'k8s'
SERVICES = ['api-service', 'worker-service', 'notifier-service', 'frontend', 'db-migration']
POSTGRES_KEEPALIVES = ['-c', 'tcp_keepalives_idle=30', '-c', 'tcp_keepalives_interval=10',
                       '-c', 'tcp_keepalives_count=3', '-c', 'tcp_user_timeout=60000']


def run(args, data=None, quiet=False, sensitive=False):
    p = subprocess.run([str(x) for x in args], input=data, text=True, capture_output=True)
    if p.returncode:
        detail = 'see the relevant service logs' if sensitive else (p.stdout + '\n' + p.stderr).strip()[-5000:]
        raise RuntimeError(f'{args[0]} {args[1]} failed: {detail}')
    if not quiet and p.stderr:
        print(p.stderr.strip(), flush=True)
    return p.stdout


def kub(args, *parts, **kwargs):
    return run(['kubectl', '--context', args.context, '-n', args.namespace, *parts], **kwargs)


def apply(args, items):
    if items:
        kub(args, 'apply', '-f', '-', data=json.dumps({'apiVersion': 'v1', 'kind': 'List', 'items': items}), sensitive=True)


def decode_objects(text):
    # kubectl may emit one List or several consecutive JSON documents.
    decoder, items = json.JSONDecoder(), []
    while text.strip():
        obj, end = decoder.raw_decode(text.lstrip())
        text = text.lstrip()[end:]
        items.extend(obj['items'] if obj.get('kind') == 'List' else [obj])
    return items


def configmap(name, data):
    return {'apiVersion': 'v1', 'kind': 'ConfigMap', 'metadata': {'name': name}, 'data': data}


def secret(name, data, kind='Opaque'):
    return {'apiVersion': 'v1', 'kind': 'Secret', 'metadata': {'name': name}, 'type': kind, 'stringData': data}


def host(args, service):
    return f'{service}.{args.namespace}.127.0.0.1.sslip.io'


def origin(args, service):
    return f'https://{host(args, service)}:8443'


def certificates(args):
    LOCAL.mkdir(parents=True, exist_ok=True)
    ca = LOCAL / 'ca'
    ca.mkdir(exist_ok=True)
    if not (ca / 'ca.crt').exists():
        if (ca / 'ca.key').exists():
            raise RuntimeError('Incomplete local CA: restore its certificate; do not replace the key.')
        run(['openssl', 'req', '-x509', '-newkey', 'rsa:3072', '-nodes', '-days', '3650', '-subj', '/CN=Scheduler local CA', '-addext', 'basicConstraints=critical,CA:true', '-addext', 'keyUsage=critical,keyCertSign,cRLSign', '-addext', 'subjectKeyIdentifier=hash', '-keyout', ca / 'ca.key', '-out', ca / 'ca.crt'], quiet=True)
    location = LOCAL / args.namespace
    location.mkdir(exist_ok=True)
    for name, names in {'dashboard': [host(args, 'dashboard')], 'identity': [host(args, 'identity'), 'keycloak', f'keycloak.{args.namespace}.svc'], 'postgres': ['postgres', f'postgres.{args.namespace}.svc']}.items():
        if (location / f'{name}.crt').exists():
            continue
        ext = location / f'{name}.ext'
        ext.write_text('subjectAltName=' + ','.join('DNS:' + n for n in names) + '\nextendedKeyUsage=serverAuth\nbasicConstraints=critical,CA:false\nkeyUsage=critical,digitalSignature,keyEncipherment\nsubjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid,issuer\n')
        run(['openssl', 'req', '-new', '-newkey', 'rsa:2048', '-nodes', '-subj', '/CN=' + names[0], '-keyout', location / f'{name}.key', '-out', location / f'{name}.csr'], quiet=True)
        run(['openssl', 'x509', '-req', '-in', location / f'{name}.csr', '-CA', ca / 'ca.crt', '-CAkey', ca / 'ca.key', '-CAcreateserial', '-days', '365', '-extfile', ext, '-out', location / f'{name}.crt'], quiet=True)
    return location


def initialize_secrets(args):
    location = certificates(args)
    path = location / 'secrets.json'
    if not path.exists():
        existing = kub(args, 'get', 'secret', 'db-secret', '--ignore-not-found', '-o', 'name', quiet=True)
        if existing.strip():
            raise RuntimeError('Database credentials already exist. Restore the local settings file instead of regenerating credentials.')
        path.write_text(json.dumps({'database': secrets.token_hex(32), 'identity_database': secrets.token_hex(32), 'identity_admin': secrets.token_hex(24), 'root': base64.b64encode(secrets.token_bytes(32)).decode()}))
        path.chmod(0o600)
    values = json.loads(path.read_text())
    objects = [secret('db-secret', {'DB_USER': 'scheduler', 'DB_PASSWORD': values['database']}),
               secret('identity-db-secret', {'DB_USER': 'keycloak', 'DB_PASSWORD': values['identity_database']}),
               secret('identity-config', {'KC_DB_USERNAME': 'keycloak', 'KC_DB_PASSWORD': values['identity_database'], 'KC_BOOTSTRAP_ADMIN_PASSWORD': values['identity_admin']}),
               secret('scheduler-webhooks', {'WEBHOOK_SIGNING_ROOT_KEYS': json.dumps({'local': values['root']}), 'WEBHOOK_ACTIVE_SIGNING_ROOT_ID': 'local'}),
               secret('scheduler-trust', {'ca.crt': (LOCAL / 'ca/ca.crt').read_text()})]
    for name, target in [('dashboard', 'scheduler-dashboard-tls'), ('identity', 'identity-tls'), ('postgres', 'postgres-tls')]:
        objects.append(secret(target, {'tls.crt': (location / f'{name}.crt').read_text(), 'tls.key': (location / f'{name}.key').read_text()}, 'kubernetes.io/tls'))
    apply(args, objects)


def render(args, resource=None):
    with tempfile.TemporaryDirectory(prefix='scheduler-render-') as directory:
        directory = str(Path(directory).resolve())
        patch = {'apiVersion': 'kustomize.config.k8s.io/v1beta1', 'kind': 'Kustomization', 'namespace': args.namespace,
                 'resources': [os.path.relpath(ROOT / (resource or f'k8s/overlays/{args.profile}'), directory)],
                 'images': [{'name': name, 'newName': (args.image_prefix.rstrip('/') + '/' if args.image_prefix else '') + name, 'newTag': args.tag} for name in SERVICES]}
        if resource is None:
            settings = {}
            if args.profile == 'local':
                settings = {'AUTH_PUBLIC_URL': origin(args, 'dashboard'), 'OIDC_ISSUER_URL': origin(args, 'identity') + '/realms/scheduler', 'OIDC_CLIENT_ID': 'scheduler-dashboard', 'OIDC_BACKCHANNEL_URL': 'https://keycloak:8443', 'DB_SSLMODE': 'verify-full', 'DB_SSLROOTCERT': '/etc/scheduler/trust/ca.crt'}
            if args.settings:
                supplied = json.loads(Path(args.settings).read_text())
                if not isinstance(supplied, dict) or any(not isinstance(k, str) or not isinstance(v, str) for k, v in supplied.items()):
                    raise ValueError('Settings must be a JSON object with string keys and string values.')
                private = {'DB_PASSWORD', 'REDIS_PASSWORD', 'OIDC_CLIENT_SECRET', 'WEBHOOK_SIGNING_ROOT_KEYS'}
                if private.intersection(supplied):
                    raise ValueError('Credential values belong in Kubernetes Secrets, not rendered settings.')
                settings.update(supplied)
            if settings:
                patch['configMapGenerator'] = [{'name': 'app-config', 'behavior': 'merge', 'literals': [key + '=' + value for key, value in settings.items()]}]
                patch['generatorOptions'] = {'disableNameSuffixHash': True}
            if args.profile == 'local' or args.trust_secret:
                trust = {'name': 'trust', 'secret': {'secretName': args.trust_secret or 'scheduler-trust'}}
                mount = {'name': 'trust', 'mountPath': '/etc/scheduler/trust', 'readOnly': True}
                patch['patches'] = []
                for name in ['api-service', 'worker-service', 'notifier-service']:
                    obj = {'apiVersion': 'apps/v1', 'kind': 'Deployment', 'metadata': {'name': name}, 'spec': {'template': {'spec': {'volumes': [trust], 'containers': [{'name': name, 'env': [{'name': 'SSL_CERT_FILE', 'value': '/etc/scheduler/trust/ca.crt'}], 'volumeMounts': [mount]}]}}}}
                    patch['patches'].append({'patch': json.dumps(obj)})
                if args.profile == 'local':
                    pg = {'apiVersion': 'apps/v1', 'kind': 'StatefulSet', 'metadata': {'name': 'postgres'}, 'spec': {'template': {'spec': {'volumes': [{'name': 'tls', 'secret': {'secretName': 'postgres-tls', 'defaultMode': 0o640}}], 'containers': [{'name': 'postgres', 'args': ['postgres', '-c', 'ssl=on', '-c', 'ssl_cert_file=/tls/tls.crt', '-c', 'ssl_key_file=/tls/tls.key'] + POSTGRES_KEEPALIVES, 'volumeMounts': [{'name': 'tls', 'mountPath': '/tls', 'readOnly': True}]}]}}}}
                    patch['patches'].append({'patch': json.dumps(pg)})
        (Path(directory) / 'kustomization.yaml').write_text(json.dumps(patch))
        return run(['kubectl', 'kustomize', directory])


def objects(args, resource=None):
    return decode_objects(kub(args, 'create', '--dry-run=client', '--validate=false', '-f', '-', '-o', 'json', data=render(args, resource), sensitive=True))


def ingress(args, name, service, port):
    return {'apiVersion': 'networking.k8s.io/v1', 'kind': 'Ingress', 'metadata': {'name': name, 'annotations': {'traefik.ingress.kubernetes.io/router.entrypoints': 'websecure', 'traefik.ingress.kubernetes.io/router.tls': 'true'}}, 'spec': {'ingressClassName': 'traefik', 'tls': [{'hosts': [host(args, name)], 'secretName': 'scheduler-dashboard-tls' if name == 'dashboard' else 'identity-tls'}], 'rules': [{'host': host(args, name), 'http': {'paths': [{'path': '/', 'pathType': 'Prefix', 'backend': {'service': {'name': service, 'port': {'number': port}}}}]}}]}}


def wait_migration(args, name):
    deadline = time.monotonic() + 310
    while time.monotonic() < deadline:
        job = json.loads(kub(args, 'get', 'job', name, '-o', 'json'))
        status = job.get('status', {})
        if status.get('succeeded'):
            return
        if any(c['type'] == 'Failed' and c['status'] == 'True' for c in status.get('conditions', [])):
            raise RuntimeError('Migration failed; application rollout stopped. Inspect job/' + name + ' before retrying with a new release tag.')
        time.sleep(1)
    raise RuntimeError('Migration deadline exceeded; application rollout stopped.')


def deploy(args):
    print('Rendering release and checking configuration', flush=True)
    items = objects(args)
    settings = next(item['data'] for item in items if item['kind'] == 'ConfigMap' and item['metadata']['name'] == 'app-config')
    if args.profile == 'hosted':
        if not args.image_prefix or args.tag in ['dev', 'latest', 'v1'] or any('REPLACE_' in value for value in settings.values()):
            raise RuntimeError('Hosted deployment requires a registry prefix, release tag and complete settings JSON.')
        if settings.get('DB_SSLMODE') != 'verify-full' or settings.get('REDIS_TLS') != 'true':
            raise RuntimeError('Hosted store TLS cannot be disabled.')
        if settings.get('DEPLOYMENT_ENV') != 'hosted' or settings.get('AUTH_ALLOW_HTTP') == 'true' or any(not settings.get(key, '').startswith('https://') for key in ['AUTH_PUBLIC_URL', 'OIDC_ISSUER_URL']):
            raise RuntimeError('Hosted deployments require HTTPS dashboard and identity origins.')
        for name in ['db-secret', 'scheduler-webhooks']:
            kub(args, 'get', 'secret', name, '-o', 'name', quiet=True)
        if not args.network:
            raise RuntimeError('Hosted deployment requires an explicit egress NetworkPolicy file for stores, identity and approved receivers.')
    # Namespace and configuration first; application Deployments wait for migration.
    apply(args, [item for item in items if item['kind'] == 'Namespace'])
    if args.profile == 'local':
        initialize_secrets(args)
        realm = json.loads((ROOT / 'deploy/local/scheduler-realm.json').read_text())
        realm['clients'][0]['redirectUris'] = [origin(args, 'dashboard') + '/api/auth/callback']
        realm['clients'][0]['webOrigins'] = [origin(args, 'dashboard')]
        apply(args, [configmap('identity-realm', {'scheduler-realm.json': json.dumps(realm)}), configmap('identity-settings', {'KC_HOSTNAME': origin(args, 'identity')})])
    apps = [item for item in items if item['kind'] == 'Deployment' and item['metadata']['name'] in SERVICES]
    apply(args, [item for item in items if item not in apps and item['kind'] != 'Namespace'])
    print('Waiting for stores and identity', flush=True)
    if args.network:
        kub(args, 'apply', '-f', args.network)
    if args.profile == 'local':
        for name in ['postgres', 'redis', 'identity-db']:
            kub(args, 'rollout', 'status', 'statefulset/' + name, '--timeout=180s')
        kub(args, 'rollout', 'status', 'deployment/keycloak', '--timeout=300s')
    migration = objects(args, 'k8s/jobs')[0]
    suffix = re.sub('[^a-z0-9-]', '-', args.tag.lower())[:24] + '-' + hashlib.sha256(args.tag.encode()).hexdigest()[:8]
    migration['metadata']['name'] = 'db-migration-' + suffix
    migration['metadata'].pop('annotations', None)
    if args.profile == 'local' or args.trust_secret:
        spec = migration['spec']['template']['spec']
        spec['volumes'].append({'name': 'trust', 'secret': {'secretName': args.trust_secret or 'scheduler-trust'}})
        spec['containers'][0]['volumeMounts'].append({'name': 'trust', 'mountPath': '/etc/scheduler/trust', 'readOnly': True})
    print('Running release migration before application rollout', flush=True)
    existing = kub(args, 'get', 'job', migration['metadata']['name'], '--ignore-not-found', '-o', 'json', quiet=True)
    if existing.strip():
        old = json.loads(existing)
        if not old.get('status', {}).get('succeeded'):
            raise RuntimeError('A migration Job with this release tag exists but has not succeeded. Inspect it before retrying.')
    else:
        apply(args, [migration])
        wait_migration(args, migration['metadata']['name'])
    print('Rolling out applications', flush=True)
    apply(args, apps)
    for name in SERVICES[:-1]:
        kub(args, 'rollout', 'status', 'deployment/' + name, '--timeout=240s')
    if args.profile == 'local':
        kub(args, 'annotate', 'service/keycloak', 'traefik.ingress.kubernetes.io/service.serversscheme=https', 'traefik.ingress.kubernetes.io/service.serverstransport=identity@file', '--overwrite')
        apply(args, [ingress(args, 'dashboard', 'frontend', 3000), ingress(args, 'identity', 'keycloak', 8443)])
        print('Dashboard:', origin(args, 'dashboard'))
        print('Identity administration:', origin(args, 'identity'))
        print('Local CA:', LOCAL / 'ca/ca.crt')
    print('Deployment ready; no business users, teams or keys were seeded.', flush=True)


def build(args):
    if args.tag in ['latest', '']:
        raise RuntimeError('Choose a release tag; latest is not reproducible.')
    for name in SERVICES:
        image = (args.image_prefix.rstrip('/') + '/' if args.image_prefix else '') + name + ':' + args.tag
        if name == 'frontend':
            command = ['docker', 'build', '--pull', '-t', image, ROOT / 'frontend/dashboard']
        else:
            folder = 'db' if name == 'db-migration' else name
            command = ['docker', 'build', '--pull', '-t', image, '-f', ROOT / f'backend/{folder}/Dockerfile', ROOT / 'backend']
        print('Building', name, flush=True)
        log_path = LOCAL / f'build-{name}.log'
        with log_path.open('w') as log:
            result = subprocess.run([str(value) for value in command], stdout=log, stderr=subprocess.STDOUT)
        if result.returncode:
            raise RuntimeError('Image build failed: ' + str(log_path) + '\n' + log_path.read_text()[-3000:])
    if args.profile == 'local' and not args.skip_load:
        load_images(args)


def load_images(args):
    prefix = args.image_prefix.rstrip('/') + '/' if args.image_prefix else ''
    run(['kind', 'load', 'docker-image', '--name', args.cluster, *[prefix + name + ':' + args.tag for name in SERVICES]], quiet=True)


def bootstrap(args):
    if args.context != 'kind-' + args.cluster:
        raise RuntimeError('Bootstrap is restricted to the named scheduler cluster.')
    clusters = run(['kind', 'get', 'clusters'], quiet=True).split()
    if args.cluster not in clusters:
        config = {'kind': 'Cluster', 'apiVersion': 'kind.x-k8s.io/v1alpha4', 'networking': {'disableDefaultCNI': True, 'podSubnet': '192.168.0.0/16'}, 'nodes': [{'role': 'control-plane', 'extraPortMappings': [{'containerPort': 30080, 'hostPort': 8088, 'listenAddress': '127.0.0.1'}, {'containerPort': 30443, 'hostPort': 8443, 'listenAddress': '127.0.0.1'}]}, {'role': 'worker'}]}
        path = LOCAL / 'kind.json';path.write_text(json.dumps(config))
        print('Creating isolated cluster', args.cluster, flush=True)
        previous = run(['kubectl', 'config', 'view', '-o', 'jsonpath={.current-context}'], quiet=True).strip()
        try:
            run(['kind', 'create', 'cluster', '--name', args.cluster, '--image', 'kindest/node:v1.36.1', '--config', path], quiet=True)
        finally:
            if previous:
                run(['kubectl', 'config', 'use-context', previous], quiet=True)
    kindnet = kub(args, '-n', 'kube-system', 'get', 'daemonset/kindnet', '--ignore-not-found', '-o', 'name', quiet=True)
    if kindnet:
        if not args.adopt_empty_kindnet:
            raise RuntimeError('Existing kindnet does not enforce NetworkPolicy. Use --adopt-empty-kindnet only for an empty disposable cluster.')
        pods = json.loads(kub(args, 'get', 'pods', '-A', '-o', 'json'))['items']
        pvcs = json.loads(kub(args, 'get', 'pvc', '-A', '-o', 'json'))['items']
        if pvcs or any(p['metadata']['namespace'] not in ['kube-system', 'local-path-storage'] for p in pods):
            raise RuntimeError('Refusing CNI replacement: existing application pods or PVCs were found.')
        print('Replacing kindnet in the verified empty cluster with Calico', flush=True)
    calico = LOCAL / 'calico.yaml'
    if not calico.exists():
        run(['curl', '--fail', '--location', '--retry', '3', 'https://raw.githubusercontent.com/projectcalico/calico/v3.33.1/manifests/calico.yaml', '-o', calico], quiet=True)
    manifest = calico.read_text()
    controllers = json.loads(kub(args, '-n', 'kube-system', 'get', 'pods', '-l', 'component=kube-controller-manager', '-o', 'json'))['items']
    command = controllers[0]['spec']['containers'][0]['command']
    cidr = next(value.split('=', 1)[1] for value in command if value.startswith('--cluster-cidr='))
    if ',' in cidr:
        raise RuntimeError('This local bootstrap supports an IPv4 cluster only.')
    manifest = manifest.replace('# - name: CALICO_IPV4POOL_CIDR', '- name: CALICO_IPV4POOL_CIDR').replace('#   value: "192.168.0.0/16"', '  value: "' + cidr + '"')
    if kindnet:
        kub(args, '-n', 'kube-system', 'delete', 'daemonset/kindnet')
    run(['kubectl', '--context', args.context, 'apply', '--server-side', '-f', '-'], data=manifest, quiet=True)
    kub(args, '-n', 'kube-system', 'rollout', 'status', 'daemonset/calico-node', '--timeout=600s')
    kub(args, 'wait', '--for=condition=Ready', 'nodes', '--all', '--timeout=180s')
    if kindnet or args.adopt_empty_kindnet:
        for ns, deployment in [('kube-system', 'coredns'), ('local-path-storage', 'local-path-provisioner')]:
            kub(args, '-n', ns, 'rollout', 'restart', 'deployment/' + deployment)
            kub(args, '-n', ns, 'rollout', 'status', 'deployment/' + deployment, '--timeout=180s')
    certificates(args)
    apply(args, [{'apiVersion': 'v1', 'kind': 'Namespace', 'metadata': {'name': 'scheduler-system'}}])
    system = argparse.Namespace(**vars(args));system.namespace = 'scheduler-system'
    apply(system, [secret('scheduler-trust', {'ca.crt': (LOCAL / 'ca/ca.crt').read_text()})])
    kub(system, 'apply', '-f', ROOT / 'k8s/platform/ingress.yaml')
    kub(system, 'rollout', 'status', 'deployment/traefik', '--timeout=180s')
    print('Policy-enforcing cluster and HTTPS ingress ready.', flush=True)


def addons(args):
    """Private metrics/logs and the sole worker autoscaler in the local cluster."""
    if args.profile != 'local' or args.context != 'kind-' + args.cluster:
        raise RuntimeError('Local addons require the isolated kind context; hosted operators install their own controllers.')
    system = argparse.Namespace(**vars(args)); system.namespace = 'scheduler-system'
    rendered = run(['kubectl', 'kustomize', ROOT / 'k8s/observability']).replace('SCHEDULER_NAMESPACE', args.namespace)
    kub(system, 'apply', '-f', '-', data=rendered)
    apply(args, [
        {'apiVersion': 'rbac.authorization.k8s.io/v1', 'kind': 'Role', 'metadata': {'name': 'scheduler-metrics-discovery'}, 'rules': [{'apiGroups': [''], 'resources': ['pods'], 'verbs': ['get', 'list', 'watch']}]},
        {'apiVersion': 'rbac.authorization.k8s.io/v1', 'kind': 'RoleBinding', 'metadata': {'name': 'scheduler-metrics-discovery'}, 'roleRef': {'apiGroup': 'rbac.authorization.k8s.io', 'kind': 'Role', 'name': 'scheduler-metrics-discovery'}, 'subjects': [{'kind': 'ServiceAccount', 'name': 'prometheus', 'namespace': 'scheduler-system'}]}
    ])
    for name in ['prometheus', 'loki']:
        kub(system, 'rollout', 'status', 'statefulset/' + name, '--timeout=240s')
    kub(system, 'rollout', 'status', 'daemonset/fluent-bit', '--timeout=240s')
    print('Installing the pinned KEDA controller', flush=True)
    run(['helm', 'upgrade', '--install', 'keda', 'keda', '--repo', 'https://kedacore.github.io/charts', '--version', '2.21.2', '--kube-context', args.context, '--namespace', 'scheduler-system', '--set', 'prometheus.metricServer.enabled=false', '--wait', '--timeout', '10m'], quiet=True)
    scaling = run(['kubectl', 'kustomize', ROOT / 'k8s/keda']).replace('redis.scheduler.svc', 'redis.' + args.namespace + '.svc').replace('namespace: scheduler\n', 'namespace: ' + args.namespace + '\n')
    kub(args, 'apply', '-f', '-', data=scaling)
    kub(args, 'wait', '--for=condition=Ready', 'scaledobject/worker-service-scaled-object', '--timeout=120s')
    print('Private monitoring/log retention and KEDA are ready.', flush=True)


def main():
    os.umask(0o077)
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('command', choices=['bootstrap', 'build', 'load', 'render', 'deploy', 'addons', 'status'])
    p.add_argument('--cluster', default='scheduler-dev')
    p.add_argument('--context', default='')
    p.add_argument('--namespace', default='scheduler')
    p.add_argument('--profile', choices=['local', 'hosted'], default='local')
    p.add_argument('--tag', default='dev')
    p.add_argument('--image-prefix', default='')
    p.add_argument('--settings', help='JSON object of nonsecret ConfigMap values')
    p.add_argument('--network', help='Operator-approved hosted egress NetworkPolicy file')
    p.add_argument('--trust-secret', default='', help='CA Secret mounted at /etc/scheduler/trust; configure store CA paths in settings')
    p.add_argument('--adopt-empty-kindnet', action='store_true', help='Replace kindnet only after verifying the existing cluster has no application pods or PVCs')
    p.add_argument('--skip-load', action='store_true', help='Build while kind is stopped; run load after restarting the same nodes')
    args = p.parse_args();args.context = args.context or 'kind-' + args.cluster
    if not re.fullmatch(r'scheduler(?:-[a-z0-9-]+)?', args.namespace):
        p.error('Use a dedicated scheduler or scheduler-* namespace.')
    LOCAL.mkdir(parents=True, exist_ok=True)
    for command in ['kubectl', 'openssl']:
        if not shutil.which(command):p.error(command + ' is required')
    if args.command == 'render':print(render(args), end='')
    elif args.command == 'deploy':deploy(args)
    elif args.command == 'build':build(args)
    elif args.command == 'load':load_images(args)
    elif args.command == 'bootstrap':bootstrap(args)
    elif args.command == 'addons':addons(args)
    else:print(kub(args, 'get', 'pods,pvc,services'), end='')


if __name__ == '__main__':
    try:
        main()
    except (RuntimeError, ValueError) as error:
        raise SystemExit(str(error))
