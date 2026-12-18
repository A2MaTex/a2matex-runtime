# Save Report demo — Runtime 0.4.0

This workflow uses every value source and sends no Android action:

```text
Start → Delay → Set Flow variable → Set Run-group variable → Save Report → End
```

Reports are durable selected results. Flow and Run-group variables remain in RAM.
The T48 GET APIs now return saved reports. Studio report configuration/display
remains later work. You can inspect the result with Postman or DataGrip below.

## Run with Postman

1. Start Runtime with `make run`. Use its configured ADB executable and connect
   a test device/emulator. Real devices must pass the existing readiness check,
   even though this workflow performs no Android action.
2. Read `apiBaseUrl` and `sessionToken` from the standalone connection file, or
   the managed-owner readiness message. Follow the existing
   [authentication guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md).
   In Postman set `baseUrl` to that full API base (including `/api/v1`), and use
   Authorization → Bearer Token → the current session token on every request.
3. Send **POST `{{baseUrl}}/devices/refresh`** with **no body**, then
   **GET `{{baseUrl}}/devices`**. Copy the exact READY device's `adbSerial`.
4. Send **POST `{{baseUrl}}/workflow-compilation`**, Body → raw → JSON,
   using the complete contents of [compile-workflow.json](compile-workflow.json).
   Expect `200`, `validation.status: "VALID"`, and a `runtimeIr` object.
5. Send **POST `{{baseUrl}}/runs`** with `Content-Type: application/json`:

   ```json
   {
     "requestId": "6c7c51b1-e1a3-4b67-8e83-4de43a643a1c",
     "runtimeIr": {},
     "devices": [
       {
         "adbSerial": "REPLACE_WITH_READY_SERIAL",
         "inputs": {
           "productName": "Sách tiếng Việt 📚",
           "duration": 0,
           "passed": false
         }
       }
     ]
   }
   ```

   Replace `{}` under `runtimeIr` with the **entire returned object**, not the
   compile response envelope. Replace the serial. Expect `201 Created`; copy
   `runGroup.id`. Use a new requestId for each intentional new run. Repeating
   the same request returns `200` and the same run, without another execution.
6. Poll **GET `{{baseUrl}}/runs/{runGroupId}`**. Expect `SUCCEEDED`, with one
   successful device. Save Report's normal attempt output is `{}`. Its values
   will not appear in SSE, this snapshot or Run messages.

For two devices, add a second `devices` item with another exact READY serial and
the second sample from [inputs.json](inputs.json). The file contains two input
objects, not a complete POST /runs payload. Expect two successful executions,
different Product/Flow label/Duration/Passed values, and `Shared ready: true` in
both reports. Each device writes the same shared boolean, so this demo does not
depend on cross-device write ordering.

## Read the report with Postman

Use the same local Bearer token as the run request and send a GET with no body:

```text
GET {{baseUrl}}/runs/{runGroupId}/reports
```

Expect `200` with runGroupId, status, the six ordered columns, devices, and
nextAfterOrdinal. Each device has deviceExecutionId, adbSerial, status and a
nullable report containing values and updatedAt. Compare the values with the
sample below. A device that has not saved yet has `report: null`; false, zero and
empty strings are actual values. The page still includes failed devices and
their earlier saved report. An old workflow without Save Report returns
`columns: []` and null reports.

For the two-device demo, test pagination:

```text
GET {{baseUrl}}/runs/{runGroupId}/reports?limit=1
GET {{baseUrl}}/runs/{runGroupId}/reports?afterOrdinal=0&limit=1
```

The first page returns the first device and nextAfterOrdinal 0. The second
returns the other device and nextAfterOrdinal null. Always use the returned
cursor unchanged; it is an admission ordinal, not an event cursor or report
sequence. With only one device, the first page's cursor is already null.
Omitting afterOrdinal starts at the first device; explicitly sending 0 skips it.
Default page size is 20, maximum 100. A cursor beyond the last device returns
`devices: []`, with columns/status still present and a null cursor.

For an executed encrypted Product, use:

```text
GET {{baseUrl}}/product-runs/{runGroupId}/reports
```

Both routes use the Runtime's local token. Historical Product reads need no
Cloud token, lease, package directory or key envelope. Reading a Product ID
through /runs, or a Development ID through /product-runs, returns 404. limit=0
returns 400; removing the local token returns 401.

While an active run is visible, refresh from the first page at most once every
two seconds, one request at a time. nextAfterOrdinal does not tell which earlier
devices changed. Refresh after terminal status and stop polling. After Runtime
restart, obtain the new session token and reread the old run ID: saved reports
remain, but the old workflow and RAM variables are not restored.

## Inspect the database result

Open the Runtime database in DataGrip:

- Linux: `$XDG_STATE_HOME/a2matex/runtime/execution.sqlite3` when that variable
  is absolute, otherwise `~/.local/state/a2matex/runtime/execution.sqlite3`.
- Windows: `%LOCALAPPDATA%\A2MaTeX\Runtime\execution.sqlite3`.

Run this read-only query, supplying the runGroupId:

```sql
SELECT g.report_schema_json, d.adb_serial, d.status,
       d.report_values_json, d.report_sequence, d.report_updated_at
FROM run_groups g
JOIN device_executions d ON d.run_group_id = g.id
WHERE g.id = :run_group_id
ORDER BY d.admission_ordinal;
```

For the first sample expect these complete report values:

```json
{
  "Label": "Report demo",
  "Product": "Sách tiếng Việt 📚",
  "Duration": 0,
  "Flow label": "Sách tiếng Việt 📚",
  "Shared ready": true,
  "Passed": false
}
```

JSON key order is not the display order; `report_schema_json` preserves columns.
`report_sequence` is 5 here, and `report_updated_at` is Unix milliseconds when
the report-saving checkpoint committed. These are not the workflow finish time.
After a clean Runtime shutdown/restart, run the query again: results remain.
The old workflow is not resumed, and its RAM variables are not restored.

## Replacement and failure checks

- **Keep a first report when a later save fails:** duplicate the `save` node as
  `save-again`, keeping its complete config and bindings. Change only its `value4`
  binding to `{"kind":"FLOW_VARIABLE","name":"unsetLabel"}`. Replace edge
  `save → end` with `save → save-again → end`, using unique edge IDs. Compile
  again and start with a fresh requestId. Expect FAILED at `save-again`, while
  the first report remains and its sequence stays 5. Missing runtime variables
  are evaluated when reached; no partial second report is saved.
- **Successful replacement:** in that second node use a valid Literal string
  for `value4`. Expect SUCCEEDED, the second Flow label in the saved report,
  and report_sequence 6. There is still only one report tuple per device.
- **Loop/Pause/authority checks:** the controlled integration fixture in
  [save_report_integration_test.go](../../internal/execution/runner/save_report_integration_test.go)
  saves repeatedly through Switch, pauses/resumes and checks authority gates.
  It verifies that identical report values still advance the save sequence/time
  and the in-memory output map does not grow with visits.

Selected report values are stored locally in plaintext and are intended for
authorized report viewing. Choose fields deliberately. Reporting an artifact ID
does not prevent artifact eviction or turn the report into a screenshot archive.
