# Workflow loop examples — Runtime 0.2.0

Start with the [Postman and observation guide](../../../a2matex-plan/components/a2matex-runtime/integration/workflow_loop_manual_test.md).
It explains startup/authentication, compilation, run requests, controls, SSE and
read-only SQLite checks. No Postman script is required.

| Compilation file                                         | Behavior                                                                    | `devices[].inputs`         |
| -------------------------------------------------------- | --------------------------------------------------------------------------- | -------------------------- |
| [compile-finite-tap.json](compile-finite-tap.json)       | Initialize a Flow flag, Tap once, clear the flag, revisit Switch and finish | `{"continueRun":true}`     |
| [compile-forever-delay.json](compile-forever-delay.json) | Repeat Switch and Delay until stopped; no Android command                   | `{"iterationDelayMs":500}` |
| [compile-forever-tap.json](compile-forever-tap.json)     | Repeat Switch, Tap and explicit Delay until stopped                         | `{"iterationDelayMs":500}` |

Tap coordinates are literal **integer percentages** in `bindings.xPercent.value`
and `bindings.yPercent.value`. Both start at 50. Edit them in the compilation
request before compiling to choose a point in your test app. Current targeting
contracts do not accept WORKFLOW_INPUT coordinate bindings. The publisher edits
the graph; the run inputs above supply only the condition/duration.

The Delay is an explicit node for easy observation. Zero is accepted, but still
records a Delay visit. For an unpaced Tap/Switch graph, remove the Delay node,
redirect Tap's success edge to Switch, remove Delay's return edge and remove
iterationDelayMs from the schema and run inputs. Keep Switch's default → End.
There is no engine iteration cap or automatic post-delay.

Each compile file is a complete `{editorGraph,inputSchema}` body. For validation,
send only its editorGraph inside `{editorGraph: ...}`. For compilation, send the
whole file. Copy the returned runtimeIr object into
[run-request.template.json](run-request.template.json), replace its request ID
and serial, and use the exact inputs for your chosen file. **The template is not
ready to submit:** its empty IR and replacement strings must be replaced.

The finite trace with continueRun=true is:

`Start → initialize_flag → Switch → Tap → clear_flag → Switch → End`.

There are six authored nodes and seven successful attempts. With continueRun=false,
the trace is `Start → initialize_flag → Switch → End`, with no Tap. A fresh run
needs a new requestId; replaying an old request reads its saved execution.

Both forever files require a READY selected device for public run admission,
including the Delay-only file. Tests can use controlled device fixtures. Close
or cancel the previous active run before starting another scenario.

Runtime's version stays 0.2.0 throughout this loop milestone. These examples and
controlled tests do not establish native Windows, actual Android or overnight
performance acceptance. No personal serial, credential or Product key is included.
