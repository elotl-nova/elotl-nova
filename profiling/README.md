# Run profiling locally

Two ways to generate a pprof capture. Both need a local Kind Nova install
(`./systest/nova/setup_e2e_test_novactl.sh`) with pprof enabled at install
time:

```bash
NOVA_SCHEDULER_PPROF_ADDR=0.0.0.0:6060 \
NOVA_AGENT_PPROF_ADDR=0.0.0.0:6061 \
./systest/nova/setup_e2e_test_novactl.sh
```

(or `kubectl set env deployment/nova-scheduler|nova-agent NOVA_PPROF_ADDR=...`
on an already-running install)

## Option A: deterministic synthetic load (recommended)

What the perf-regression workflow uses — a fixed, scripted create → patch →
delete load, so captures are comparable build to build. See
[`run_pprof_load_kind.sh`](run_pprof_load_kind.sh) for the full story
(including the Mac/Docker-Desktop networking workaround it needs).

```bash
./profiling/run_pprof_load_kind.sh [iterations] [replicas]
```

Handles port-forwarding, the pprof-enabled preflight check, monitoring, and
capture in one call. Tunable via env vars — see the script header.

## Option B: the real e2e suite, made deterministic

Runs the actual functional test suite instead of a synthetic load — broader
and more realistic, but slower and heavier to set up. Useful when you want
pprof against the real workload shapes the e2e tests exercise, not just the
synthetic one. The suite normally runs shuffled and parallel (`t.Parallel()`
in several tests); disable both so runs are comparable:

```bash
./get_kind_kubeconfigs.sh
./profiling/pprof_monitor.sh &   # or in a second console

GO_TEST_SHUFFLE_SEED=off ./systest/nova/run_tests_novactl.sh \
  -parallel=1 -timeout=240m \
  -skip "TestKnativeStack|TestSkyRay|TestYugabyteStack" | tee test_output.log
```

# Analyze

Install
```bash
go install github.com/google/pprof@latest

- macOS: brew install graphviz
- Ubuntu/Debian: sudo apt-get install graphviz
- Windows: Download via winget install Graphviz.Graphviz or the official site
```

Examples below use `pprof_monitoring_1/` as a placeholder — swap in your own
capture dir (Option A: `profiling/pprof_local_<timestamp>/`; Option B:
whatever you passed `pprof_monitor.sh`).

## CPU Profile Analysis

```bash
# Top functions for specific sample
go tool pprof -top -nodecount=10 profiling/pprof_monitoring_1/agent_cpu_1.prof
go tool pprof -top -nodecount=10 profiling/pprof_monitoring_1/scheduler_cpu_1.prof

# Compare two samples
go tool pprof -base profiling/pprof_monitoring_1/agent_cpu_1.prof profiling/pprof_monitoring_1/agent_cpu_10.prof

# Interactive analysis
go tool pprof profiling/pprof_monitoring_1/agent_cpu_6.prof
# Then use commands: top, list <function>, web (if graphviz installed)
```

## Heap Profile Analysis

```bash
# Top memory allocations from heap profiles
grep -A 2 "^[0-9]*:" profiling/pprof_monitoring_1/agent_heap_1.txt | head -20
grep -A 2 "^[0-9]*:" profiling/pprof_monitoring_1/scheduler_heap_1.txt | head -20

# Compare memory growth between samples
wc -l profiling/pprof_monitoring_1/agent_heap_*.txt
wc -l profiling/pprof_monitoring_1/scheduler_heap_*.txt
```

## Quick Summary Script

```bash
# Analyze all samples
for i in {1..10}; do
  echo "=== Agent CPU #$i ==="
  go tool pprof -top -nodecount=3 profiling/pprof_monitoring_1/agent_cpu_$i.prof 2>/dev/null | head -15
  echo "=== Scheduler CPU #$i ==="
  go tool pprof -top -nodecount=3 profiling/pprof_monitoring_1/scheduler_cpu_$i.prof 2>/dev/null | head -15
done
```

## Visual Analysis
Launch an interactive web UI at http://localhost:8080:
```bash
go tool pprof -http=:8080 pprof_monitoring/agent_cpu_*.prof
```

## Option C: fleet-scale load

Grows the number of Nova-connected vClusters (the axis `scaletest/` measures
on Azure/GKE) and measures nova-scheduler at each fleet size, with no
workload objects. Needs the Option A install plus the `vcluster` CLI; an
8-CPU host holds ~11 vClusters.

```bash
./profiling/run_fleet_pprof_kind.sh <total_vclusters> [batch_size]
```

## Comparing captures

```bash
./profiling/compare_pprof_runs.sh <base_dir>[,...] <candidate_dir>[,...] [base_label] [candidate_label]
./profiling/compare_fleet_pprof_runs.sh <base_dir>[,...] <candidate_dir>[,...] [base_label] [candidate_label]
```

Only exact snapshots are compared: load start/peak/end (forced-GC MemStats,
cgroup CPU) for Option A, and idle windows at each fleet size for Option C,
flagged at the largest fleet size. Periodic monitor profiles are for diagnosis.
Several dirs per side give median [min–max]; a change is flagged ⚠️ only if
it exceeds `NOISE_PCT` (10%, memory/alloc/GC) or `CPU_NOISE_PCT` (25%, CPU)
and the runs don't overlap. Same-build runs on Kind agree within ~±4%
(alloc/GC) and ~±12% (CPU).

## A/B of two refs (what CI runs)

```bash
./profiling/perf_ab.sh <load|fleet> <base_ref> <candidate_ref> [runs_per_side]
```

Builds both refs, creates Kind clusters once, and alternates base/candidate
runs with a fresh install each, so host drift hits both sides equally.
`.github/workflows/perf_regression.yml` runs it weekly (main vs the latest
`nova-v*` tag) and on demand. On Apple Silicon set
`DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64`.
