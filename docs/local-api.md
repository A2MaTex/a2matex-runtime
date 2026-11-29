# Local Runtime API and manual checks

Use this guide with the examples shipped in this repository. Public health is
`GET /api/v1/health`; all other requests require the current local Bearer token.
Production signing trust is documented in [authorization setup](production-authorization-setup.md).

## Startup and authentication

Configure `configs/config.yaml` from the example and run `make run`, or start a
built binary with `--config configs/config.yaml`. A standalone Runtime publishes
`runtime-connection.json` containing `apiBaseUrl` and `sessionToken` after readiness.

On Linux/macOS the connection directory is selected in this order:

1. An existing absolute `$XDG_RUNTIME_DIR`, followed by `a2matex`.
2. An absolute `$XDG_CONFIG_HOME`, followed by `a2matex/runtime`.
3. `$HOME/.config/a2matex/runtime`.

On Windows it is `%LOCALAPPDATA%\A2MaTeX\Runtime`. Read the file for the process
you just started; do not use credentials retained from another process.

For a standalone Bash/Postman session, privately read the two JSON fields and
set `API_BASE_URL` and `SESSION_TOKEN` in the calling client. These are client
variables, not Runtime configuration. The base URL already ends in `/api/v1`.
In Postman select Bearer Token and enter the current session token.

```bash
curl --fail-with-body "$API_BASE_URL/runtime-info" \
  -H "Authorization: Bearer $SESSION_TOKEN"
```

Never commit the connection file or paste its token into logs. A native managed
client instead launches the binary directly with inherited command/readiness
pipes and uses the `apiBaseUrl`/`sessionToken` from its private ready record. It
must close its command pipe on owner exit, or write `shutdown` followed by a
newline for intentional shutdown. stdout/stderr are separate from owner pipes.

## Devices and workflow start

`GET /devices` returns inventory; `POST /devices/refresh` performs a refresh.
Select exact READY serials from that response. Run the current versioned build
and configure the trusted ADB executable before real-device examples.

POST the example's compile-workflow JSON to `/workflow-compilation`. A successful
validation/compilation returns Runtime IR for the `/runs` request. Copy the full
compiled IR, supply a fresh request UUID and the example's selected-device inputs.
Follow each example's complete request shape and expected handler output.
Replaying an admitted request ID returns the retained run rather than executing
commands again. Use new IDs for independent runs.

Use `GET /runs/active` or `GET /runs/{runGroupId}` for snapshots. Control requests
use `POST /runs/{runGroupId}/actions` with action `PAUSE`, `RESUME` or `CANCEL`.
Poll the authoritative snapshot to observe completion of a control request.
Protected Product runs use the separate `/product-runs` route family.

## History and screenshots

GET `/device-executions/{deviceExecutionId}/attempts` with `afterSequence` and
`limit` for paged attempt history. Use the returned `nextAfterSequence` for the
next page. Every page includes `firstRetainedSequence` and `historyTruncated`:
old details can expire while run results remain. A pruned boundary returns the
next retained attempts with 200, rather than an SSE cursor-expiry error. A null
minimum means the device has never started; an empty page beyond its last attempt
still carries its actual retained minimum. Obtain screenshot artifact IDs from
committed attempt output, then
GET `/artifacts/{artifactId}` using the same local Bearer token. Download returns
the saved PNG and does not capture another frame. Attempt/artifact IDs belong to
the specific device execution even if two screenshots contain identical pixels.

Screenshot files share a 256 MiB/1,024-file Runtime cache, including staged and
deferred-removal files. Older eligible PNGs may expire while successful history
still contains their IDs; GET then returns the existing 404. Save desired copies
promptly outside Runtime storage. Open downloads are protected until Close;
variables containing IDs do not pin files. Capacity blocked by protected work
causes the existing screenshot `PERSISTENCE_FAILED` outcome, without recapture or
new API fields. Restoring a removed file does not resurrect expired metadata.

## Event stream

GET `/events` with the current Bearer token and `Accept: text/event-stream`:

```bash
curl -N --http1.1 "$API_BASE_URL/events" \
  -H "Authorization: Bearer $SESSION_TOKEN" \
  -H "Accept: text/event-stream"
```

Windows clients can use `curl.exe` with the same request. Reconnect with the last
observed event ID in `Last-Event-ID`; if replay is unavailable, refresh the saved
snapshot before resuming observation. Closing an observer does not cancel a run.

## Manual checks

Use the supplied workflow files and assertions in each example. Controlled
process tests prove their own fixtures; record real-device/OS acceptance separately.

- Variable checks: replace an existing value, fail a later assignment and inspect
  retained values, then use a fresh run to confirm run-local state is empty.
- Screenshot checks: verify expected dimensions and exact artifact ownership;
  repeat an admitted request ID to confirm it does not recapture. Use an invalid
  region to check a failed capture/error route without creating a new image.
- Multi-device checks: use targets with different geometry, verify each target's
  percentage-coordinate conversion and image ownership independently, and
  disconnect one target during a controlled run to observe the configured failure
  policy. Record both targets' terminal results rather than assuming shared state.
- Lifecycle checks: pause during a long Delay, wait for PAUSED, then resume or
  cancel. An orderly shutdown settles owned work; forced termination followed by
  restart interrupts unfinished work rather than redispatching it.

For exact request/response types, consult the handlers and DTOs under this repo's
`internal/api`, and run the focused commands listed in each example README.
