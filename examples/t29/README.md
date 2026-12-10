# Find Element → Tap: manual API test

This example finds one card inside a list and taps its returned center. It uses
the Runtime APIs directly; the Studio selector builder/form is delivered separately
in T30–T31. Find does not tap automatically and does not require resource IDs on
individual cards.

## 1. Start and connect

From the Runtime repository, run `make run` with the configured ADB executable.
Keep this terminal open. Shut down an existing Studio/Launcher-owned Runtime first
if it holds the store. Runtime remains **0.4.0**.

Follow the [Linux/Windows local-auth guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md)
to obtain the current `apiBaseUrl` and `sessionToken`. In Postman define:

- `base-url`: the full `apiBaseUrl`, including `/api/v1`.
- `session-token`: the token for this running process.

Use Bearer `{{session-token}}` on every request. JSON POST requests also need
`Content-Type: application/json`.

1. `GET {{base-url}}/runtime-info`: check `runtimeVersion` is 0.4.0 and
   `supportedNodes` contains `android.find_element` and `android.tap`.
2. `POST {{base-url}}/devices/refresh`, **no body**: choose an exact READY serial.
3. Open a benign list on that device. Capture its hierarchy with the existing
   Inspector or ADB. Choose one list container, a relative item class, and an
   exposed descendant title. Do not use a launcher icon's package as a list ID.

The placeholder app/resource ID in this example is fictional. Games/canvas views
without exposed item/text nodes cannot be searched this way; no OCR is included.

## 2. Inspect and edit the files

| File | Purpose |
| --- | --- |
| `compile-workflow.json` | Complete Editor Graph and input schema: Start → Find → Tap → End |
| `device-inputs.json` | Editable per-device title, container resource ID and item class |

The Find node selects a unique container by resource ID, its immediate CHILD cards
by class, and a DESCENDANT title containing `productTitle`. Target SELF returns the
card's center. REQUIRE_UNIQUE rejects two matching visible cards; uniqueness is
not a claim about unseen pages. Choose FIRST if the first visible match is intended.

Edit `device-inputs.json` with your app's values. If cards are below wrapper nodes,
edit `config.item.steps` in `compile-workflow.json` to describe that relative path.
Resource ID is one possible container predicate, not a requirement on every node.

Review `config.search` before running:

- `maxScrolls: 0` inspects the current screen once, with no scrolling.
- DOWN seeks content below by swiping a finger upward inside the container.
- `searchTimeoutMs` covers the entire search; the common node timeout may be shorter.
- `settleMs` waits after each completed gesture. Identical views still consume a swipe.
- Optional `gestureArea` percentages are relative to current container bounds and
  can keep a gesture out of nested controls. No full-screen fallback is performed.

The example's final Tap uses committed `x` and `y` Node Outputs with
ABSOLUTE_PIXELS. It performs a real UI action: verify the selected card before use.
Find's text/description belong to its target card, not automatically the title child.

## 3. Validate and compile

For validation, send only `{ "editorGraph": <the file's editorGraph object> }`.
The validation endpoint rejects an `inputSchema` envelope property. For compilation,
send the **entire** `compile-workflow.json` with both editorGraph and inputSchema:

```http
POST {{base-url}}/workflow-validation
POST {{base-url}}/workflow-compilation
Authorization: Bearer {{session-token}}
Content-Type: application/json
```

Expect `status: "VALID"` from validation and `validation.status: "VALID"` from
compilation. Compilation additionally returns `runtimeIr`
with minimumRuntimeVersion 0.4.0, android.device.control, preserved Find config
and scalar bindings. If validation fails, inspect its node/path diagnostic before
running. Do not wrap the response's `validation` object inside the IR.

## 4. Start one run

Paste the compiled **runtimeIr object only** into the `runtimeIr` property below.
Replace the placeholder serial and use the contents of your edited device-inputs
file as `inputs`. Generate a fresh UUID requestId for every intentional new run.
Reusing an identical requestId replays the previous run; it does not execute again.

```http
POST {{base-url}}/runs
Authorization: Bearer {{session-token}}
Content-Type: application/json
```

```json
{
  "requestId": "c4770b27-6d54-46ba-83d8-3fe34e66c497",
  "runtimeIr": { "paste": "the complete compiled runtimeIr object here" },
  "devices": [
    {
      "adbSerial": "REPLACE_WITH_READY_SERIAL",
      "inputs": {
        "productTitle": "Coupon A",
        "listId": "com.example.shop:id/products",
        "itemClass": "android.view.ViewGroup"
      }
    }
  ]
}
```

The `runtimeIr` placeholder above is intentionally not executable. The request
returns **201** on a new admission, with a frozen queued snapshot; it does not wait
for the search to finish. Save `runGroup.id`, `deviceExecutions[0].id` and `cursor`.
A replay returns 200. A rejected run performs no device work.

## 5. Observe the result

- `GET {{base-url}}/runs/<runGroupId>` reads current state immediately.
- `GET {{base-url}}/device-executions/<deviceExecutionId>/attempts?afterSequence=0&limit=100`
  shows each node's committed output/error. Find success has exactly x, y, left,
  top, right, bottom, text and contentDescription; Tap has `{}`.
- `GET {{base-url}}/events` streams Development progress. Add
  `Accept: text/event-stream` and `Last-Event-ID: <creation cursor>`, alongside
  Bearer auth. **No query parameters/body.** Filter runGroupId/deviceExecutionId
  in the receiving client; this SSE endpoint does not accept a run filter query.

Expect Start → Find → Tap → End, all SUCCEEDED. Find leaves one ordinary attempt
with begin/finish events and one configured final Run message, regardless of search
passes. No screenshot artifacts or per-probe rows/events are created. Target text
can appear in Development history; Product monitoring keeps its safe projection.

## 6. Acceptance cases

Change config → validate/compile again. Change only device input values → reuse IR.
Use a new requestId each time and restore the test app's starting screen manually.

| Case | Change / observation | Expected |
| --- | --- | --- |
| Current match | Correct visible title, maxScrolls=0 | One view, no swipe, successful Find then Tap |
| Search ahead | Target below, small positive scroll budget | Swipes stay within the chosen container, recapture after settle, then Tap |
| Absent | Known absent title, maxScrolls=0 | ELEMENT_NOT_FOUND, no Tap, one failed Find attempt |
| Wrong screen/container | Nonmatching container ID | ELEMENT_CONTAINER_NOT_FOUND; no blind swipe |
| Duplicate cards | Two titles match under REQUIRE_UNIQUE | ELEMENT_AMBIGUOUS; no arbitrary first Tap |
| Missing target | Target QUERY matches no child inside a matching item | ELEMENT_TARGET_NOT_FOUND; no fallback to another card |
| No movement | Correct container but scrolling makes no progress | Stops at count/time budget; no infinite search |
| Short timeout | Very short node/search timeout during capture | Existing timeout failure; late matches cannot succeed |
| Cancel | POST action below while searching | Work joins, no later probe/Tap, run CANCELLED |
| Pause/Resume | PAUSE during search, then RESUME after PAUSED | Active Find settles at the node boundary; Resume preserves committed output without replaying Find |

Control request:

```http
POST {{base-url}}/runs/<runGroupId>/actions
Authorization: Bearer {{session-token}}
Content-Type: application/json
```

```json
{ "action": "CANCEL" }
```

Use PAUSE/RESUME instead for the last case. Pause can wait for this bounded search;
Cancel interrupts active IO/waits. If the run already ended, use a new run for the
control test. If the output text exceeds the shared 16 KiB output envelope, expect
NODE_OUTPUT_INVALID rather than truncated text/partial coordinates.

Controlled tests cover contract/parity, search/geometry, deadlines/controls and
commit/error/privacy. Real apps, native Windows execution, nested-scroll behavior
and complete Studio authoring are separate acceptance evidence; cross-compilation
alone does not verify them.
