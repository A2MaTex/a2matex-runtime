# Combined automation acceptance

These editable Editor Graph requests combine Tap, post-delay, Check Element,
Read Text, Flow variables, Switch loops and Run messages. Use the current Runtime
0.3.0 build containing these features. This guide does not enable Product SSE.

## API inventory

`baseUrl` includes `/api/v1`, for example `http://127.0.0.1:6810/api/v1`.
All requests use the current local Runtime Bearer token.

| Purpose | Method and path |
| --- | --- |
| Actual readiness and supported handlers | GET runtime-info |
| Refresh ready Android devices | POST devices/refresh, no body |
| Validate/compile source | POST workflow-compilation |
| Start or replay a request | POST runs |
| Read immediate current state | GET runs/{runGroupId} |
| Ordered retained steps | GET device-executions/{deviceExecutionId}/attempts?afterSequence=0&limit=100 |
| Technical events and messages | GET events, Accept: text/event-stream, Last-Event-ID header |
| Pause/Resume/Cancel | POST runs/{runGroupId}/actions |
| Download retained PNG | GET artifacts/{artifactId} |

## 1. Prepare

Use the existing [startup and local authentication guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md).
A Studio-owned Runtime already holds its store; do not start a competing process.
After replacing its resource binary, fully close/reopen Studio. Runtime version
0.3.0 is shared by several builds, so record the actual binary hash as well.

Refresh devices and choose one exact READY serial. Open a harmless stable screen
with one uniquely identifiable, visible text resource ID. Use the Inspector to
get that ID and the text, and choose harmless Tap coordinates. Animated TikTok
feeds can make XML capture wait for idle; they are not a stable acceptance target.

The examples only read text. They do not need ADB Keyboard. Adding Input Text is
separate and uses the [Unicode setup guide](../../../a2matex-plan/components/a2matex-runtime/f_device_commands/f5_input_text.md#7-vietnamese-setup-and-manual-verification).

## 2. Compile the conditional loop

Copy `compile-integrated-loop.json` into Postman or a local experiment file, then
change the Tap node's literal x/y. The checked-in examples also back compiler
parity checks; edit a copy for personal coordinates. Deliberate checked-in example
changes require regenerating the independent Backend expectations. Its
`editor.name` helps you identify it; editor coordinates only control the canvas.
The Tap's `postDelayMs: 100` is the settling interval after confirmed completion.

POST the entire file to `{{baseUrl}}/workflow-compilation` with Content-Type
application/json. Expect validation VALID, formatVersion 1 and
minimumRuntimeVersion 0.3.0. Copy the returned runtimeIr object.

The flow is:

```text
Start -> Tap -> Check Element -> Presence Switch
                                true -> Read Text -> Set Flow latestText -> Exit Switch
                                                                        match -> End
                                                                      default -> Tap
                              default -> Set Flow missing -> End
```

Check uses the workflow input `resourceId`. Read uses the same ID. Exit compares
the newly assigned Flow latestText with workflow input `finishText`. There is no
numeric counter, expression evaluation or undeclared node type.

## 3. Start one pass and inspect it

Edit `run-request.template.json`:

1. Use a fresh UUID v4 for requestId and the exact ready adbSerial.
2. Set resourceId to the picked full resource ID.
3. For a predictable one-pass run, set finishText to its exact current text.
4. Paste the compiled IR object over runtimeIr: {}.
5. POST that body to `{{baseUrl}}/runs`.

Expect **201 Created**, a frozen admission cursor and QUEUED selected devices.
The run may have finished by the time you read that response. Save its cursor,
group ID and device-execution ID; GET the group to observe its current state.

Open `GET {{baseUrl}}/events` in another Postman request with the same Bearer,
Accept: text/event-stream and Last-Event-ID set to the **201 admission cursor**.
Send no body/query. Even fast startup messages replay. For the present-target
one-pass path expect these six publisher messages alongside the technical steps:

1. Workflow started
2. Tap dispatched
3. Element check completed
4. Text read
5. Value stored
6. Workflow finished

Expect eight successful attempts and final group SUCCEEDED. The Flow assignment
is proved by Exit taking its match branch; it is not a new persisted variable API.
Tap success text precedes its post-delay and means dispatch, not app-side success.

Repeat the identical accepted POST body/requestId: expect **200 OK**, the same
IDs/current snapshot and no new dispatch. To execute again, use a new UUID.

## 4. Loop, controls and reconnect

For a conditional continuing loop, choose a finishText not currently visible and
arrange for the selected test app's text to change eventually. A generic screen
need not change after a Tap; if the condition never matches it continues correctly.
Cancel it from Studio or the existing action API.

For an explicit forever example, compile `compile-forever-loop.json`. Its Exit
Switch tests literal true and routes back to Tap. It removes finishText from its
schema: **remove finishText from the run template's inputs** before starting it.
Keep only resourceId. A permanently present element continues until cancellation
or a genuine stop/failure; an absent element still takes the Missing branch.

POST to `{{baseUrl}}/runs/<groupId>/actions`:

```json
{"action":"PAUSE"}
```

Wait for settled PAUSED, then send RESUME and later CANCEL using the same shape.
202 means accepted; the later snapshot/event confirms settlement. 200 means the
requested target is already achieved. A pending/conflicting transition can return
409 with error and snapshot. Do not start a new run as a way to reconnect or resume.

Close SSE while the run advances. Reopen using the last **processed** cursor.
Unseen messages replay once; equal text from separate visits is expected. An
expired cursor returns 410 EVENT_CURSOR_EXPIRED: read a new snapshot and reconnect
from its cursor with a history-gap indication. Retention is recent history, not
an overnight archive. See the [Studio observation/control guide](../../../a2matex-plan/components/a2matex-runtime/integration/studio_observability.md).

## 5. Edge observations and acceptance

| Case | Expected result |
| --- | --- |
| Valid-format but absent resource ID | Check succeeds with exists=false; Missing/End run, Read does not; no `Element check failed` text |
| Multiple visible matches | Check accepts presence, but Read fails because its match is ambiguous |
| Empty visible text | Read succeeds with empty string; Exit compares that exact value |
| waitMs changed from 0 to 6000 | Check waits using a two-second gap after completed absent captures; one attempt/message for the invocation, not every probe |
| Read fails after a prior success | Current Read output is invalidated; STOP ends that device. A previously assigned Flow variable is not automatically erased. |
| Safe retryable pre-dispatch failure | Retry policy applies; no interim failure message; only final eligible outcome text |
| Parent Cancel/owner loss | Existing terminal/control behavior; no synthetic node failure message and no restart of old work |
| Messages removed | Same actions and technical progress; no publisher event |
| New run | Fresh variable/output scopes; old retained records do not resume it |

The automated controlled script exposes value-1, value-2 and done after three Tap
successes. It expects **three taps, 20 successful visits, six queries and 14
publisher messages per device**. Those counts are not expected on an arbitrary
phone app unless it deliberately exposes that same sequence.

Use a dedicated test store for read-only SQLite observation. Attempt sequence is
per device; SSE cursor is global. Publisher rows omit node/attempt IDs. A short
unpruned run permits exact counts; long runs intentionally prune old events and
eligible attempts. Full physical screenshot limits and pinned downloads are
covered by the existing opt-in artifact workload, not by changing your user store.

## 6. Controlled checks and performance reports

No Android commands are sent by the bounded acceptance check:

```bash
go test -buildvcs=false ./internal/api -run '^TestAutomationIntegratedAcceptance$' -count=1 -timeout=60s -v
```

It has four groups: combined execution, replay/controls, bounded metadata cleanup,
and harness/parity/report handoff. Artifact capacity/pins, Product privacy and
migration fault checks reuse the existing suites. Normal tests do not start a
soak or opt-in measurement.

For the core/integrated short comparison and explicit soak selection, use the
[existing measurement guide](../t11/README.md#integrated-automation-profile).
Measurement results are separate from native Windows, installed-Studio, actual
Android and 8–12-hour acceptance. Product message streaming remains deferred;
Development `/events` must not be used to expose Product data.
