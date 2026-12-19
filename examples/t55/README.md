# Set Variable operations — Runtime 0.5.0

These editable workflows use the existing APIs and send no Android commands.
They demonstrate RAM variables and explicitly selected durable report values.
You still need a READY device/emulator to pass normal run admission.

| Compilation request | Device inputs | Expected saved report |
| --- | --- | --- |
| [compile-workflow.json](compile-workflow.json) | [inputs.json](inputs.json) | Iteration: 4, Amount: 12.5, Message: "Iteration 4 ready" |
| [compile-loop.json](compile-loop.json) | `{}` | Iteration: 5 |
| [compile-failure.json](compile-failure.json) | `{}` | Score: 7 |

## Run in Postman

1. Start Runtime using `make run` from the Runtime repository. Follow the
   [local authentication guide](../../../a2matex-plan/components/a2matex-runtime/integration/local_authentication.md)
   to obtain apiBaseUrl and sessionToken. Set Postman's baseUrl to the full API
   base, including `/api/v1`, and use that session token as Bearer authentication
   on every request.
2. POST `{{baseUrl}}/devices/refresh` with no body, then GET
   `{{baseUrl}}/devices`. Copy an exact READY adbSerial. These demo workflows
   themselves neither discover nor connect an Android device.
3. POST `{{baseUrl}}/workflow-compilation` with JSON body equal to the complete
   chosen compilation file. Expect 200, `validation.status: "VALID"`, and a
   runtimeIr object with minimumRuntimeVersion 0.5.0.
4. POST `{{baseUrl}}/runs` with this shape:

   ```json
   {
     "requestId": "268b5cd8-3b0b-47da-9d58-e60ccbfe5938",
     "runtimeIr": {},
     "devices": [
       {
         "adbSerial": "REPLACE_WITH_READY_SERIAL",
         "inputs": { "numericText": "12.5" }
       }
     ]
   }
   ```

   Replace runtimeIr with the entire returned object, and replace the serial.
   For the loop/failure examples, use `inputs: {}`. Use a fresh UUID requestId
   for each new run. Expect 201 and copy `runGroup.id`. Identical replay returns
   200 with the same run, without applying another increment.
5. GET `{{baseUrl}}/runs/{runGroupId}` until terminal, then GET
   `{{baseUrl}}/runs/{runGroupId}/reports`. Expect SUCCEEDED and the corresponding
   report values above. Set Variable's attempt output stays `{}`; its scalar
   result is read later through a variable binding, not NODE_OUTPUT.

## What each workflow proves

The main workflow assigns iteration 1 and an empty message, converts the workflow
input string to a number, calculates `(iteration + 1) * 2`, then joins three text
parts. Changing the operators changes the ordered fold; multiplication does not
take automatic precedence. Numeric strings require Convert before Calculate.

The loop initializes a Flow variable once, then Switch routes either to another
increment or to Save Report and End. Starting at 1 produces four increments and
report value 5. To manually observe Pause/Resume, add a Delay node inside the
loop or a nonzero delay after success on increment, compile again, then use the
existing run controls. Resume continues from the confirmed boundary; it does not
repeat a successful increment. See the
[Studio integration guide](../../../a2matex-plan/components/a2matex-runtime/integration/studio.md)
for the exact run-control requests.

The failure workflow seeds score 7 and attempts division by zero. Its error edge
continues to Save Report, which must still read 7. The run succeeds because the
error is handled; the divide attempt itself is FAILED with COMMAND_INPUT_UNSUPPORTED.
Changing its error policy to STOP and removing its error edge stops the run before
the report. No partial arithmetic value is published in either case.

## Concurrency, privacy and storage

Add a second READY device to run independent Flow examples concurrently. Each
has its own iteration/message and report. Run-group variables are shared, and
each operation's read/modify/commit is atomic. Multiple devices assigning the
same initial value can still reset each other's work: these examples deliberately
use Flow counters. Exact shared initialization is not an implicit barrier.

Only Save Report's selected values survive shutdown. RAM variables are cleared
after the group ends and cannot resume after Runtime restart. Reports can be read
again using the new local token. Operands/results are absent from ordinary
attempt outputs, SSE and Run messages. Do not select credentials in Save Report.

The controlled tests compile these exact three files and exercise the real
admission, runner and SQLite path. They also pause/resume the loop after its first
confirmed increment. No additional smoke command or live device action is needed
for those automated checks; real-device/native Windows acceptance stays separate.
