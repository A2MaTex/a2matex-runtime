# Find Element API example — Runtime 0.4.0

This example compiles a simple Find → Tap workflow. Use a harmless test list.
The Runtime searches the current view, then scrolls the chosen container if needed.
No device command is sent by compilation; POST /runs executes real actions.

1. Start Runtime with the intended ADB configuration. Obtain the current base URL
   and local session token from the connection handshake/file using the shared
   authentication guide. Send `Authorization: Bearer <sessionToken>` on every API.
2. Prepare a list screen and use Studio's shared picker to obtain its exact
   container resource ID. Both `com.example:id/list` and `homeLazyColumn` are valid
   Find IDs when exposed by Android. The matched element itself needs no ID.
3. Send `compile-workflow.json` as the JSON body to
   `POST /api/v1/workflow-compilation`. Copy the returned Runtime IR.
4. Edit `device-inputs.json`: set `containerResourceId` and the keyword under
   `productTitle`. Use the exact case/accents displayed by the app. An empty keyword
   is invalid. Find matches either text OR content description automatically.
5. Refresh/select a READY device using the existing device APIs. Submit the IR
   through `POST /api/v1/runs` with a fresh requestId and one devices entry containing
   its exact adbSerial and the edited inputs. Use the existing run API envelope;
   `device-inputs.json` is only that device's inputs object, not a complete run body.
6. Observe the device and `GET /api/v1/runs/{runGroupId}`. Find success commits
   x/y, edges and raw text/contentDescription before the following Tap consumes
   x/y in Absolute Pixels. Description-only matches can have empty text.
7. Existing attempt-history and Development SSE show one Find attempt/outcome,
   not one record per internal capture. Product technical errors remain generic;
   configured Run messages are safe display content. Use existing run actions for
   Pause/Resume/Cancel; Pause waits for a node boundary, Cancel interrupts IO/waits.

## Defaults and observations

The example explicitly saves Contains, Down, 5 scrolls, 30000 ms search timeout,
100% safe-container travel, 500 ms swipe and 1000 ms after-scroll wait. All six
settings belong in one collapsed Advanced search group in Studio. Zero scrolls
checks one view. The timeout includes captures, matching, gestures and waits, so
five scrolls are not guaranteed. There is no custom gesture rectangle.

Find suppresses a matching ancestor when a usable matching descendant exists,
then returns the first independent match in XML order. It never guesses a card,
clickable ancestor or associated button. Search begins at the current position;
Back can restore/reset it depending on the app, and swipes can repeat/skip items.

For detail filtering: Find → Tap → Check Element waits for details → Read Text →
Switch. Rejection uses Back → Check Element waits for list → Swipe → Switch-controlled
Find again. Every cycle must still pass through Switch. Read Text needs a usable
resource ID and does not parse formatted prices automatically. A deliberate not-found
exit/recovery branch avoids accidentally resetting the search budget forever.

## Error checks

- Wrong keyword or exhausted search: ELEMENT_NOT_FOUND, no fabricated coordinates.
- Missing/duplicate usable container: ELEMENT_CONTAINER_NOT_FOUND/ELEMENT_AMBIGUOUS.
- Capture/device failure or unfinished operation at deadline: classified error/timeout,
  never successful absence. Cancel/shutdown/hard expiry prevents further dispatch.
- Old container/item/query/target config or gestureArea: validation error before IO.
- Failed revisit: old coordinates are unavailable. Re-find after screen movement.

Runtime/Backend fixture parity is automated; this guide is not evidence that a
particular app, real Android device or native Windows run has passed. T32 manual
acceptance remains with the tester. Refresh the Studio Runtime resources from the
matching build before testing; the 0.4.0 version alone does not prove the new shape.
