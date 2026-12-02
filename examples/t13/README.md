# Post-delay API example — Runtime 0.3.0

This example exercises the shared workflow runner. It does not send Tap or other
Android actions: Start → Delay A → Delay B → End. Each Delay has a 10 ms duration
and a 1000 ms post-delay. A READY selected device is still required by admission.

Use [local authentication](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md)
for Linux/Windows connection discovery and Bearer headers. For owned-process
startup/shutdown use the [managed Runtime guide](../../../a2matex-plan/components/a2matex-runtime/integration/managed_runtime.md).
Do not run a second Runtime against the same active SQLite store.

## 1. Start and connect

On Linux, from the Runtime repository:

```bash
make run
```

On Windows, after building/copying the Windows binary, from the repository:

```powershell
.\bin\win32-x64\a2matex-runtime.exe --config .\configs\config.yaml
```

Configure the installed ADB toolchain using the normal startup configuration.
Read the current `apiBaseUrl` and `sessionToken` from the connection file as the
authentication guide describes. In Postman define `baseUrl` as that URL
**including `/api/v1`**, and use Authorization → Bearer Token with the current token.
All JSON requests below use `Content-Type: application/json`.

Call `GET {{baseUrl}}/runtime-info`: expect `runtimeVersion: "0.3.0"`.
Refresh with `POST {{baseUrl}}/devices/refresh`, using no request body, then use
`GET {{baseUrl}}/devices` to copy the exact serial of a READY endpoint.

## 2. Compile and start

Open [compile-post-delay.json](compile-post-delay.json); it is intentionally
editable. POST its entire contents to `{{baseUrl}}/workflow-compilation`.
Expect VALID and a complete `runtimeIr` whose minimum is 0.3.0. Both `settle-a`
and `settle-b` contain `postDelayMs: 1000`; editor metadata is omitted.

Optional authoring validation uses `POST {{baseUrl}}/workflow-validation` with
only `{ "editorGraph": <the editorGraph object from the file> }`.

For `POST {{baseUrl}}/runs`, use this body, replacing the serial, UUID and IR:

```json
{
  "requestId": "a651574c-a2fd-41bb-9ed2-160674be84cd",
  "devices": [{ "adbSerial": "YOUR_EXACT_READY_SERIAL", "inputs": {} }],
  "runtimeIr": "REPLACE_THIS_STRING_WITH_THE_COMPLETE_COMPILED_IR_OBJECT"
}
```

The placeholder string is not executable IR. Paste the actual object without
quotes. Use a new UUID for a new run; reusing an identical request replays the
existing run instead of dispatching it again. Initial admission normally returns
201 with run/device IDs immediately. Save `runGroup.id` and `deviceExecutions[0].id`.

## 3. Observe results

| Request                                                                                    | Expected observation                                                       |
| ------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------- |
| `GET {{baseUrl}}/runs/{runGroupId}`                                                        | RUNNING while settling, then SUCCEEDED                                     |
| `GET {{baseUrl}}/device-executions/{deviceExecutionId}/attempts?afterSequence=0&limit=100` | Four ordinary attempts: start, settle-a, settle-b, end                     |
| `GET {{baseUrl}}/events` with `Accept: text/event-stream`                                  | Existing committed node/device/group events; no timer ticks or delay event |

Open SSE before starting if you want the initial events. A new stream without
`Last-Event-ID` starts at its connection-time watermark; it does not replay the
entire database. Reconnect with the last processed cursor while it is retained;
follow the normal snapshot/history repair if the cursor has expired.

After settle-a succeeds, its attempt is already SUCCEEDED and nextNodeId may be
settle-b. The successor has no RUNNING attempt until the delay expires.
The gap from settle-a's finishedAt to settle-b's startedAt is at least roughly
1000 ms, and the same applies from settle-b to End. Scheduling/checkpoint costs
can make it longer. The whole run is approximately two seconds plus normal work.

## 4. Pause, Resume and Cancel

Change settle-a's `postDelayMs` to 5000, compile again and start with a new UUID.
After its SUCCEEDED event, call:

```text
POST {{baseUrl}}/runs/{runGroupId}/actions
{ "action": "PAUSE" }
```

Pause may return 202 while settling. Poll the snapshot until PAUSED: it should
not wait the remaining five seconds. Resume with `{ "action": "RESUME" }`.
If five seconds since the original completion have already elapsed, the next
node can start immediately; otherwise only the remaining interval is waited.
The successful settle-a attempt is never recreated or invoked again.

Repeat with `{ "action": "CANCEL" }` during the wait. Expect CANCELLED, preserved
prior successful attempts and no successor dispatch. Stop from the owning app or
Ctrl+C in the standalone terminal when finished.

## 5. Zero, invalid values and boundaries

- Set the field to zero or remove it: compile omits it and adds no pacing. This
  acyclic flow's minimum returns to its definition-derived requirement.
- Use `-1`, `300001`, `1.5`, `"1000"` or null: validation/compilation rejects at
  the node policy path; no run or device command is created by those endpoints.
- A Delay node's duration and post-delay are additive. End ignores its own delay
  because it has no successor. Failure/retry delay is separate from success pacing.
- Post-delay does not verify UI navigation. A Tap succeeding means the normal
  command contract succeeded; resource existence/wait nodes are separate work.
- T14 owns the Studio form. A handler-only f-smoke invocation does not exercise
  this runner policy. Native Windows/real-device/overnight results are separate
  acceptance evidence, not implied by this example or a cross-build.
