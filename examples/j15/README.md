# Protected Product integration acceptance

This opt-in client performs the Launcher HTTP sequence against your **real test
Backend** and an owned Runtime 0.3.0. No Launcher UI is required. Default Go tests
make no live Backend calls. Local fixture tests are separate evidence.

## Prepare once

1. Use a disposable Backend environment or approved test tenant, with working
   PostgreSQL, package build/queue, key service and object storage. Apply no
   migrations through this harness. Record the Backend commit/build separately.
2. Enable execution authorization and normal signing configuration. In that test
   environment set `EXECUTION_LEASE_DURATION_SECONDS=60` and
   `EXECUTION_LEASE_RENEWAL_LEAD_SECONDS=30`, then restart Backend normally.
   The default 30-minute leases are unsuitable for the short acceptance run.
3. Provision an entitled test user and a second user without entitlement. Both
   need the existing package-download, execution-authorization and renewal route
   permissions. Their entitlement/access must outlast the test. Obtain access
   tokens through normal login and save each in its own private text file.
4. Publish `compile-finite.json` and `compile-cyclic.json` as **two Releases of
   one test Product**, through the normal Studio/Backend revision and build flow.
   These JSON files are compiler requests, not encrypted packages or upload API
   bodies. Use each editorGraph/inputSchema in the existing authoring flow.
   Wait for both actual package builds to complete and record their Release IDs.
5. Create a private Runtime YAML based on the repository configuration. Set
   `production.authorization_enabled: true` and map the Backend's exact signing
   key ID to its **public** PEM under `production.verification_key_files`.
   Runtime receives no Backend signing private key, key-service credentials or
   customer access token. Paths in YAML are resolved relative to that YAML file.
6. From the Runtime repository run `make build`. Keep `bin/a2matex-runtime`.
   On native Windows use `make build-windows-x64` and select the resulting EXE.
   Cross-building on Linux does not execute Windows acceptance.

## Configure a run

Copy `client.template.json` to a private location outside Git. Replace the sample
Product/Release UUIDs and every `/absolute/...` path. Set a new, empty
`outputDirectory` for every invocation. Token files contain just one token.

The `deviceInputs` object is indexed by **Release ID, then device serial**.
Update its keys when replacing sample Release IDs. Keep JSON values typed.

CONTROLLED mode compiles a portable fake ADB executable. It never uses the ADB
path from your YAML, never connects to a phone, and reports exactly the serials
listed in `adbSerials`. The supplied example uses `device-a` and `device-b`:

- resourceId: `com.a2matex.test:id/value` for both devices.
- The controlled element text is `ready-device-a` or `ready-device-b`.
- Finite inputs use that exact text as finishText. The finite graph always ends.
- Cyclic inputs use `never-finish` so the Switch repeats until the client Cancels.
- finishText and observed text differ between devices. sharedMarker is deliberately
  identical because Global is shared within the run group (serialized scope
  RUN_GROUP); Flow values and node outputs stay separate. Tap coordinates remain
  literals under the current targeting contract; edit them before publishing.

The graph reads text, stores Flow/Global values, uses a node output in Input Text,
checks element presence, routes through Switch, applies a post-delay and publishes
run messages. No screenshot/Unicode keyboard/helper installation is needed.

For **ANDROID** mode explicitly change deviceMode and list actual serials.
Set YAML's ADB path normally, then edit/rebuild both Releases for a safe test app:
valid resource ID, focused editable field, safe tap coordinate and observed text.
Never select all attached devices automatically. Android screenshots, UI changes
and performance remain manual observations; the harness cannot prove UI/business
success from command dispatch. Native commands execute only in this explicit mode.

An optional `olderReleaseId` plus matching deviceInputs tests a still-eligible
installed older Release. Omission is recorded Pending, not silently passed.

## Run on Linux

From the Runtime repository:

```sh
go test ./internal/services/productrun -run '^TestJ15BackendIntegration$' -count=1 -timeout=30m -args -j15-config=/absolute/private/j15.json
```

Use your normal Go toolchain. If using a Snap Go installation, its confinement
must allow subprocesses and loopback listeners.

## Run on native Windows

Use absolute Windows paths in the private JSON; escape backslashes or use forward
slashes accepted by Go. Example paths: `C:/Users/Admin/private/j15.json` and
`C:/Users/Admin/OneDrive/Documents/a2matex/j15-test`. Run in PowerShell from the
Runtime repository with Go installed:

```powershell
go test ./internal/services/productrun -run '^TestJ15BackendIntegration$' -count=1 -timeout=30m -args '-j15-config=C:/Users/Admin/private/j15.json'
```

The client uses inherited stdin/stdout ownership on both hosts. It does not use
POSIX descriptor numbers or the Linux shell ADB fixture on Windows. Runtime's
LOCALAPPDATA/XDG_STATE_HOME child environment is isolated to the selected output
root; your application store is not used. Runtime application settings stay YAML.

## What happens and what to inspect

| Group | Expected observation |
| --- | --- |
| A-package-execution | Actual downloaded SHA-256/length match Backend, public schema agrees, two devices finish, messages replay from the admission cursor, saved START returns 200 without new work |
| B-permission-continuation | Explicit Pause, real Backend renewal and local acceptance, unchanged session, explicit Resume, hard expiry, fresh-session reauthorization preserving run/device identity and Pause, then Resume and Cancel |
| C-rejection-privacy | Authentication/eligibility denial, altered lease/envelope/package rejected, no admitted group or controlled action, no secret HTTP body printed |
| D-owner-recovery | Forced crash, reopen as INTERRUPTED, old START replay without dispatch, new independent run, intentional owner shutdown persists CANCELLED |

`results.json` contains allowlisted status/count/hash evidence and explicit Pending
categories. The scenario folders retain the encrypted package, public Runtime
configuration and disposable SQLite history. The test keeps credentials, grants,
envelopes and SSE payloads in RAM. It captures only bounded stderr in RAM.
Controlled journals contain command digests, not typed text or coordinates, and
refuse further writes at capacity instead of growing indefinitely.

For database inspection stop the test child first, then open its
`state/a2matex/runtime/execution.sqlite3` (Linux) or
`state/A2MaTeX/Runtime/execution.sqlite3` (Windows). Expect safe provenance,
mutation receipts and terminal execution history. Do not copy only the database
file while ignoring WAL. There is no saved workflow/input/variable/key archive.
Internal attempt outputs can contain Read Text results under the existing
checkpoint design. Product APIs do not expose them. Treat the entire disposable
evidence directory as private, and keep it outside Git.

The harness cancels/settles work and sends managed shutdown on completion or
failure. A shutdown deadline/forced kill is a failure. Preserve the private result
folder for review, then delete it yourself when no longer needed. Never kill an
unrelated Runtime or ADB server to make a test pass.

## Troubleshooting and acceptance limits

- **No test ran:** the live test skips unless -j15-config is supplied.
- **Output directory is not empty:** choose another dedicated directory.
- **401:** use a fresh token obtained through normal login. The client does not
  implement a separate account-refresh service. Backend/local tokens differ.
- **403:** distinguish route permission from an entitled-user denial. Use the
  deliberately non-entitled account for the negative case.
- **Lease longer than scenario timeout / budget hold:** shorten only the test
  Backend's lease settings, ensure at least 17 seconds fit query attempts, and
  increase scenarioTimeout if needed. Never weaken Runtime's authorization gate.
- **EXPIRED not settled / RUNTIME_BUSY:** inspect the safe snapshot. Reauthorization
  requires a joined, live paused owner. It cannot continue an interrupted old run.
- **Backend family still unexpired:** a grant may have been issued but not locally
  installed. Reconcile its retained delivery or wait for actual Backend expiry;
  new request IDs do not bypass eligibility/expiry.
- **422:** verify exact published Release/hash, active trust ID, public PEM and
  original session/envelope. No automatic package update or decryption bypass.
- **No messages:** publish the supplied messages with the Release, not only in a
  local draft. Queries returning false are successful outcomes. No message is
  manufactured for retries/polls.

Passing local fixture tests is not live Backend acceptance. Passing CONTROLLED
mode is not real-device or overnight acceptance. Record Backend build provenance,
native Linux/Windows results and actual Android observations separately. Launcher
UI/reconnect/account/installation acceptance remains with its developer.
