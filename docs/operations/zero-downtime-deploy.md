# Zero-downtime deployment

This guide covers deploying new cleat worker versions without interrupting
running workflows. The strategy uses a blue/green deployment model: a new
worker pool starts alongside the old pool, the old pool is drained, and the
new pool handles all work before the old pool is removed.

> **Read this before using the guide for a release upgrade.** The procedure below runs the
> old and the new worker release side by side on one database. **That is not supported for
> 0.5.0 to 0.6.0:** stop every 0.5.0 worker first (see
> [Moving from 0.5.0 to 0.6.0](upgrading.md#automatic-migration-recommended)). For any
> other step it is **untested**, unless that release's notes say it is supported: no test in
> this repository runs two different releases against the same runs. Before 1.0 a minor
> release can change behaviour, so read the UPGRADE NOTES at the top of `CHANGELOG.md`.
> What is tested is draining one worker (SIGTERM, cleat#2285) and a worker starting against
> a schema ahead of it.

## Prerequisites

Before attempting a zero-downtime deployment, ensure:

- [ ] You have at least two worker instances (or enough capacity to run two
      pools side by side)
- [ ] Workers expose the admin API (`--api-addr` flag)
- [ ] Workers have adequate termination grace period (configured in your
      orchestrator)
- [ ] The draining worker's heartbeat interval allows timely reclaim of
      in-flight instances (default: 30 seconds)
- [ ] You have tested the procedure in a staging environment

## Blue/green deployment procedure

### Step 1: Deploy the new worker pool alongside the old

Start a new set of worker instances with the updated binary (or container
image) alongside the existing pool. Both pools connect to the same database.

```bash
# Old pool (blue) -- currently handling all workflows
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 20 --api-addr :8080

# New pool (green) -- starts alongside the old pool
cleat-worker-v2 --db "$CLEAT_DATABASE_URL" --concurrency 20 --api-addr :8081
```

In a Kubernetes environment, deploy the new pool as a separate deployment:

```yaml
# green-deployment.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cleat-worker-green
spec:
  replicas: 3
  selector:
    matchLabels:
      app: cleat-worker
      version: green
  template:
    metadata:
      labels:
        app: cleat-worker
        version: green
    spec:
      containers:
      - name: cleat-worker
        image: cleat/worker:2.0.0
        args:
        - --db=$(CLEAT_DATABASE_URL)
        - --concurrency=20
        - --api-addr=:8080
        ports:
        - containerPort: 8080
```

```bash
kubectl apply -f green-deployment.yaml
```

### Step 2: New workers connect to the same database

Both the blue and green pools connect to the same PostgreSQL database. They
share the same `workflow_defs`, `workflow_instances`, and `event_history`
tables. This is safe because:

- **Claim arbitration**: workers use `SELECT ... FOR UPDATE SKIP LOCKED` to
  claim instances. Each instance is claimed by exactly one worker, regardless
  of which pool the worker belongs to.
- **No coordination needed**: workers are stateless and do not communicate with
  each other. The database is the sole source of truth for workflow state.
- **Version compatibility**: untested across releases, and not supported for 0.5.0 to
  0.6.0; see the note at the top of this page and
  [Compatibility during coexistence](#compatibility-during-coexistence).

```bash
# Both pools point at the same database URL
export CLEAT_DATABASE_URL="postgres://user:pass@db-host:5432/cleat?sslmode=require"

# Blue pool (old)
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 20

# Green pool (new)
cleat-worker-v2 --db "$CLEAT_DATABASE_URL" --concurrency 20
```

### Step 3: Set old workers to drain

Once the new pool is healthy and accepting connections, instruct the old pool
to stop claiming new work. Use the admin API endpoint or send SIGTERM.

#### Using the admin API

The admin API provides a `/api/admin/drain` endpoint. When a worker receives a
`POST` to this endpoint, it immediately stops claiming new instances from the
database but continues executing its currently claimed in-flight workflows.

The endpoint does not exist unless the worker was started with `--enable-admin-api`
(it answers 404), and while that flag is on only an operator credential can call it: a tenant key gets `403`.
The calls below need `-H "Authorization: Bearer $CLEAT_OPERATOR_KEY"` (an admin-scoped operator key) when
authentication is on, which it is by default. Read [The admin API](admin-api.md) before enabling it.

```bash
# Drain a specific worker (by address)
curl -X POST -H "Authorization: Bearer $CLEAT_OPERATOR_KEY" http://blue-worker-1:8080/api/admin/drain

# Drain all workers in the blue pool (using orchestrator-aware addressing)
for worker in blue-worker-1 blue-worker-2 blue-worker-3; do
    curl -X POST -H "Authorization: Bearer $CLEAT_OPERATOR_KEY" "http://$worker:8080/api/admin/drain"
done
```

#### Using SIGTERM

SIGTERM stops claiming and waits for in-flight workflows to complete, up to
`--shutdown-grace` (default 20s), before exiting. See
[What SIGTERM does](#what-sigterm-does) for what happens to a workflow that is
still running when the grace ends.

```bash
# Send SIGTERM to all blue pool workers
pkill -TERM cleat-worker-v1
```

In Kubernetes, update the blue deployment's selector or scale it to zero:

```bash
# Option A: Scale blue deployment to zero
kubectl scale deployment cleat-worker-blue --replicas=0

# Option B: Remove the blue deployment
kubectl delete deployment cleat-worker-blue
```

#### What draining does

When a worker enters drain mode (either from the API or SIGTERM):

1. **Stop claiming**: the worker stops participating in the claim loop. It no
   longer runs `SELECT ... FOR UPDATE SKIP LOCKED` to acquire new instances.
2. **Continue execution**: the worker continues executing its currently claimed
   in-flight workflow instances. Each workflow runs to completion, fails, or
   suspends (awaiting a signal or timer).
3. **Heartbeat continues**: the worker continues to heartbeat for its claimed
   instances, preventing the reaper from reclaiming them prematurely.
4. **Release on completion**: as each in-flight workflow completes, the worker
   releases it by updating the instance status and clearing `assigned_to`.
5. **Exit after drain**: when using SIGTERM, the worker exits after all
   in-flight workflows complete or `--shutdown-grace` elapses. The admin API
   drain is a cordon and never exits the process.

#### What SIGTERM does

1. It stops claiming and starts reporting `/readyz` 503 `draining`.
2. It waits, for at most `--shutdown-grace` (default 20s; chart
   `worker.shutdownGrace`), for the workflows already running to finish. The
   worker stays fully alive during the wait: heartbeats continue, so no other
   worker reclaims a run this one is still executing, and a run that finishes
   is finalized normally. A second SIGTERM or SIGINT cancels at once.
3. When the wait ends the worker cancels what is left. **A run cut off this way
   is released, never failed.** It goes back to the queue with its durable
   history, and another worker replays it. The workflow is not told its call
   failed, so a workflow that compensates on error does not run its
   compensation, and a `defer` does not run its cleanup on the worker that is
   leaving.

What that costs, stated plainly:

- **A durable call that was still running when the grace ended can run twice.**
  The worker does not abort an HTTP call already in flight (it runs to its own
  timeout, 30s), and another worker may replay the step meanwhile. This is the
  same at-least-once contract as a crash. Give long-running calls an
  idempotency key, or raise `--shutdown-grace` (and the orchestrator's kill
  deadline with it) to cover your longest call. Cleat#2287 tracks releasing
  and stopping such calls at the grace boundary.
- **A genuine failure that lands during shutdown is delayed, not lost.** The
  run is released like any other and fails again, for real, on the worker that
  picks it up. A failure that happens *before* the grace ends is recorded as
  usual.
- **A stalled database defeats the release.** Its writes do not honour a
  deadline, so the orchestrator's SIGKILL at the end of its kill deadline is the
  backstop, and the run is then recovered by the reaper as after a crash.

The orchestrator's kill deadline must exceed the grace with room to spare:
`terminationGracePeriodSeconds` (Kubernetes chart default 60, `k8s/deployment.yaml`
60), `stop_grace_period` (the compose files here set 60s; Docker's own default is
10s and would cut the drain off), or `TimeoutStopSec` for systemd (its default is
90s).

Monitor drain progress:

```bash
# Check how many instances each worker still has
curl http://blue-worker-1:8080/health
# Response: {"status":"draining","workflows_running":3,...}
```

### Step 4: Wait for in-flight workflows to complete

Monitor the draining workers until they report zero running workflows.

```bash
# Poll until all blue workers report 0 running workflows
while curl -s http://blue-worker-1:8080/health | grep -q '"workflows_running":[1-9]'; do
    echo "Waiting for blue-worker-1 to drain..."
    sleep 5
done
```

For a large number of in-flight workflows, the drain can take minutes or hours,
depending on:

- **Workflow duration**: short-lived workflows drain quickly
- **Workflow with long timers**: workflows in `DurableSleep(24 * time.Hour)`
  do not complete quickly. These workflows are reassigned to the green pool
  after their heartbeat expires (see [Handling long-running workflows](#handling-long-running-workflows)).
- **Stuck workflows**: workflows awaiting external signals with long timeouts
  may not complete during the drain window

Monitor the health endpoint for each draining worker:

```json
{
    "status": "draining",
    "workflows_running": 5,
    "last_heartbeat": "2025-03-01T12:00:00Z",
    "database_connected": true
}
```

When `workflows_running` reaches 0, the drain is complete.

#### Handling long-running workflows

Workflows with long timers or signal waits may not complete within a reasonable
drain window, and there is one supported approach for them, Option A below. A
historical example follows it, kept so a reader who finds that SQL elsewhere knows
why not to run it.

**Option A: Wait for heartbeat expiry**

When the draining worker exits (after SIGTERM) or is stopped, its claimed
instances eventually miss heartbeats. The reaper reclaims them after the
heartbeat interval (default: 30 seconds) plus a grace period. The green pool
then picks them up and replays them from event history.

To facilitate this, configure a conservative drain timeout:

```bash
# SIGTERM with a generous drain timeout allows long-running workflows
# to complete naturally. Workflows that don't finish are reclaimed.
kill -TERM $(pgrep cleat-worker-v1)

# After the worker exits, the reaper in the green pool handles the rest
```

**Historical example: Pre-drain sticky-worker reset**

Use the graceful drain above. There is no supported API or CLI to clear
sticky workers. A manual reset bypasses the engine's claim protocol and
sticky-worker bookkeeping.

```sql
-- ILLUSTRATION: historical sticky-worker reset. Current schemas keep claim and sticky-worker columns in workflow_leases.
UPDATE workflow_instances
SET sticky_worker_id = NULL
WHERE sticky_worker_id IN (
    SELECT DISTINCT assigned_to
    FROM workflow_instances
    WHERE assigned_to LIKE 'blue-worker-%'
);
```

### Step 5: Remove old workers

Once all blue workers report zero running workflows, remove them:

```bash
# If using direct process management:
# The workers may already have exited after SIGTERM.
# Verify no blue workers remain:
pgrep cleat-worker-v1 || echo "Blue pool fully drained"

# If using Kubernetes:
kubectl delete deployment cleat-worker-blue

# If using systemd:
systemctl stop cleat-worker-blue
systemctl disable cleat-worker-blue
```

After removal, only the green pool (new version) is running:

```bash
# Verify the green pool is healthy
curl http://green-worker-1:8080/health
# Response: {"status":"ok","workflows_running":42,...}
```

### Step 6: Verify the deployment

```bash
# Check worker version
curl http://green-worker-1:8080/health | jq '.version'

# Verify workflows are progressing
curl http://green-worker-1:8080/metrics | grep cleat_workflows_completed_total

# Check no instances are stuck
curl http://green-worker-1:8080/api/workflows?status=running
```

## Rollback procedure

If the new worker version has a problem, roll back by reversing the blue/green
roles:

### Step 1: Restart the old worker binary

Start new instances of the previous worker version. These are the "blue"
workers coming back online:

```bash
# Start the old binary (or deploy old container image)
cleat-worker-v1 --db "$CLEAT_DATABASE_URL" --concurrency 20 --api-addr :8080
```

In Kubernetes:

```bash
kubectl scale deployment cleat-worker-blue --replicas=3
```

### Step 2: Drain the new pool

Use the admin API or SIGTERM to drain the green pool:

```bash
# Drain each green worker
for worker in green-worker-1 green-worker-2 green-worker-3; do
    curl -X POST -H "Authorization: Bearer $CLEAT_OPERATOR_KEY" "http://$worker:8080/api/admin/drain"
done

# Or send SIGTERM to the green pool
pkill -TERM cleat-worker-v2
```

### Step 3: Wait for drain

Monitor the green workers until all in-flight workflows have been reclaimed
or completed:

```bash
while curl -s http://green-worker-1:8080/health | grep -q '"workflows_running":[1-9]'; do
    sleep 5
done
```

The reaper in the blue pool will reclaim any instances that the green workers
release (either by completing or by heartbeat expiry).

### Step 4: Remove the new pool

```bash
# Remove the green deployment
kubectl delete deployment cleat-worker-green
```

### Step 5: Verify

```bash
curl http://blue-worker-1:8080/health
# Response: {"status":"ok","workflows_running":42,...}
```

## Compatibility during coexistence

### Worker binary compatibility

During the blue/green coexistence window, both worker versions connect to the
same database and execute workflows. The following must hold:

| Component | Compatibility requirement |
|-----------|--------------------------|
| Worker binary | **Untested across releases.** No test runs two different releases against the same runs, and before 1.0 a minor release can change behaviour. Not supported for 0.5.0 to 0.6.0: stop every 0.5.0 worker first. |
| Database schema | Must be compatible with the oldest worker in the pool. Migrate before starting the green pool, with `cleat-worker --migrate-only`: a worker no longer migrates on start, and a blue worker on an older binary starts against the newer schema (with a warning) rather than refusing. |
| WASM modules | WASM blobs are versioned in `workflow_defs`. Each instance runs the version recorded in `def_version`. **Nothing guarantees that a module built by one release runs on another.** A worker that meets a module whose `abi_version` is higher than its own logs a warning and runs it anyway, so a host call the module expects may be missing (cleat#1054). The ABI version is 1 in 0.5.0 and on the 0.6.0 development branch, so no module can declare a higher one yet. |
| CLI flags | A worker rejects a flag it does not know at startup, so an old worker fails on a flag a newer release added. Give each pool its own configuration. |

### Mixing worker versions

During the deployment window, the two pools handle a mix of workflow instances:

- **Blue pool (old)**: executes the instances it claimed before draining,
  plus any new instances claimed before it entered drain mode. Uses the old
  binary.
- **Green pool (new)**: executes newly claimed instances. Can also claim
  instances released by the blue pool during drain (if the instance's
  heartbeat expires before the blue worker finishes).

From the database's perspective, there is no distinction between pools. Each
instance is claimed by whichever worker wins the `SELECT ... FOR UPDATE SKIP
LOCKED` race.

### New workflows during deployment

New workflow instances created during the deployment window (via API or cron)
are claimed by whichever pool has capacity. Since both pools share the same
queue:

- If the blue pool has not yet entered drain mode, blue claims new instances
- If the blue pool is draining, only the green pool claims new instances
- This is transparent to the caller -- the API response includes the
  `workflow_id`, and the caller does not need to know which pool executes it

## Kubernetes-specific considerations

### Pod lifecycle

Use preStop hooks and proper terminationGracePeriodSeconds:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cleat-worker
spec:
  template:
    spec:
      terminationGracePeriodSeconds: 120
      containers:
      - name: cleat-worker
        image: cleat/worker:1.0.0
        lifecycle:
          preStop:
            exec:
              command:
              - /bin/sh
              - -c
              - |
                # Signal drain to the worker via the admin API
                curl -X POST -H "Authorization: Bearer $CLEAT_OPERATOR_KEY" http://localhost:8080/api/admin/drain
                # Wait for drain to complete or timeout
                sleep 60
```

### Keeping workers on separate nodes, and node drains

The Helm chart (`topologySpread` and `podDisruptionBudget` in `values.yaml`) and the raw manifests
(`k8s/deployment.yaml`, `k8s/pdb.yaml`) both ask the scheduler to keep worker pods on different nodes,
and carry a PodDisruptionBudget that lets a node drain evict one worker at a time (cleat#4439).

**Separate hardware needs at least two schedulable nodes, and nothing here can create the second one.** On a cluster with one node both workers run on it, with the default and with strict mode alike, so a requirement that the workers be on different machines is met only when the cluster has two or more nodes that can take a worker. Strict mode (below) is what refuses to start a worker rather than put it beside another one, and it does that only when a second node exists that cannot take the pod.

**The default spreads, but does not refuse.** It is a `topologySpreadConstraint` on
`kubernetes.io/hostname` with `maxSkew: 1` and `whenUnsatisfiable: ScheduleAnyway`, so a one-node
cluster, or one whose other nodes are full or cordoned, still starts every worker, together. Set
`topologySpread.whenUnsatisfiable=DoNotSchedule` (or edit the manifest) if you would rather have a
Pending pod than two workers on one node. It is a spread constraint rather than pod anti-affinity so the
autoscaler can still scale past the node count: with `maxSkew: 1`, three workers on two nodes is allowed,
where required anti-affinity would leave the third Pending. `topologySpread.zoneKey` adds a second
constraint on a zone label, a preference by default as well.

What it did, measured on a kind cluster (v0.25.0, one control-plane node plus two schedulable nodes,
two workers, 2026-11-23; the worker was a stand-in server answering `/readyz`, because placement and
eviction are the scheduler's and API server's and do not depend on what the container does):

| situation | constraint off | default (`ScheduleAnyway`) | strict (`DoNotSchedule`) |
|---|---|---|---|
| two healthy nodes | on two nodes, 15 of 15 installs | on two nodes, 15 of 15 | on two nodes, 1 of 1 |
| one of the two nodes cordoned | both on the one node | both on the one node, running | **second worker Pending** |
| a real one-node cluster | both run | both run | both run |

Read the first row for what it is: on a healthy cluster the scheduler's own default spreading already
separates two workers, and it did with the constraint off in 15 of 15 installs (10 of them with a filler pod
making one node look fuller, up to 96% of its memory requested), and with it on in 15 of 15. The constraint does not change that outcome. The likely reason, read from the scheduler's documentation and not
measured here, is that kube-scheduler applies its own default spread constraints (hostname with `maxSkew: 3`, zone
with `maxSkew: 5`, both soft) to the pods of a ReplicaSet that carry none of their own, so the soft default here
largely repeats what is already in force; the new behaviour is strict mode and the budget. It makes the requirement
explicit, it keeps working as the autoscaler adds pods, and strict mode is what turns "usually" into
"never". The last row is also the case people expect to go the other way: a single node is a single
topology domain, so strict mode has nothing to be uneven against and starts both workers. Strict mode
refuses only when another node exists and cannot take the pod; the scheduler's message then reads
`1 node(s) didn't match pod topology spread constraints`.

**The budget.** `maxUnavailable: 1` means a drain evicts one worker and waits for its replacement to be
Ready before it evicts the next. Measured with the Eviction API, two workers both Ready, evicting both
back to back: with the budget the second eviction was refused (`TooManyRequests: Cannot evict pod as it
would violate the pod's disruption budget`), without it both were accepted. A budget limits voluntary
disruptions only (a drain, a node-pool upgrade); a node that fails takes its pods regardless. With a
single replica, `maxUnavailable: 1` does not block the drain. The budget and the spread constraint select
the workers and leave out the migrate Job's pod (`app.kubernetes.io/component=migrate`), which carries the same
selector labels: measured with a Job pod labelled that way running next to two workers, a budget that did not
exclude it went to zero allowed disruptions and refused to evict a worker (a pod that had finished did the same),
and one that does exclude it allowed the eviction. A migration that fails leaves its Job and pod in place until the
next upgrade attempt (`hook-delete-policy: before-hook-creation,hook-succeeded`), so without the exclusion a failed
migration would refuse every voluntary eviction of a worker until then.

### Service routing

If you route traffic to workers via a Service (e.g., for the web UI or API),
ensure the Service selector matches only the active pool:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: cleat-worker
spec:
  selector:
    app: cleat-worker
    version: green  # Only route to the active pool
```

During deployment, update the selector from `blue` to `green` after draining
confirms success, or keep a separate Service for each pool.

### Rollout strategies

For simple zero-downtime deployments, consider using a rolling update strategy
instead of blue/green if your deployment model allows it:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cleat-worker
spec:
  strategy:
    type: RollingUpdate
    rollingUpdate:
      maxSurge: 1
      maxUnavailable: 0  # Ensures no downtime
```

A rolling update replaces pods one at a time. Each old pod receives SIGTERM
from the kubelet, drains its workflows, and is replaced by a new pod. This is
simpler than blue/green but offers a slower rollback story (you must re-deploy
the old image).

## Monitoring during deployment

Monitor the following during a zero-downtime deployment:

```bash
# Workflow throughput (should remain steady)
curl http://green-worker-1:8080/metrics | grep cleat_workflows_started_total

# Worker health (both pools)
curl http://blue-worker-1:8080/health
curl http://green-worker-1:8080/health

# Stale instances (should be near zero)
curl http://green-worker-1:8080/metrics | grep cleat_workflows_reclaimed

# Database connection pool
curl http://green-worker-1:8080/health | jq '.database_connected'
```

## Related guides

- [Upgrading cleat](upgrading.md) -- worker binary upgrades, schema migrations,
  PostgreSQL upgrades, and rollback procedures
- [Disaster recovery](disaster-recovery.md) -- recovery from full database
  restore, RPO/RTO, and cross-region failover
- [Deploying to production](deploying-to-production.md) -- configuration,
  monitoring, health checks, and graceful shutdown
