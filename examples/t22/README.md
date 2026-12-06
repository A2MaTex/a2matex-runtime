# Run messages: compile, execute and observe

These are editable, ordinary Editor Graph requests. Use a Runtime build containing
T22 (version 0.3.0). Older 0.3.0 binaries may reject `messages`; rebuild before
testing. No second message SSE endpoint exists.

## 1. Prepare

Start Runtime through its usual owner/configuration procedure. Startup applies
the embedded migration automatically; `make migrate-up` is optional and requires
the existing Runtime/Studio owner to be stopped first. Do not delete the store.

Use the [local authentication guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md)
for Linux/Windows to obtain the actual base URL and session token. In Postman:

- `baseUrl`: the complete API base, for example `http://127.0.0.1:6810/api/v1`.
- Authorization: **Bearer Token**, using the current local Runtime token.
- JSON requests: `Content-Type: application/json`.

Refresh the device inventory using `POST {{baseUrl}}/devices/refresh` with no body
or query parameters (read cached state with `GET {{baseUrl}}/devices`) and use
one exact READY ADB serial. These examples send no Android actions, but normal
run admission still checks device readiness. A controlled automated test is not
an instruction to bypass that check for a manual run.

## 2. Compile

Send the entire contents of `compile-messages.json` to:

```http
POST {{baseUrl}}/workflow-compilation
```

Expected: `validation.status` is VALID, `runtimeIr.minimumRuntimeVersion` is
`0.3.0`, and the Start, Delay and End nodes preserve their static success text.
The Delay is 250 ms; edit its duration and messages freely.

To check validation, change a message to null or a non-string value. Expect
INVALID at the relevant `nodes[index].messages` path and no executable IR.
Clearing both strings disables/omits the policy in the compiled IR. Unicode
counts as decoded UTF-8 bytes, with a 1024-byte limit per outcome.

## 3. Start a new run

Open `run-request.template.json`, then:

1. Replace `requestId` with a new UUID v4, different for each new run.
2. Replace `adbSerial` with the exact READY serial.
3. Paste the compiled **runtimeIr object** in place of `{}`. Do not paste the
   enclosing compilation response. This example uses `inputs: {}`.
4. Send the edited body to `POST {{baseUrl}}/runs`.

Expected **201 Created** with a snapshot containing `cursor`, `runGroup` and
`deviceExecutions`. This snapshot is frozen at admission: the device is QUEUED
and its cursor precedes node execution. The run may already have finished by the
time you read the response; the frozen snapshot is intentional.

Record the returned cursor, run-group ID and device-execution ID. A repeat using
the same requestId returns **200 OK** with current state and never runs again.
There is no `disposition` field in the HTTP response.

## 4. Observe the same stream used by Studio

Create another Postman GET request:

```http
GET {{baseUrl}}/events
Authorization: Bearer <current local session token>
Accept: text/event-stream
Last-Event-ID: <cursor from the 201 response>
```

Send **no body and no query parameters**. A different Accept value can produce
INVALID_REQUEST. Do not put the token in the URL. The stream remains connected;
that is expected, including after this one run finishes.

The stream replays fast startup messages even if the workflow has already ended.
Look for your runGroupId and these configured messages, in order:

1. `Run started`
2. `Delay step completed 👋`
3. `Workflow finished`

Each arrives as `event: PUBLISHER_MESSAGE`, with an SSE `id` equal to its JSON
cursor and payload `{outcome: "SUCCESS", message: "..."}`. Node/attempt IDs and
raw outputs are absent from this message. Existing technical progress/state
events still appear on the same Development connection. The End message appears
before the terminal group event.

To inspect current state separately:

```http
GET {{baseUrl}}/runs/<runGroupId>
```

Expect SUCCEEDED and one succeeded device. This GET returns immediately with a
snapshot; it is not SSE. If no Last-Event-ID is supplied to `/events`, observation
starts at the connection watermark and does not promise earlier messages.

## 5. Failure, repeat and control checks

| Check | Preparation | Expected observation |
| --- | --- | --- |
| Ordinary final failure | Compile `compile-failure.json`, then start with a new requestId | Missing `missingDuration` fails input resolution; one FAILURE message says “The delay input was unavailable”; device/group fail |
| Handled failure | In that graph, change the body errorPolicy to ERROR_BRANCH and add an error-port edge to End while retaining its success edge | Failure message appears, then End executes; a failure message alone does not imply group failure |
| Repeated messages | Compile/run `compile-loop-messages.json` with a new requestId | Equal text is emitted at different cursors on successive completed Delay visits |
| Pause / Resume | POST `{"action":"PAUSE"}` / `{"action":"RESUME"}` to `/runs/<id>/actions` | Existing boundary control semantics; no invented failure message and no redispatch of completed work |
| Cancel | POST `{"action":"CANCEL"}` to the same actions endpoint | Existing cancellation state; no synthetic publisher failure text |
| Replay | Reconnect after a previously processed message cursor | Later events retain their original cursors; no new execution or journal rows |
| Disabled text | Clear/omit a policy and compile/run again | No default publisher message for that node/outcome; technical events still work |

Use a fresh requestId for every intended new execution. Cancel an active loop
before attempting another run. Retry decisions are observable in automated
controlled fixtures; do not manufacture an uncertain real Android command just
to test retries. A success message describes node completion, not business success.

Studio's source consumer is ready, but your installed Studio must use this actual
Runtime build before real desktop integration can be accepted. Studio keeps its
latest 100 group messages and filters them by device. Product/Launcher delivery
is still pending J13/T24; never use Development SSE for Product data.

## 6. Read the stored result

Open the configured SQLite store in DataGrip, using a read-only connection. The per-user store is `execution.sqlite3` under:

- Linux: `$XDG_STATE_HOME/a2matex/runtime` when XDG_STATE_HOME is absolute;
  otherwise `$HOME/.local/state/a2matex/runtime`.
- Windows: `%LOCALAPPDATA%\A2MaTeX\Runtime`.

The Runtime uses its owning OS user's directory. See the
[store location contract](../../../a2matex-plan/components/a2matex-runtime/d_persistence/d1_sqlite_schema.md#2-store-location-and-ownership).
Do not create a second database or edit user rows to make this demo pass.

```sql
SELECT cursor, event_type, device_execution_id, node_attempt_id, node_id, payload_json
FROM execution_events
WHERE run_group_id = :runGroupId
ORDER BY cursor;
```

Publisher rows have NULL node/attempt columns. Retrying HTTP/SSE does not insert
another message for a finalized attempt. Retention may already have removed old
events; a snapshot is not a full message-history archive.

```sql
SELECT last_committed_cursor, replay_floor FROM event_stream_state WHERE id = 1;
SELECT count(*) AS retained_events FROM execution_events;
PRAGMA foreign_key_check;
PRAGMA index_list('execution_events');
```

The existing asynchronous retention target is 10,000 **total** events, including
publisher messages. More messages shorten history's time span; maintenance can
temporarily lag. After it drains, the row count converges, replay_floor advances,
and expired cursors require snapshot/gap repair. The SQLite file can retain
reusable free pages instead of shrinking; do not VACUUM after each node.

## Verification limitations

The implementation was checked using disposable SQLite databases, controlled
handlers, real local HTTP/SSE, and the existing protected-package crypto fixture.
No live backend, user database or real device was used. Short measurement results
are recorded in the [T22 implementation record](../../../a2matex-plan/workflow_automation_improvements/t22_runtime_publisher_messages.md).
They do not establish overnight capacity or native Windows acceptance.
