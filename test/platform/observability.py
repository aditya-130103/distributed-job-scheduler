"""Verify real scrape targets, loaded alert rules and searchable lifecycle logs."""
from common import *
import subprocess
from urllib.parse import urlencode


def local_json(port, path, params=None):
    url = f'http://127.0.0.1:{port}' + path
    if params:
        url += '?' + urlencode(params)
    with urllib.request.urlopen(url, timeout=5) as response:
        return json.load(response)


def main(args):
    processes = []
    try:
        for service, port in [('prometheus', 39090), ('loki', 33100)]:
            remote = 9090 if service == 'prometheus' else 3100
            processes.append(subprocess.Popen(['kubectl', '--context', args.context, '-n', 'scheduler-system', 'port-forward', 'service/' + service,
                f'{port}:{remote}', '--address=127.0.0.1'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
        time.sleep(2)
        def healthy_targets():
            targets = local_json(39090, '/api/v1/targets')['data']['activeTargets']
            names = {t['labels'].get('app') for t in targets if t['health'] == 'up'}
            return {'api-service', 'worker-service', 'notifier-service'}.issubset(names)
        wait(healthy_targets, 'all application metric targets scraped', timeout=90)
        rules = local_json(39090, '/api/v1/rules')['data']['groups']
        assert len(rules) == 1 and len(rules[0]['rules']) >= 6
        assert all(r['health'] == 'ok' for r in rules[0]['rules'])
        snapshot = local_json(39090, '/api/v1/query', {'query': 'time() - max(scheduler_snapshot_timestamp_seconds)'})['data']['result']
        assert snapshot and float(snapshot[0]['value'][1]) < 30
        excess = local_json(39090, '/api/v1/query', {'query': 'database_pool_connections{state="total"} > ignoring(state) database_pool_connections{state="limit"}'})['data']['result']
        assert not excess, 'A database pool exceeded its configured limit'
        run(['kubectl', '--context', args.context, '-n', 'scheduler-system', 'exec', 'prometheus-0', '--', 'promtool', 'check', 'rules', '/etc/prometheus/rules/alerts.yaml'])
        run(['kubectl', '--context', args.context, '-n', 'scheduler-system', 'exec', '-i', 'prometheus-0', '--', 'promtool', 'test', 'rules', '/dev/stdin'], data=(ROOT / 'test/platform/alerts.test.yaml').read_text())
        ids = json.loads((OUT / 'runtime-results.json').read_text())['accepted']
        query = '{namespace="' + args.namespace + '"} |= "' + ids[-1] + '"'
        wait(lambda: bool(local_json(33100, '/loki/api/v1/query_range', {'query': query, 'limit': 10, 'since': '1h'})['data']['result']),
            'central lifecycle log for recovered job', timeout=120)
        print('PASS All services scraped, backlog snapshot fresh, alert rules healthy, recovered job found in private Loki logs', flush=True)
    finally:
        for process in processes:
            process.terminate()
            process.wait(timeout=10)


if __name__ == '__main__':
    main(arguments(__doc__))
