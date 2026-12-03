# Read Text manual demo — Runtime 0.3.0

Read one visible Android element's exposed `text` using its full resource ID.
The value stays a string: spaces, punctuation and currency formatting are preserved.
Empty text is successful. No visible match or multiple visible matches fail.
This does not use OCR: a game drawn on a surface may expose no readable elements.
Check Element/waiting support is delivered separately.

## 1. Prepare

Use an authorized test screen without personal information. Open that screen on
the device and obtain a full resource ID such as `com.example:id/balance` using
the Studio inspector or an Android UI hierarchy dump. Choose an ID with exactly
one visible match. An icon/container may have an empty text value.

For API use, build/start Runtime with your selected YAML configuration and ADB
path, following [local authentication](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md).
Do not start another Runtime against Studio's active store. Use the current
connection file's `apiBaseUrl` (already includes `/api/v1`) and `sessionToken`.
In Postman define `baseUrl` and `sessionToken`, and use Bearer Token
`{{sessionToken}}` on every request. JSON requests use `Content-Type: application/json`.

## 2. Direct handler smoke

Edit [smoke.json](smoke.json):

- `adbPath`: absolute executable path, e.g. `/home/dino/Documents/platform-tools/adb`.
  On Windows use `C:\\path\\platform-tools\\adb.exe` in JSON.
- `adbSerial`: exact serial from `adb devices -l`, not only the TCP port.
- `selector_id`: your visible element's full resource ID.

From the Runtime checkout on Linux:

```bash
cd test_demo/f-smoke
go run . ../../examples/t17/smoke.json
```

From the Runtime checkout in Windows PowerShell:

```powershell
Set-Location test_demo/f-smoke
go run . ../../examples/t17/smoke.json
```

Expected: Start → Delay (1000 ms) → Read Text → End. Step 3 prints
`OK {"text":"..."}` (or `OK {"text":""}`). One read performs one fresh hierarchy
capture, not polling. The existing smoke runner must include the Read Text
registration. It lives under ignored `test_demo/`; the checked-in API example
below works independently of that local helper. Smoke invokes handlers directly:
it does not save attempts, resolve output bindings or prove engine integration.

## 3. Compile and run through the APIs

1. `GET {{baseUrl}}/runtime-info`: expect `runtimeVersion: "0.3.0"` and
   `{"type":"android.read_text","runtimeHandler":"android.read_text"}` in
   `supportedNodes`. Check Element is not installed by this task.
2. `POST {{baseUrl}}/devices/refresh`, then `GET {{baseUrl}}/devices`.
   Select a READY serial. See the existing Studio guide for device errors.
3. `POST {{baseUrl}}/workflow-compilation`: paste the entire contents of
   [compile-read-text.json](compile-read-text.json). Expect `validation.status:
"VALID"` and `runtimeIr.minimumRuntimeVersion: "0.3.0"`. The Read Text node
   has `timeoutMs: 30000`. Copy the complete returned `runtimeIr` object.
4. `POST {{baseUrl}}/runs` with this shape. Replace the placeholder IR **string**
   with the actual JSON object, the serial/resource ID, and use a new request UUID.

```json
{
  "requestId": "032d34a3-c588-4a70-8ed7-b414e15d9f86",
  "devices": [
    {
      "adbSerial": "YOUR_DEVICE_SERIAL",
      "inputs": { "resourceId": "com.example:id/balance" }
    }
  ],
  "runtimeIr": "REPLACE_WITH_COMPLETE_COMPILED_IR_OBJECT"
}
```

The workflow input schema declares `resourceId` as a required string. It does not
support a `pattern` field; the installed node input contract checks the full
resource-ID pattern when the binding resolves. An invalid dynamic selector fails
the attempt before any capture.

New admission returns immediately (202); an identical request UUID can replay a
previous run. Record the `runGroup.id` and `deviceExecutions[0].id`.

5. Poll `GET {{baseUrl}}/runs/{runGroupId}` until terminal.
6. Read `GET {{baseUrl}}/device-executions/{deviceExecutionId}/attempts?afterSequence=0&limit=100`.
   The rows should follow this order:

| Node   | Expected status | Output                              |
| ------ | --------------- | ----------------------------------- |
| start  | SUCCEEDED       | `{}`                                |
| settle | SUCCEEDED       | `{"durationMs":1000}`               |
| read   | SUCCEEDED       | `{"text":"the exact exposed text"}` |
| save   | SUCCEEDED       | `{}`                                |
| end    | SUCCEEDED       | `{}`                                |

`save` binds `read.text` to Flow variable `capturedText`. It reads the committed
output; there is no variable-inspection endpoint. This scenario performs no
Android input action. Development attempt history/events can contain the text
under existing retention; XML is not returned or logged. Treat exposed text as
potentially sensitive. Protected Product runs keep their existing privacy policy.
The existing Development SSE stream reports ordinary committed attempts; this
feature adds no endpoint or per-capture progress events.

## 4. Negative and boundary checks

Use a fresh request UUID each time. Change only `devices[0].inputs.resourceId`.
Keep the intended screen open when comparing results.

| Test                                                                 | Expected observation                                                                |
| -------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| Exactly one visible match with empty/missing `text`                  | Run succeeds; Read output `{"text":""}`                                             |
| Well-formed ID absent from current screen                            | Read fails `COMMAND_FAILED`, message says no visible match; save/end do not execute |
| ID shared by two visible elements                                    | Read fails `COMMAND_FAILED`, message asks for one visible match; no output consumed |
| Malformed ID, e.g. `balance`                                         | Read fails `COMMAND_INPUT_UNSUPPORTED` before capture                               |
| Extra Read config/input (e.g. `targetMode`/`waitMs`) in Editor Graph | Compilation INVALID; no IR admitted                                                 |
| Value too large for the existing event/output budget                 | `NODE_OUTPUT_INVALID`; no truncation or downstream success                          |
| Device disconnect or capture failure                                 | Existing ADB error; never a successful empty string                                 |
| Attempt deadline expires                                             | Existing `NODE_TIMED_OUT`; no output consumed                                       |

Actual capture latency and native Windows/device acceptance must be checked on
the intended hardware. Automated checks use controlled adapters and disposable
stores; they do not contact a personal device.
