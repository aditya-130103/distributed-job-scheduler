# Distributed Job Scheduler — TODO

- [ ] PersistentVolumeClaim for Postgres — data is lost on pod restart currently
- [ ] Liveness and Readiness probes on all deployments
- [ ] Namespace isolation — move all resources to a dedicated `job-scheduler` namespace
- [ ] NetworkPolicy — restrict pod-to-pod traffic
- [ ] SSE endpoint — upgrade 5s polling to server-sent events push
- [ ] Ingress — expose `dashboard.scheduler.local` via nginx-ingress in kind
- [ ] Retry job — needs `POST /jobs/{id}/retry` endpoint
- [ ] scheduler-service — cron scheduling, priority queues, rate limiting, job dependency chains
