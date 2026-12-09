# Dynamic Tap inputs — Runtime 0.4.0

These examples send real Tap commands only when you explicitly start a run.
Choose coordinates that are appropriate for the selected device.

| File | Route | Behavior |
|---|---|---|
| `compile-output-input.json` | `POST /api/v1/workflow-compilation` | Start → Delay 200 ms → Tap → End. X reads Delay's `durationMs` output; Y reads the required integer `tapY` input. |
| `compile-variables.json` | Same route | Start → Set Flow `tapX=200` → Set Global `tapY=450` → Tap → End. Global means the current run group. |

1. Start Runtime with `make run`. Use its connection file's API base URL and
   session token; see the [local authentication guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md).
2. In Postman, set `Authorization: Bearer <sessionToken>` and
   `Content-Type: application/json`. Paste one complete example as the compilation
   request body. Expect `200`, `validation.status: VALID`, and
   `runtimeIr.minimumRuntimeVersion: "0.4.0"`.
3. Refresh devices with `POST /api/v1/devices/refresh`. Copy the exact READY serial.
4. Copy the returned `runtimeIr` object into this `POST /api/v1/runs` body:

   ```json
   {
     "requestId": "a15b83c1-f00d-467b-b16e-49d03453a92a",
     "devices": [{"adbSerial": "REPLACE_WITH_READY_SERIAL", "inputs": {"tapY": 450}}],
     "runtimeIr": {}
   }
   ```

   Replace `{}` with the complete compiled IR. For the variables example use
   `"inputs": {}`. Use a new UUID for each new run; reusing a request ID replays it.
5. Expect `202` on first acceptance. Poll `GET /api/v1/runs/{runGroupId}` until
   `SUCCEEDED`; use the existing attempts API or Development SSE to see each step.
   The first example waits 200 ms then taps `(200,450)`. The variables example
   taps the same point after both assignments commit.

To check failures, make `tapY` a string or fractional number in the run request:
expect admission rejection and no Tap. Remove a Set Variable node and repair the
edges while retaining its read: compilation may succeed, but execution fails
when that missing variable is read, before sending Tap.

Tap, Long Press, Swipe and Screenshot accept the same five scalar sources on
all selected-mode fields, including duration and selector IDs. Integer
fields require integer source schemas; values are never converted from strings.
A dynamic Screenshot region is checked after resolution, before capture;
reversed corners fail the node even if admission accepted each coordinate.

Studio's targeting source-picker UI is T27. Runtime 0.4.0 does not yet advertise
Find Element; its matcher and handler belong to T28–T29.
