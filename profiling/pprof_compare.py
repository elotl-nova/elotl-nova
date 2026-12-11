#!/usr/bin/env python3
# Copyright The Nova Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0

"""Compare pprof captures of two Nova builds, one or more runs per side.

    pprof_compare.py load|fleet <base_dirs> <cand_dirs> [base_label] [cand_label]

Dirs are comma-separated captures of run_pprof_load_kind.sh (load) or
run_fleet_pprof_kind.sh (fleet). Each metric is summarised per side as
median [min-max]; a change is flagged only when the medians differ by at
least the noise threshold and the run ranges don't overlap (2x the threshold
if a side has a single run).

Env: NOISE_PCT (default 10), CPU_NOISE_PCT (default 25), VERDICT_FILE
(receives "flagged" or "clean").
"""
import glob
import io
import os
import re
import statistics
import subprocess
import sys

NOISE = float(os.environ.get("NOISE_PCT", "10"))
CPU_NOISE = float(os.environ.get("CPU_NOISE_PCT", "25"))


MEMSTATS_KEYS = {"TotalAlloc", "Mallocs", "NumGC", "HeapAlloc", "HeapObjects"}


def memstats(path):
    """MemStats header of a heap?debug=1 dump -> {field: int}, {} if missing or truncated."""
    out = {}
    try:
        for line in open(path):
            m = re.match(r"# (\w+) = (\d+)$", line.strip())
            if m:
                out[m.group(1)] = int(m.group(2))
    except OSError:
        pass
    return out if MEMSTATS_KEYS <= out.keys() else {}


def read_int(path):
    try:
        return int(open(path).read().strip())
    except (OSError, ValueError):
        return None


def goroutines(path):
    if not os.path.exists(path):
        return None
    try:
        out = subprocess.run(["go", "tool", "pprof", "-top", "-nodecount=1", path],
                             capture_output=True, text=True, timeout=60).stdout
    except (OSError, subprocess.TimeoutExpired):
        return None
    m = re.search(r"of (\d+) total", out)
    return int(m.group(1)) if m else None


def build_id(d):
    for f in sorted(glob.glob(f"{d}/*goroutine*.prof")):
        try:
            out = subprocess.run(["go", "tool", "pprof", "-top", "-nodecount=1", f],
                                 capture_output=True, text=True, timeout=60).stdout
        except (OSError, subprocess.TimeoutExpired):
            return "?"
        m = re.search(r"Build ID: (\S+)", out)
        return m.group(1) if m else "?"
    return "?"


# --- per-run metrics ---------------------------------------------------------

LOAD_METRICS = [  # key, label, unit, noise
    ("duration", "Load duration (incl. delete drain)", "s", None),
    ("scheduler_cpu", "Scheduler CPU during load (cgroup)", "s", CPU_NOISE),
    ("scheduler_alloc", "Scheduler alloc during load", "MB", NOISE),
    ("scheduler_mallocs", "Scheduler mallocs during load", "k", NOISE),
    ("scheduler_gc", "Scheduler GC cycles during load", "", NOISE),
    ("scheduler_peak_heap", "Scheduler live heap at peak (post-GC)", "MB", NOISE),
    ("scheduler_peak_objects", "Scheduler live objects at peak", "k", NOISE),
    ("scheduler_heap", "Scheduler live heap after load (post-GC)", "MB", NOISE),
    ("scheduler_objects", "Scheduler live objects after load", "k", NOISE),
    ("scheduler_goroutines", "Scheduler goroutines after load", "", NOISE),
    ("agent_cpu", "Agent CPU during load (cgroup)", "s", CPU_NOISE),
    ("agent_alloc", "Agent alloc during load", "MB", NOISE),
    ("agent_mallocs", "Agent mallocs during load", "k", NOISE),
    ("agent_gc", "Agent GC cycles during load", "", NOISE),
    ("agent_peak_heap", "Agent live heap at peak (post-GC)", "MB", NOISE),
    ("agent_peak_objects", "Agent live objects at peak", "k", NOISE),
    ("agent_heap", "Agent live heap after load (post-GC)", "MB", NOISE),
    ("agent_objects", "Agent live objects after load", "k", NOISE),
    ("agent_goroutines", "Agent goroutines after load", "", NOISE),
]


def load_run(d):
    """One run_pprof_load_kind.sh capture -> {metric: value}; restarts drop affected metrics."""
    r = {}
    win = {}
    try:
        win = dict(l.strip().split("=", 1) for l in open(f"{d}/load_window.txt") if "=" in l)
        r["duration"] = int(win["end_epoch"]) - int(win["start_epoch"])
    except (OSError, KeyError, ValueError):
        pass
    for role in ("scheduler", "agent"):
        a, b = memstats(f"{d}/{role}_heap_loadstart.txt"), memstats(f"{d}/{role}_heap_loadend.txt")
        if a and b and b["TotalAlloc"] >= a["TotalAlloc"]:  # else restarted mid-load
            r[f"{role}_alloc"] = (b["TotalAlloc"] - a["TotalAlloc"]) / 2**20
            r[f"{role}_mallocs"] = (b["Mallocs"] - a["Mallocs"]) / 1000
            r[f"{role}_gc"] = b["NumGC"] - a["NumGC"]
        pk = memstats(f"{d}/{role}_heap_loadpeak.txt")
        if pk:
            r[f"{role}_peak_heap"] = pk["HeapAlloc"] / 2**20
            r[f"{role}_peak_objects"] = pk["HeapObjects"] / 1000
        if b:
            r[f"{role}_heap"] = b["HeapAlloc"] / 2**20
            r[f"{role}_objects"] = b["HeapObjects"] / 1000
        ca = read_int(f"{d}/{role}_cpu_usage_loadstart.txt")
        cb = read_int(f"{d}/{role}_cpu_usage_loadend.txt")
        if ca is not None and cb is not None and cb >= ca:
            r[f"{role}_cpu"] = (cb - ca) / 1e6
        g = goroutines(f"{d}/{role}_goroutine_loadend.prof")
        if g is not None:
            r[f"{role}_goroutines"] = g
    return r


FLEET_METRICS = [  # key, label, unit (per checkpoint), noise
    ("heap", "Live heap (post-GC)", "MB", NOISE),
    ("objects", "Live objects", "k", NOISE),
    ("alloc", "Idle alloc rate", "MB/min", NOISE),
    ("cpu", "Idle CPU (cgroup)", "m", CPU_NOISE),
    ("goroutines", "Goroutines", "", NOISE),
]


def fleet_points(d):
    """One run_fleet_pprof_kind.sh capture -> {ready_vclusters: {metric: value}}."""
    points = {}
    for w in glob.glob(f"{d}/window_settled-*.txt"):
        n = int(re.search(r"settled-(\d+)\.txt$", w).group(1))
        try:
            win = dict(l.strip().split("=", 1) for l in open(w) if "=" in l)
            secs = int(win["b_epoch"]) - int(win["a_epoch"])
        except (OSError, KeyError, ValueError):
            continue
        a = memstats(f"{d}/scheduler_heap_settled-{n}-a.txt")
        b = memstats(f"{d}/scheduler_heap_settled-{n}-b.txt")
        if secs <= 0 or not a or not b or b["TotalAlloc"] < a["TotalAlloc"]:
            continue  # incomplete window, or a restart inside it
        p = {
            "heap": b["HeapAlloc"] / 2**20,
            "objects": b["HeapObjects"] / 1000,
            "alloc": (b["TotalAlloc"] - a["TotalAlloc"]) / 2**20 / secs * 60,
        }
        ca = read_int(f"{d}/scheduler_cpu_usage_settled-{n}-a.txt")
        cb = read_int(f"{d}/scheduler_cpu_usage_settled-{n}-b.txt")
        if ca is not None and cb is not None and cb >= ca:
            p["cpu"] = (cb - ca) / secs / 1000  # µs/s -> millicores
        g = goroutines(f"{d}/scheduler_goroutine_settled-{n}-b.prof")
        if g is not None:
            p["goroutines"] = g
        points[n] = p
    return points


def slope(points, metric):
    xy = [(n, p[metric]) for n, p in points.items() if metric in p]
    if len(xy) < 2:
        return None
    mx = sum(x for x, _ in xy) / len(xy)
    my = sum(y for _, y in xy) / len(xy)
    den = sum((x - mx) ** 2 for x, _ in xy)
    return None if den == 0 else sum((x - mx) * (y - my) for x, y in xy) / den


# --- summary / verdict ---------------------------------------------------------

def summary(values):
    vals = [v for v in values if v is not None]
    if not vals:
        return None
    return statistics.median(vals), min(vals), max(vals), len(vals)


def fmt_num(v):
    if v is None:
        return "n/a"
    a = abs(v)
    if float(v).is_integer():
        return f"{v:.0f}"
    return f"{v:.0f}" if a >= 100 else f"{v:.1f}" if a >= 10 else f"{v:.2f}" if a >= 0.1 else f"{v:.3f}"


def fmt_side(s, unit):
    if s is None:
        return "n/a"
    med, lo, hi, n = s
    u = f" {unit}" if unit else ""
    return f"{fmt_num(med)}{u}" if n == 1 else f"{fmt_num(med)}{u} [{fmt_num(lo)}–{fmt_num(hi)}]"


FLAGS = []


def verdict(label, b, c, noise):
    """Δ of medians; flagged when beyond noise and the run ranges don't overlap."""
    if b is None or c is None:
        return "n/a"
    bm, blo, bhi, _ = b
    cm, clo, chi, _ = c
    if abs(bm) < 1e-9:
        return "n/a (baseline ≈0)"
    d = (cm - bm) / abs(bm) * 100
    s = f"{'+' if d >= 0 else '−'}{abs(d):.0f}%"
    if noise is None:
        return s
    if abs(d) < noise:
        return s + " (noise)"
    if b[3] < 2 or c[3] < 2:
        # A single run has no spread, so "ranges don't overlap" is almost always
        # true; demand twice the noise threshold instead.
        if abs(d) < 2 * noise:
            return s + " (single run, not flagged)"
    elif clo <= bhi and blo <= chi:
        return s + " (runs overlap)"
    FLAGS.append(f"{label} {s}")
    return f"**{s}** ⚠️"


def header(title, base_label, cand_label):
    print(f"## {title}: {base_label} vs {cand_label}")
    print()
    print("VERDICT_PLACEHOLDER")
    print()


def caveats(base_label, cand_label, base_dirs, cand_dirs, extra=()):
    print()
    print("### Notes")
    print(f"- {base_label}: {len(base_dirs)} run(s), build `{build_id(base_dirs[0])}` (Go build ID).")
    print(f"- {cand_label}: {len(cand_dirs)} run(s), build `{build_id(cand_dirs[0])}` (Go build ID).")
    print(f"- Values are median [min–max] over runs. Flagged (⚠️) only when |Δ| ≥ {NOISE:.0f}% "
          f"(memory/alloc/GC) or ≥ {CPU_NOISE:.0f}% (cgroup CPU) *and* the two sides' run ranges don't overlap "
          f"(with a single run on either side: ≥ 2× the threshold).")
    for e in extra:
        print(f"- {e}")


# --- modes -----------------------------------------------------------------------

def mode_load(base_dirs, cand_dirs, base_label, cand_label):
    base = [load_run(d) for d in base_dirs]
    cand = [load_run(d) for d in cand_dirs]
    header("Object-load performance", base_label, cand_label)
    print(f"| Metric | {base_label} | {cand_label} | Δ |")
    print("|---|---|---|---|")
    for key, label, unit, noise in LOAD_METRICS:
        b = summary(r.get(key) for r in base)
        c = summary(r.get(key) for r in cand)
        if b is None and c is None:
            continue
        print(f"| {label} | {fmt_side(b, unit)} | {fmt_side(c, unit)} | {verdict(label, b, c, noise)} |")
    caveats(base_label, cand_label, base_dirs, cand_dirs,
            ["Load duration is wall-clock on a shared runner; informational only.",
             "Periodic monitor profiles (`*_<N>.prof`) in the captures are for diagnosis only."])


def mode_fleet(base_dirs, cand_dirs, base_label, cand_label):
    base = [fleet_points(d) for d in base_dirs]
    cand = [fleet_points(d) for d in cand_dirs]
    if not any(base) or not any(cand):
        print("No complete settled-<N> idle-window checkpoints on one side.", file=sys.stderr)
        sys.exit(1)
    header("Fleet-scale performance", base_label, cand_label)
    # Flag on cost at the largest common fleet size: per-cluster slopes are
    # tiny at Kind scale, so point-to-point jitter swamps their % change.
    n_max = max(set.intersection(*(set(p) for p in base + cand if p)), default=None)
    if n_max is None:
        print("No fleet size measured on both sides.", file=sys.stderr)
        sys.exit(1)
    print(f"| Metric | {base_label} | {cand_label} | Δ at {n_max} vClusters | Per cluster (info) |")
    print("|---|---|---|---|---|")
    for key, label, unit, noise in FLEET_METRICS:
        b = summary(p.get(n_max, {}).get(key) for p in base)
        c = summary(p.get(n_max, {}).get(key) for p in cand)
        sb = summary(slope(p, key) for p in base)
        sc = summary(slope(p, key) for p in cand)
        per = f"{fmt_num(sb[0]) if sb else 'n/a'} → {fmt_num(sc[0]) if sc else 'n/a'}"
        print(f"| {label} | {fmt_side(b, unit)} | {fmt_side(c, unit)} | {verdict(label, b, c, noise)} | {per} |")
    print()
    print("### Per checkpoint (Ready vClusters), median over runs")
    print()
    print("| Ready vClusters | " + " | ".join(f"{l} ({u})" if u else l for _, l, u, _ in FLEET_METRICS) + " |")
    print("|---|" + "---|" * len(FLEET_METRICS))
    ns = sorted({n for p in base + cand for n in p})
    for n in ns:
        cells = []
        for key, _, _, _ in FLEET_METRICS:
            b = summary(p.get(n, {}).get(key) for p in base)
            c = summary(p.get(n, {}).get(key) for p in cand)
            bm = fmt_num(b[0]) if b else "n/a"
            cm = fmt_num(c[0]) if c else "n/a"
            cells.append(f"{bm} → {cm}")
        print(f"| {n} | " + " | ".join(cells) + " |")
    caveats(base_label, cand_label, base_dirs, cand_dirs, [
        "Flags use the largest fleet size both sides reached; per-cluster slopes are informational.",
        "A per-checkpoint trend that bends upward means super-linear growth with fleet size — worth a real scaletest.",
    ])


def main():
    if len(sys.argv) < 4 or sys.argv[1] not in ("load", "fleet"):
        print(__doc__, file=sys.stderr)
        sys.exit(2)
    mode = sys.argv[1]
    base_dirs = [d for d in sys.argv[2].split(",") if d]
    cand_dirs = [d for d in sys.argv[3].split(",") if d]
    base_label = sys.argv[4] if len(sys.argv) > 4 else "base"
    cand_label = sys.argv[5] if len(sys.argv) > 5 else "candidate"

    # Render into a buffer so the verdict line can go at the top.
    buf, real = io.StringIO(), sys.stdout
    sys.stdout = buf
    try:
        (mode_load if mode == "load" else mode_fleet)(base_dirs, cand_dirs, base_label, cand_label)
    finally:
        sys.stdout = real
    if FLAGS:
        v = f"**⚠️ {len(FLAGS)} change(s) beyond noise:** " + "; ".join(FLAGS)
    else:
        v = "**✅ No change beyond noise.**"
    print(buf.getvalue().replace("VERDICT_PLACEHOLDER", v), end="")
    if os.environ.get("VERDICT_FILE"):
        with open(os.environ["VERDICT_FILE"], "w") as f:
            f.write("flagged\n" if FLAGS else "clean\n")


if __name__ == "__main__":
    main()
