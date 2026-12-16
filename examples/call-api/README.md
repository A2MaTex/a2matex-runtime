# Call API — Runtime 0.4.0

These editable examples use the existing Development APIs. They send a request
only when you start a run. Use a harmless HTTPS receiver you control; the example
origin is a placeholder. Requests originate from the Runtime host, not Android.
Studio's Call API editor and HTTP-event decoder are still a separate delivery.

| File | Request body | Purpose |
| --- | --- | --- |
| `compile-json.json` | `POST /api/v1/workflow-compilation` | A Unicode workflow input replaces one JSON leaf; literal false is preserved. |
| `compile-form.json` | Same route | Sends the input as a URL-encoded form field. |
| `compile-multipart.json` | Same route | Captures the selected device and streams that managed PNG with a text field. |
| `run-request.template.json` | `POST /api/v1/runs` | Paste compiled IR, a fresh UUID and the exact READY device serial. |

## Prepare and run

1. Start the matching Runtime build with your usual ADB configuration. Read its
   base URL and local session token using the
   [authentication guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md).
   Attach `Authorization: Bearer <sessionToken>` to every local request and
   `Content-Type: application/json` to JSON requests. This token authenticates
   the local API; it is never automatically forwarded to the external receiver.
2. Edit one compile file: change `config.origin` to your receiver's canonical
   HTTPS origin and `bindings.requestPath.value` to its decoded path. For example,
   origin `https://receiver.example.com`, path `/evidence`. Do not put a full URL,
   query string or fragment into requestPath. Local/private/loopback destinations
   and invalid TLS certificates are blocked. A local development HTTP server is
   intentionally unsuitable for this manual test.
3. If the receiver needs auth, set authorization to
   `{"type":"BEARER","inputKey":"token"}` and add a matching request binding,
   such as `"token":{"kind":"WORKFLOW_INPUT","inputName":"apiToken"}`.
   Add apiToken as a required string in inputSchema and in the device inputs.
   API_KEY instead needs type, name, placement (HEADER/QUERY) and inputKey.
   Keep credentials out of shared example files and screenshots.
4. Send the complete compile file to `POST /api/v1/workflow-compilation`. Expect
   `200`, `validation.status=VALID` and `runtimeIr`. Compilation performs no
   external call or screenshot. Copy the complete returned runtimeIr object.
5. Refresh and select a READY device using `POST /api/v1/devices/refresh` and
   `GET /api/v1/devices`. Even a request without screenshots uses the existing
   selected-device execution model. There is no host-only run endpoint.
6. Fill run-request.template.json with a fresh UUID, the device serial, the note
   input and the copied runtimeIr. `POST /api/v1/runs` returns `201` for a newly
   admitted run; it does not wait for the workflow. Reusing the same request is
   an idempotent replay (`200`), not a way to execute again.
7. Poll `GET /api/v1/runs/{runGroupId}` and the existing attempt-history API.
   Observe exactly one external request at the receiver, with the Unicode note.
   Multipart also carries an image/png part named evidence with a generated
   artifact-ID filename. uploadedBytes counts PNG payload only.
8. To inspect live events in Postman, use the existing `/api/v1/events` request
   with `Accept: text/event-stream` and the run-start response cursor in
   `Last-Event-ID`. Send no query parameters or body; filter received events by
   runGroupId in the client.
   See the [Studio guide](../../../a2matex-plan/components/a2matex-runtime/integration/studio.md#call-api-history-compatibility).
   No separate HTTP-response stream is introduced.

## Results and bindings

History/SSE contain only remoteOutcome, known statusCode/httpOk,
responseTruncated and uploadedBytes. The response preview and extracted values
stay in the live execution's RAM after confirmed commit. They are unavailable
through history, restart or an extra response API.

To read a nested response such as `{"data":{"accessToken":"..."}}`, add:

```json
"responseFields": [
  { "name": "accessToken", "pointer": "/data/accessToken", "type": "string", "required": true }
]
```

A later node can bind
`{"kind":"NODE_OUTPUT","nodeId":"request","field":"accessToken"}` directly,
or Set Variable can store it in the current Flow/Global RAM scope. Optional
mappings require a typed defaultValue; missing/null parents use that default,
while an existing wrong type fails. Bind statusCode/httpOk to Switch for status
routing. This example intentionally does not display or persist response content.

## Acceptance observations

| Change or action | Expected result |
| --- | --- |
| Successful JSON/form request | Receiver sees the note once; request node succeeds with zero uploadedBytes. |
| Multipart, KEEP (default example) | Receiver gets the PNG; normal local artifact retention continues. |
| Multipart, RELEASE_AFTER_CONFIRM | Complete 2xx transfer plus confirmed successful checkpoint schedules local release; maintenance removes it after pins close. Removal is asynchronous. |
| Receiver returns 404, RETURN_STATUS | Node succeeds with httpOk=false; Switch can route it. No redirect or retry occurs. |
| Same response, REQUIRE_2XX | HTTP_STATUS_REJECTED; configured error route or STOP applies. |
| Required JSON mapping absent/invalid | HTTP_RESPONSE_EXTRACTION_FAILED; no extracted output, artifact retained. Status rejection takes priority for a completely read non-2xx REQUIRE_2XX response. |
| Missing/expired/foreign artifact | ARTIFACT_UNAVAILABLE before the external request; no replacement screenshot. |
| Private address or invalid TLS | HTTP_DESTINATION_BLOCKED; node does not send request bytes. |
| Timeout, connection loss or partial write | Fixed failure and conservative remote outcome; no automatic retry or artifact release. A receiver may already have acted. |
| Pause, then Resume | Active request drains; next node parks. Resume does not repeat a completed request. |
| Cancel/owner exit | IO is cancelled and joined; safe outcome remains, artifacts follow normal retention. |

Use a fresh requestId for each deliberately new run. Do not retry an unknown
remote outcome without checking the receiver. These files and controlled tests
are not native-Windows, real-device, real-recipient or sustained-load evidence.
