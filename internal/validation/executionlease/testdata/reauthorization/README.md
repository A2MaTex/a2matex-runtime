# Backend reauthorization fixtures

## Overview

Synthetic test-only output from the actual Backend authorization service,
Ed25519 signer, KeyService and isolated PostgreSQL transactions with controlled
clocks. This is the handoff for Runtime J14, not a runnable Product package or
proof that live Runtime reauthorization is implemented.

manifest.json pins protocol-vectors.json; the existing envelope suite pins the
digest and independently verifies signatures, stable identity, advancing
sequence, exact replay and RSA opening. The test-only old/new Runtime private
keys are deliberately public fixture material, never deployment/customer keys.
No Backend signing private key is included. Do not edit v2/v3/renewal fixtures.

| Fixture | Intended assertion |
| --- | --- |
| initial | START grant and old session/key; its expiry is the replacement clock |
| request / authorization | REAUTHORIZE same execution/family/package; fresh session/key, sequence +1; HTTP 201 |
| replayAuthorization | Same current compact lease/deadlines, allowed fresh OAEP ciphertext/serverTime; HTTP 200 |
| old-session-binding | Replacement grant does not match the initial Runtime session/key |
| old-key-opening | Initial Runtime private key cannot open the replacement envelope |
| supersedingRenewal | Later ordinary renewal retains replacement session/key, advances the grant; old reauthorization receipt subsequently returns 409 |

All timestamps are controlled test data. Use the recorded serverTime in verifier
tests, not today's wall clock. Runtime integration must additionally check its
live expired owner/session and preserve execution state; Backend fixture checks
do not establish that behavior. No invented signed invalid grant represents a
Backend denial.

To regenerate, provision a fresh empty disposable database named
a2matex_execution_auth_test_<hex>. Set EXECUTION_AUTHORIZATION_TEST_DATABASE_URL
and EXECUTION_REAUTHORIZATION_FIXTURE_OUTPUT=test/fixtures/execution-authorization/reauthorization,
then run the existing PostgreSQL test named "reauthorizes one expired family".
That suite applies the existing authorization-table SQL only to its guarded
disposable test database. It must never target the application database.
Regeneration changes synthetic keys/IDs and digest: review the output and update
the envelope test's pinned digest intentionally. Normal tests only read fixtures.

The Backend-only request/public key can support manual API preparation while J14
is pending; it must not be presented as a live Runtime-prepared REAUTHORIZE session.
See the focused Backend reauthorization spec for policy/race/manual acceptance.
