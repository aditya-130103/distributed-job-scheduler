"""Reproducible fixed arrivals and bursts; defaults are a laptop validation workload.

Run check.py first, then dev/k8s.py addons. Results contain no credentials.
CHECK_JOBS (default 240) and CHECK_RATE (default 30) tune the fixed experiments.
"""
from check import arguments, ROOT, OUT, run, kub, sql, apply, wait, submit, completed
from concurrent.futures import ThreadPoolExecutor
import json
import os
import threading
import time


def percentile(values, percent):
    values = sorted(values)
    return round(values[min(len(values) - 1, int((len(values) - 1) * percent))], 4)


def experiment(args, f, name, count, rate, delay, kind='http_call'):
    started = time.monotonic()
    timings, samples, errors = [], [], []
    stop = threading.Event()

    def sample():
        while not stop.is_set():
            try:
                pods = json.loads(kub(args, 'get', 'pods', '-l', 'app=worker-service', '-o', 'json'))['items']
                connections = int(sql(args, "SELECT count(*) FROM pg_stat_activity WHERE usename='scheduler'"))
                nodes = {p['spec'].get('nodeName') for p in pods} - {None}
                cpu, memory, measured = 0, 0, set()
                for node in nodes:
                    stats = json.loads(kub(args, 'get', '--raw', '/api/v1/nodes/' + node + '/proxy/stats/summary'))
                    names = {p['metadata']['name'] for p in pods}
                    for pod in stats.get('pods', []):
                        if pod['podRef']['namespace'] == args.namespace and pod['podRef']['name'] in names:
                            cpu += pod.get('cpu', {}).get('usageNanoCores', 0)
                            memory += pod.get('memory', {}).get('workingSetBytes', 0)
                            if 'usageNanoCores' in pod.get('cpu', {}) and 'workingSetBytes' in pod.get('memory', {}):
                                measured.add(pod['podRef']['name'])
                samples.append({'seconds': round(time.monotonic() - started, 2), 'workers': len(pods), 'database_connections': connections,
                    'workers_with_resource_stats': len(measured),
                    'worker_cpu_cores': round(cpu / 1e9, 3), 'worker_memory_mib': round(memory / 1048576, 2)})
            except Exception as error:
                errors.append(type(error).__name__)
            if stop.wait(2):
                break

    sampler = threading.Thread(target=sample, daemon=True); sampler.start()

    def send():
        start = time.monotonic()
        job = submit(f, kind, '?delay=' + str(delay))
        timings.append(time.monotonic() - start)
        return job

    futures = []
    try:
        with ThreadPoolExecutor(max_workers=32) as pool:
            for i in range(count):
                if rate:
                    time.sleep(max(0, started + i / rate - time.monotonic()))
                futures.append(pool.submit(send))
            ids = [future.result() for future in futures]
        completed(args, ids, timeout=300)
    finally:
        stop.set(); sampler.join(timeout=30)
    assert not errors, 'Resource sampling failed: ' + ', '.join(errors)
    assert len(set(ids)) == count
    values = ','.join("'" + job + "'" for job in ids)
    data = json.loads(sql(args, f"""WITH timings AS (
      SELECT j.id,j.status,extract(epoch FROM j.updated_at-j.created_at)::float8 total,
        extract(epoch FROM min(a.started_at)-j.created_at)::float8 queue
      FROM jobs j JOIN job_attempts a ON a.job_id=j.id WHERE j.id IN ({values}) GROUP BY j.id)
      SELECT json_build_object('accepted',count(*),'completed',count(*) FILTER(WHERE status='completed'),
        'completion_p50_seconds',percentile_cont(.5) WITHIN GROUP(ORDER BY total),
        'completion_p95_seconds',percentile_cont(.95) WITHIN GROUP(ORDER BY total),
        'completion_p99_seconds',percentile_cont(.99) WITHIN GROUP(ORDER BY total),
        'queue_p95_seconds',percentile_cont(.95) WITHIN GROUP(ORDER BY queue)) FROM timings"""))
    elapsed = time.monotonic() - started
    assert data['completed'] == count and samples
    data.update({'scenario': name, 'offered_rate': rate or 'burst', 'receiver_delay_seconds': delay,
        'submit_p95_seconds': percentile(timings, .95), 'wall_seconds': round(elapsed, 2),
        'completed_per_second': round(count / elapsed, 2), 'peak_workers': max(x['workers'] for x in samples),
        'peak_database_connections': max(x['database_connections'] for x in samples),
        'peak_worker_cpu_cores': max(x['worker_cpu_cores'] for x in samples),
        'peak_worker_memory_mib': max(x['worker_memory_mib'] for x in samples), 'samples': samples})
    data['peak_workers_with_resource_stats'] = max(x['workers_with_resource_stats'] for x in samples)
    data['complete_resource_samples'] = sum(x['workers_with_resource_stats'] == x['workers'] for x in samples)
    print(json.dumps({k: v for k, v in data.items() if k != 'samples'}), flush=True)
    return data


def main(args):
    f = json.loads((OUT / 'application.json').read_text())
    assert f['origin'].endswith(args.namespace + '.127.0.0.1.sslip.io:8443')
    count, rate = int(os.getenv('CHECK_JOBS', '240')), int(os.getenv('CHECK_RATE', '30'))
    assert 60 <= count <= 10000 and 1 <= rate <= 500
    scaler = json.loads(kub(args, 'get', 'scaledobject/worker-service-scaled-object', '-o', 'json'))
    for key in ['uid', 'resourceVersion', 'creationTimestamp', 'managedFields']:
        scaler['metadata'].pop(key, None)
    scaler.pop('status', None)
    results = []
    try:
        kub(args, 'delete', 'scaledobject/worker-service-scaled-object', '--wait=true')
        wait(lambda: not json.loads(kub(args, 'get', 'hpa', '-o', 'json'))['items'], 'autoscaler removed before fixed experiments')
        kub(args, 'scale', 'deployment/worker-service', '--replicas=1')
        kub(args, 'rollout', 'status', 'deployment/worker-service', '--timeout=180s')
        results.append(experiment(args, f, 'noop-burst', count, 0, 0, 'noop'))
        for replicas in [1, 2, 4]:
            kub(args, 'scale', 'deployment/worker-service', '--replicas=' + str(replicas))
            kub(args, 'rollout', 'status', 'deployment/worker-service', '--timeout=180s')
            results.append(experiment(args, f, str(replicas) + '-workers', count, rate, .4))
            (OUT / 'load-results.json').write_text(json.dumps(results, indent=2))
    finally:
        kub(args, 'scale', 'deployment/worker-service', '--replicas=1')
        apply(args, [scaler])
    kub(args, 'wait', '--for=condition=Ready', 'scaledobject/worker-service-scaled-object', '--timeout=120s')
    wait(lambda: json.loads(kub(args, 'get', 'deployment/worker-service', '-o', 'json'))['status'].get('replicas') == 1, 'KEDA baseline')
    autoscaled = experiment(args, f, 'keda-burst', max(count, 400), 0, 1)
    assert 2 <= autoscaled['peak_workers'] <= 5, 'KEDA did not scale within configured bounds'
    results.append(autoscaled)
    wait(lambda: json.loads(kub(args, 'get', 'deployment/worker-service', '-o', 'json'))['spec']['replicas'] == 1, 'KEDA returned to one worker', timeout=240)
    (OUT / 'load-results.json').write_text(json.dumps(results, indent=2))
    print('PASS Fixed-worker and KEDA experiments reconciled every accepted job; autoscaler returned to baseline', flush=True)


if __name__ == '__main__':
    main(arguments(__doc__))
