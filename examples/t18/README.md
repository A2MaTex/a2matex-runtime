# Check Element manual demo — Runtime 0.3.0

Use one node to check whether a visible element exists, or wait for it to appear.
It queries the Android UI hierarchy using a full resource ID. No screenshot/OCR,
text read or Android input action is performed. Both true and false are successful
node outputs; use Switch to choose the next action.

## 1. Prepare Runtime and a test screen

Build/start Runtime with your selected YAML configuration and ADB path. Follow
[local authentication](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md)
for Linux/Windows connection-file discovery and Bearer headers. Avoid starting a
second Runtime against Studio's active store; use its owned instance or stop it
first. Do not copy credentials into a workflow.

In Postman define `baseUrl` as the current connection file's `apiBaseUrl`
(already includes `/api/v1`) and `sessionToken` as its current token. Use Bearer
Token `{{sessionToken}}` on every request and `Content-Type: application/json`
for JSON bodies.

1. `GET {{baseUrl}}/runtime-info`: expect version `0.3.0` and supported node
   `{"type":"android.check_element","runtimeHandler":"android.check_element"}`.
2. `POST {{baseUrl}}/devices/refresh`, then `GET {{baseUrl}}/devices`.
   Select a READY serial.
3. Open an authorized test screen without private data. Obtain a full resource ID
   from Studio's inspector or a UI hierarchy dump, for example
   `com.example:id/submit`. Games drawn on a surface may expose no such element.
   An element can have empty text and still exist.

## 2. Quick direct-handler smoke

Edit [smoke.json](smoke.json):

- `adbPath`: absolute executable path. Example Linux:
  `/home/dino/Documents/platform-tools/adb`; Windows JSON:
  `C:\\tools\\platform-tools\\adb.exe`.
- `adbSerial`: exact serial from `adb devices -l`, including IP and port when used.
- `selector_id`: a full resource ID on the selected test screen.
- `waitMs`: `0` for one capture; `10000` to search for up to ten seconds.

From the Runtime checkout on Linux or PowerShell:

```text
cd test_demo/f-smoke
go run . ../../examples/t18/smoke.json
```

The existing local smoke helper is Git-ignored. Its registry must include Check
Element; the API example below is independent of that helper. Expect:

```text
1. flow.start …
   OK {}
2. flow.delay …
   OK {"durationMs":1000}
3. android.check_element …
   OK {"exists":true}
4. flow.end …
   OK {}
```

Valid absence prints `OK {"exists":false}`. A query failure prints an error,
not false. Smoke calls handlers directly; it does not prove database checkpoints,
Switch routing or output binding. Use the API scenario for those observations.

## 3. Compile the workflow

`POST {{baseUrl}}/workflow-compilation`: send the **entire** contents of
[compile-check-element.json](compile-check-element.json).

```text
Start → Delay 1000 ms → Check Element → Switch
                                         ├─ exists equals boolean true → found → End
                                         └─ Default                    → missing → End
```

Expect `validation.status: "VALID"`, a full `runtimeIr` object with minimum
version `0.3.0`, and Check Element's default `timeoutMs: 330000`. Copy that complete
IR object. The two branch nodes are Set Variable nodes: `found` sets Flow
`elementFound` to true; `missing` sets it to false. They provide identifiable
branch steps without performing any action on the device.

The source has seven nodes; each successful run executes six, because only one
of found/missing is selected. The Switch compares an actual boolean, not a string.

## 4. Start the run

`POST {{baseUrl}}/runs` with this shape. Replace the IR placeholder **string** with
the complete returned JSON object, and replace serial/resource ID. Use a fresh
request UUID for each new observation; an identical UUID/body can replay a prior
run without executing again.

```json
{
  "requestId": "9ca26f47-6b6c-4a61-bb01-5a4c0f88432c",
  "devices": [
    {
      "adbSerial": "YOUR_DEVICE_SERIAL",
      "inputs": {
        "resourceId": "com.example:id/submit",
        "waitMs": 10000
      }
    }
  ],
  "runtimeIr": "REPLACE_WITH_COMPLETE_COMPILED_IR_OBJECT"
}
```

New admission returns immediately (202). Record `runGroup.id` and
`deviceExecutions[0].id` from the response. The request does not wait for the
search/run to finish.

Although `waitMs` is optional in the node contract, this example explicitly
binds it to a workflow input: supply it in the run request. To test omission,
remove the node's waitMs binding, recompile and omit that workflow input. A binding
to an unavailable value is an input error, not the handler's omission default.
The workflow input schema supports a string type, not a `pattern` keyword; the
node's installed input contract checks the full resource ID after resolution.

## 5. Observe the result

Poll `GET {{baseUrl}}/runs/{runGroupId}`. While checking, the group/device remain
active and Check has one RUNNING attempt. Then read:

```text
GET {{baseUrl}}/device-executions/{deviceExecutionId}/attempts?afterSequence=0&limit=100
```

For a visible element:

| Attempt node ID | Status    | Output                |
| --------------- | --------- | --------------------- |
| start           | SUCCEEDED | `{}`                  |
| settle          | SUCCEEDED | `{"durationMs":1000}` |
| check           | SUCCEEDED | `{"exists":true}`     |
| branch          | SUCCEEDED | `{}`                  |
| found           | SUCCEEDED | `{}`                  |
| end             | SUCCEEDED | `{}`                  |

For confirmed absence, Check contains `{"exists":false}` and `missing` replaces
`found`. The unselected branch has no attempt. Existing SSE reports ordinary
committed state/output; it does not publish each XML probe or periodic checking
progress. Several captures still produce one Check attempt and its normal
begin/finish events. There is no variable-inspection endpoint and no need to
edit SQLite for this demo.

## 6. Timing and error cases

The first query starts immediately. After a completed absent query, Runtime
waits two seconds before the next one. A one-second capture therefore produces
approximately three-second spacing between starts. Search time includes capture
and parsing; it is not just the sum of sleeps.

| Case                        | How to prepare                                                                          | Expected result                                                             |
| --------------------------- | --------------------------------------------------------------------------------------- | --------------------------------------------------------------------------- |
| Immediate presence          | Known visible ID, wait 0                                                                | One query; true; found branch                                               |
| Immediate absence           | Valid nonexistent ID, wait 0                                                            | One successful query; false; missing branch                                 |
| Appears later               | Initially absent ID, wait 10000; reveal element before expiry                           | A later query finds it; true; one Check attempt                             |
| Stable absence              | Valid absent ID, wait 10000; keep screen stable                                         | False near search expiry after a valid absence observation                  |
| Multiple visible matches    | ID shared by two visible elements                                                       | True; uniqueness is not required for presence                               |
| Invalid selector            | Send `resourceId: "submit"`                                                             | Binding failure before capture; no success branch                           |
| Invalid literal wait/config | Edit source with negative/fractional wait or targetMode config                          | Compilation INVALID                                                         |
| Attempt timeout             | Set Check's source timeoutMs to 1000, recompile; search 10000 on a stable absent screen | TIMED_OUT/NODE_TIMED_OUT; never successful false                            |
| Capture cap                 | One query reaches its internal 30-second cap                                            | TIMED_OUT/COMMAND_TIMED_OUT; no boolean output                              |
| No completed observation    | Search expires before any valid capture completes                                       | TIMED_OUT/COMMAND_TIMED_OUT; absence is unconfirmed                         |
| Disconnect/capture failure  | Disconnect test device or cause a real query failure during waiting                     | Existing classified error; earlier absence does not hide it                 |
| Cancel                      | Cancel through the existing run-action API during checking                              | Existing cancellation settlement; no further probes or success consumer     |
| Pause                       | Pause during checking                                                                   | Existing node-boundary Pause; the current Check can finish its search first |

For controls, use the [existing run-action guide](../../../a2matex-plan/components/a2matex-runtime/integration/run_actions.md).
The timeout labels above refer to the Check attempt. With the example’s STOP
policy, the enclosing device/run group can finish FAILED. Owned capture/search
timeouts preserve COMMAND_TIMED_OUT; overall node timeout uses NODE_TIMED_OUT. A short wait cannot guarantee a completed hierarchy capture.
Use controlled automated evidence for precise deadline ties/capture-cap cases;
real-device timing varies. Do not run destructive experiments on personal data.

Runtime does not keep XML/text history or write a database record per probe.
It reuses the existing T15 cleanup policy: cancellation can leave a generated
device-side temporary path because cleanup does not dispatch after cancellation.
This phase does not add a separate background cleanup process. Native Windows
execution and actual-device latency must be accepted on the target hardware.
