# Reproducible platform and load validation

These checks run against a dedicated scheduler-check namespace. They create fixture identities/applications and deliberately replace pods, stop Redis and erase its queue. They refuse other namespaces and must never be redirected to presentation or production data.

## Run the checks

Install the platform using [the deployment guide](KUBERNETES.md), replacing the namespace with scheduler-check. For an existing cluster, also pass its name to dev/k8s.py and its kind context to the tests. Keep the HTTPS ingress tunnel open if the cluster has no host port mapping.

```bash
cd test/platform/browser
npm ci
npx playwright install chromium
cd ../../..
python3 test/platform/check.py --context kind-multi-node-cluster
python3 dev/k8s.py addons --cluster multi-node-cluster --namespace scheduler-check
python3 test/platform/observability.py --context kind-multi-node-cluster
python3 test/platform/load.py --context kind-multi-node-cluster
```

CHROME_PATH may select an existing Chrome executable. Browser certificate exceptions apply only to its isolated local test context; Python separately verifies the real TLS chain/hostname and checks rejection without the local CA. Login goes through Keycloak; it does not inject a scheduler session cookie.

Run check.py before installing KEDA, because the fault checks intentionally scale workers by hand. For a repeated check, temporarily remove the worker ScaledObject and restore it through addons afterward. The load runner itself removes and restores KEDA around fixed-worker experiments so two controllers never compete over replicas.

## Workloads and measurements

| Experiment | Traffic | What it establishes |
| --- | --- | --- |
| Fixed 1, 2, 4 workers | 240 HTTP jobs per run, 30 submissions/second, controlled receiver delay 400 ms | Queue/submit/completion latency and throughput as execution capacity changes |
| KEDA burst | At least 400 HTTP jobs, receiver delay one second | Scale-up within 1–5 replicas, complete reconciliation and return to one worker |
| Redis unavailable | Accept jobs while Redis has zero pods | Durable acceptance and publication after recovery |
| Total queue loss | Publish while workers are stopped, erase test Redis, restart workers | Reconstruct delivery obligations from PostgreSQL |
| Worker interruption | Kill a worker after it owns a slow execution | Lease expiry, fenced recovery and another attempt |
| Store replacement | Replace PostgreSQL/Redis pods | Same PVC UIDs, preserved database records and Redis marker |

CHECK_JOBS and CHECK_RATE adjust the fixed arrival workload within bounded test ranges. Each experiment records accepted/completed counts, submit p95, queue p95, completion p50/p95/p99, elapsed throughput, sampled worker CPU/memory and database connections. Kubernetes node summary metrics provide resource samples without installing a resource HPA. Database timestamps measure queue and completion time; host timers measure submission and experiment duration.

All accepted job IDs are reconciled against PostgreSQL. A missing or non-completed job fails a healthy workload experiment. Successful fault checks write sanitized results to .local/validation/runtime-results.json; load measurements go to load-results.json. Measurements from one host are not a production capacity ceiling or proof of multi-host resilience. Samples record how many worker pods have resource statistics; kubelet cache delays and short experiments can miss resource spikes even when every pod appears in a sample.

## Validation environment

The measurements use the existing four-node kind cluster, Kubernetes 1.36.1 and Calico, inside an ARM64 Podman VM with six shared CPUs and 8 GiB RAM. The presentation Compose platform also remains running. All kind nodes share that VM; four nodes are not four independent machines.

Each worker has eight execution slots, a 100m CPU/64 MiB request and a 500m CPU/256 MiB limit. The API limit is 200m/128 MiB; PostgreSQL is 500m/512 MiB. Service database pools are capped at eight connections. PostgreSQL and Redis use persistent local-path volumes. Requests use scoped application keys through the real HTTPS dashboard proxy; the receiver runs inside the isolated namespace.

## Measured results

All 1,360 jobs in this run completed. KEDA reached five workers and returned to one. Raw [load samples](validation/load-results.json) and [fault outcomes](validation/runtime-results.json) contain no credentials.

| Scenario | Completed | Submit p95 (s) | Queue p95 (s) | Completion p95 (s) | Completed/s | Peak DB connections |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| noop-burst | 240 | 0.312 | 0.920 | 0.947 | 81.55 | 24 |
| 1-workers | 240 | 0.014 | 4.630 | 5.032 | 17.71 | 24 |
| 2-workers | 240 | 0.017 | 0.949 | 1.353 | 26.05 | 32 |
| 4-workers | 240 | 0.019 | 0.923 | 1.326 | 25.50 | 43 |
| keda-burst | 400 | 0.415 | 19.755 | 20.757 | 17.00 | 57 |

| Scenario | Peak workers | Sampled CPU cores | Sampled memory (MiB) | Maximum pods with resource samples |
| --- | ---: | ---: | ---: | ---: |
| noop-burst | 1 | 0.001 | 6.63 | 1 |
| 1-workers | 1 | 0.020 | 9.46 | 1 |
| 2-workers | 2 | 0.020 | 17.78 | 2 |
| 4-workers | 4 | 0.033 | 30.69 | 4 |
| keda-burst | 5 | 0.016 | 15.14 | 5 |

Resource samples are cached kubelet observations and can lag new pods; the values above are not measured CPU/memory capacity ceilings. The raw data includes sample coverage and completion p50/p99.

## What the measurements show

One worker's eight slots can execute at most about 20 of these 400 ms calls per second before overhead. At 30 arrivals/second, its queue grows. Two workers reduce completion p95 from 5.03 seconds to 1.35 seconds. Four workers offer little further improvement at that same arrival rate; this workload does not establish their saturation limit.

The KEDA burst uses slower one-second calls and starts with one worker. It completes all 400 jobs and reaches five workers, with completion p95 of 20.76 seconds. Much of that time is queue wait while the autoscaler reacts. Tight burst-latency objectives may require prewarmed workers or a higher minimum; autoscaling cannot remove startup and metric-reconciliation delays.

The first fault/scale run exposed eight PostgreSQL sessions left by a force-killed worker. The local deployment now uses bounded server TCP keepalives, and a focused crash regression verified both execution recovery and release of the dead connections. The final load run observed at most 57 scheduler-role connections, including the measurement client. Hosted operators must configure equivalent database/pooler behavior.

Elapsed throughput includes submission and final completion detection. CPU/memory values are sampled observations, not reliable saturation peaks; use a longer steady workload and higher-frequency profiling for resource sizing. The no-op burst exercises a different bottleneck from the delayed HTTP runs and should not be compared as if the work were identical.

The runtime suite reconciled 30 jobs: 28 completed and two intentionally failed. It also verified real OIDC login/logout, allowed/denied network paths, trusted/untrusted TLS, store replacement preserving PVCs/data, durable acceptance during Redis outage and recovery from total queue loss. The worker crash recovered in 36.1 seconds; the focused connection-cleanup regression recovered its additional job in 36.3 seconds.

Backups, disk/node-loss restoration, multi-region operation, sustained soak testing and hosted-provider performance are outside this pass.
