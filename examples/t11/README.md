# Loop performance checks — Runtime 0.2.0

## What this runs

This is a developer/QA measurement harness. Run it from the Runtime repository
with Go installed. You do **not** need a running Runtime server, Postman, a
session token or an emulator for the controlled checks.

The harness compiles a valid graph, starts one group on controlled devices,
uses real SQLite checkpoints/retention and calls the authenticated APIs over a
temporary loopback listener. It never shares the ordinary Runtime database or
port. It does not change the installed application's configuration.

| Command/mode       | Device commands?            | Purpose                                                                                                      |
| ------------------ | --------------------------- | ------------------------------------------------------------------------------------------------------------ |
| Focused acceptance | No                          | About two seconds: verifies the measuring tools, five workers, HTTP/SSE and controls                         |
| `short`            | No                          | About seven minutes: five workers, SSE variations, rates, controls, full screenshot budgets and large graphs |
| `soak`             | No                          | At least 15 minutes warm-up plus 8–12 hours: observes the same run's steady storage/RAM                      |
| `android`          | **Yes, explicitly enabled** | One chosen device: measures unpaced absolute-pixel Tap/Switch and controls                                   |

Normal test runs skip the three measurement modes unless `A2MATEX_T11_MODE` is
set. The focused acceptance check still runs. Run performance measurements
without concurrent builds/benchmarks and without the race detector. Use race
checks separately for correctness.

## 1. Start with the focused acceptance check

Linux or Windows, from `a2matex-runtime/`:

```text
go test -buildvcs=false ./internal/api -run "^TestLoopPerformanceAcceptance$" -count=1 -timeout=60s -v
```

Expect the three acceptance groups to pass. They cover mode/report handling,
bounded metric storage, and real HTTP execution with concurrent workers,
fast/slow SSE readers and Pause/Resume/Cancel. They use temporary stores only.
An inability to bind loopback sockets is an environment restriction; it is not
evidence that Runtime execution or SQLite failed.

## 2. Run controlled measurements

Linux:

```bash
A2MATEX_T11_MODE=short go test -buildvcs=false ./internal/api \
  -run '^TestLoopPerformanceShort$' -count=1 -timeout=30m -v
```

PowerShell:

```powershell
$env:A2MATEX_T11_MODE = "short"
go test -buildvcs=false ./internal/api -run "^TestLoopPerformanceShort$" -count=1 -timeout=30m -v
Remove-Item Env:A2MATEX_T11_MODE
```

The main case requests **2 cycles/second on each of five controlled workers**.
A cycle includes Tap and Switch with confirmed outcomes. The short run includes
zero, one and two SSE-consumer cases. The one-consumer case has three measured
60-second windows; warm-up is labelled separately.

The same command also checks pure Switch cancellation/fairness, screenshot
file/byte budgets and download pins, and valid/invalid graphs at the execution
size limit. Screenshot images are generated test data, never device captures.
Both the real 1,024-file and 256 MiB budgets are used; allow temporary disk space
for that test. All fixture files are cleaned up through the existing lifecycle.

Console lines show case, duration, per-worker rates, visit rate, retained event
count, eligible attempt backlog and DB+WAL bytes. A target breach fails the test
and is recorded in the result. Inspect failed windows instead of choosing only
the fastest result.

## 3. Find and read the result files

The test prints:

```text
T11 result directory: <absolute directory>
```

That directory survives temporary-store cleanup and contains:

- `results.json`: build/host classification, graph hashes, measured windows,
  per-operation p50/p95, checks and explicitly Pending acceptance.
- `samples.csv`: timestamped memory, CPU/write counters where available,
  database/WAL/SHM sizes, detailed retention counts and artifact usage.

Open those files in an editor or spreadsheet. Set `A2MATEX_T11_OUTPUT_DIR` to
choose a parent directory; every invocation creates a new child directory and
does not replace an earlier report. No package/workflow secrets or credentials
are included. Delete old measurement directories yourself when no longer needed;
they are test evidence, not the customer's retained Runtime data.

How to interpret the data:

- Rates are per worker. Five workers at roughly 2 cycles/s is the controlled
  target; it is not a promise about five actual emulators.
- Checkpoint calls include writer waiting. Repository transactions and SQL
  callbacks have separate metrics; subtracting their p95 values does not
  measure mutex or fsync latency.
- HTTP action acceptance and control settlement are different measurements.
  Duplicate acknowledgements are counted separately from accepted actions.
- Latency storage keeps the latest 4,096 samples per operation. Count and
  overwritten values identify a tail-window percentile.
- `PostGC=true` rows include detailed SQL/artifact inventory. Other rows sample
  process/file usage only; `-1` in detailed count fields means not sampled.
- DB+WAL is retained physical storage. OS write bytes are cumulative I/O.
  Allocated bytes are cumulative allocation churn; live heap/RSS are different.
- RSS/CPU include the in-process clients and sampler, not just the Runtime
  worker. Windows optional process counters remain unavailable rather than
  being reported as zero. CPU time is cumulative seconds, not utilization %.
- A short case that never prunes the replay window cannot prove a storage
  plateau. Detailed history can expire while the same run continues.
- A filtered `-run` command measures only its selected subcases. Missing cases
  are not accepted merely because that filtered command passes.

Attach OS/filesystem, CPU/RAM, power mode, host load and any relevant configuration
to a shared report. The original T02 report remains a separate acyclic baseline.

## 4. Run the controlled sustained check separately

Use this only when the host can remain awake and the working tree/build is fixed.
No actual Android endpoint is required for this controlled mode.

Linux:

```bash
A2MATEX_T11_MODE=soak A2MATEX_T11_DURATION=8h \
  go test -buildvcs=false ./internal/api \
  -run '^TestLoopPerformanceSoak$' -count=1 -timeout=9h -v
```

PowerShell:

```powershell
$env:A2MATEX_T11_MODE = "soak"
$env:A2MATEX_T11_DURATION = "8h"
go test -buildvcs=false ./internal/api -run "^TestLoopPerformanceSoak$" -count=1 -timeout=9h -v
Remove-Item Env:A2MATEX_T11_MODE
Remove-Item Env:A2MATEX_T11_DURATION
```

The duration accepts 8h through 12h and excludes warm-up. Use an outer test
timeout of 13h for 12h. Warm-up must actually exercise event pruning and drain
healthy backlog; otherwise the test stops without claiming steady acceptance.
The steady run uses five paced workers, one SSE consumer and bounded history
reads. Mid-run and final controls preserve the run identity. Pause windows are
outside measured steady windows.

Compare first/last steady-hour post-GC heap medians and the sampled live DB/WAL
peaks/backlog, not just the final file size after shutdown. The final controls
must still settle. Keep the full minute summary; a final successful Tap is not
overnight evidence.

Normal completion shuts down workers/readers and exports results. On a forced
kill or machine sleep/crash, the most recently flushed files are partial evidence.
Do not label an interrupted run as an eight-hour pass.

## 5. Measure a real Android endpoint only when explicitly selected

First verify a harmless finite Tap on the selected emulator/test app using the
[editable loop/API guide](../../../a2matex-plan/components/a2matex-runtime/integration/workflow_loop_manual_test.md).
Use one exact serial shown by your ADB executable. Coordinates are absolute
pixels that you choose for that device; no serial or coordinate is guessed.

Linux example — replace the marked values before running:

```bash
export A2MATEX_T11_MODE=android
export A2MATEX_T11_ADB_EXECUTABLE="$HOME/Documents/platform-tools/adb"
export A2MATEX_T11_ADB_SERIAL="REPLACE_WITH_EXACT_SERIAL"
export A2MATEX_T11_TAP_X="REPLACE_WITH_X"
export A2MATEX_T11_TAP_Y="REPLACE_WITH_Y"
export A2MATEX_T11_ALLOW_DEVICE_COMMANDS=1
go test -buildvcs=false ./internal/api \
  -run '^TestLoopPerformanceAndroid$' -count=1 -timeout=15m -v
unset A2MATEX_T11_MODE A2MATEX_T11_ALLOW_DEVICE_COMMANDS
```

PowerShell example — replace the marked values before running:

```powershell
$env:A2MATEX_T11_MODE = "android"
$env:A2MATEX_T11_ADB_EXECUTABLE = "C:\path\to\platform-tools\adb.exe"
$env:A2MATEX_T11_ADB_SERIAL = "REPLACE_WITH_EXACT_SERIAL"
$env:A2MATEX_T11_TAP_X = "REPLACE_WITH_X"
$env:A2MATEX_T11_TAP_Y = "REPLACE_WITH_Y"
$env:A2MATEX_T11_ALLOW_DEVICE_COMMANDS = "1"
go test -buildvcs=false ./internal/api -run "^TestLoopPerformanceAndroid$" -count=1 -timeout=15m -v
Remove-Item Env:A2MATEX_T11_MODE
Remove-Item Env:A2MATEX_T11_ALLOW_DEVICE_COMMANDS
```

This invokes the real Tap handler/ADB adapter with maxAttempts=1, an unpaced
Tap/Switch loop, then controls the same execution. Missing opt-in/configuration
fails before dispatch. ADB command success does not prove a particular game's
reward or UI state changed. On lost/failed transport the case fails; it never
globally restarts ADB or retries an ambiguous side effect.

## 6. Completion boundaries

The controlled short run does not accept overnight behavior, actual Android
throughput, independent real-device capacity, Studio UI behavior or native
Windows execution. Those have separate evidence. Product renewal/expiry and
managed-process owner-loss guarantees reuse the existing focused suites; this
harness does not replace the Backend authorization flow or add Product SSE.

See the [implementation and acceptance specification](../../../a2matex-plan/workflow_automation_improvements/t11_loop_performance_and_soak.md)
for the unchanged thresholds and evidence checklist. Runtime remains 0.2.0.

## Integrated automation profile

The default `A2MATEX_T11_PROFILE=core` preserves the existing Tap/Switch baseline.
`integrated` adds the actual Check Element, Read Text and Set Variable handlers,
100 ms Tap post-delay and the combined Switch loop from [the editable example](../t23/README.md).
Its query adapter is controlled test data; it sends no Android commands.

Run the integrated short matrix from the Runtime directory:

```bash
A2MATEX_T11_MODE=short A2MATEX_T11_PROFILE=integrated go test -buildvcs=false ./internal/api \
  -run '^TestLoopPerformanceShort$' -count=1 -timeout=30m -v
```

PowerShell:

```powershell
$env:A2MATEX_T11_MODE = "short"
$env:A2MATEX_T11_PROFILE = "integrated"
try {
  go test -buildvcs=false ./internal/api -run "^TestLoopPerformanceShort$" -count=1 -timeout=30m -v
} finally {
  Remove-Item Env:A2MATEX_T11_MODE
  Remove-Item Env:A2MATEX_T11_PROFILE
}
```

The matrix uses five controlled workers, messages disabled/enabled and zero/one/
two SSE consumers. Each combination has 30 seconds warm-up and 60 seconds measured:
about nine minutes plus controls/cleanup. A core short run is separate; do not run
both concurrently or overlap them with builds/race tests.

The report adds Profile, GraphSHA256, MessagesEnabled, Consumers, dispatch/query/
committed-message counts and delivered publisher frames per window. Delivered
frames are summed across consumers; two readers can legitimately receive two
frames for the same committed message. Query timing and SSE delivery timing use
bounded distributions. SSE age includes stored timestamp quantization and local
client work; it is not Android business-action latency.

The integrated profile reports its achieved cycle rate without applying the
unpaced real-Android five-Tap/s target to a graph that intentionally waits and
captures. Shared latency/backlog/control checks remain visible. The 64 MiB fresh
core DB/WAL target is not silently redefined as a universal integrated storage
quota; inspect physical writes, reusable pages and retained-reference mix.

For a separately scheduled sustained run, the same integrated profile can be
selected with the existing explicit `soak` mode and 8h–12h duration configuration.
It keeps messages enabled and one reader throughout. Its 15-minute warm-up,
first/last steady-hour heap comparison and end controls remain required. No
ordinary acceptance or short command starts that run. Integrated with no mode,
unknown profiles and integrated Android mode reject; real-device combined testing
uses the explicit API workflow rather than inferred selectors.
