# Compilation fixture reference

`compilation-v1.json` records actual results from Backend
`WorkflowCompilerService.compileWorkflow`. It covers target mapping and
defaults, explicit timeout and partial retry overrides, an undeclared workflow
input, an invalid input schema, and an invalid node retry. The Go test compares
all validation fields and the full JSON value of the IR, including array order.

The original compilation fixtures used a projection of
`BASIC_NODE_DEFINITIONS` from Backend commit
`8d21b3218f158ad5266a2870fbc53e119e2f57d9` plus the staged
`feat/node-binding-kind` definition changes. The staged diff for
`src/routes/node-catalog/definitions` had SHA-256
`4465ebcd943f2a9b75af4d1595669dc5eacaddaaae81c29d0d7b6b4832978d2d`.
When the Backend definition semantics change, update the installed projection
and parity fixtures together and ship a corresponding Runtime build.

## G1 shared-contract refresh (2026-11-18)

The installed `../nodecontract/catalog_v1.json` now projects the current
`BASIC_NODE_DEFINITIONS` from Backend commit
`96a7b258fb47a55786f723bb68ce8d8a4bc2dd51`. The projection includes per-field
Set Variable/Switch binding kinds and Switch dynamic operand metadata.

The shared helpers now accept UUID Switch rule IDs, all 14 Backend operators,
finite decimal scalar bindings, and `number` workflow properties. Set Variable
requires explicit `FLOW` or `RUN_GROUP` scope, matching the Backend definition.

`binding-parity.json` replaces obsolete rule names consistently in configs,
bindings, edges, and expected paths. Assignment cases now supply explicit
`FLOW` where they previously assumed a default. All 36 complete expected
validation responses were checked directly against Backend
`EditorGraph.parse`, `validateEditorGraphTopology`,
`validateEditorGraphCatalog`, and `buildValidationOutput` using those current
definitions. Expected codes, messages, node IDs, paths, status, warnings, and
truncation match. The Backend checkout was not modified. Existing compilation,
targeting, port-count, and topology fixtures continue to pass unchanged.

G1 compiler-to-admission tests separately cover decimal workflow input assignment
and UUID Switch rules using test-only enabled callables. This does not enable
Set Variable or Switch execution in the shipped agent registry.

## Additive Key Event contract (2026-11-29)

The installed projection adds `android.key_event` from the Backend working
checkout at HEAD `606cc7b6bac4e4c9c6bfed4142471ed02d8c5a3f` plus its uncommitted
Key Event feature. The complete Backend definition's canonical SHA-256 is
`eb783960e2283319b957992a2bc745fe69c738ee0bc7d1e0adf5be55d61e2a66`.
This is source evidence, not a claim that the commit alone contains the feature
or that the database catalog has been published.

The metadata was projected directly from BASIC_NODE_DEFINITIONS with no database
access: handler, timeout 30,000 ms, minimum Runtime version 0.1.1, device-control
capability and empty input/output schemas. The native config contract uses the
same five ordered values: KEYCODE_ENTER, KEYCODE_SEARCH, KEYCODE_TAB, KEYCODE_BACK
and KEYCODE_HOME. Existing navigation entries remain unchanged.

Per the user's existing-tests-only scope, no new parity cases or test functions
were added. Existing compilation/binding/targeting fixtures pass unchanged;
registry inventory expectations were adapted. The five source-derived keys and
unchanged Back/Home handlers were additionally dispatched through the existing
smoke runner against a controlled executable. This does not establish full new
Editor Graph/IR diagnostic parity or native/live-device acceptance.

## T22 publisher-message parity — 2026-12-06

`publisher-message-parity.json` is an exact byte copy of Backend
`src/routes/workflow-validation/test/fixtures/publisher-message-parity.json` from
its inspected T20 working checkout. It contains 20 compiler cases and six UTF-8
boundary recipes. Tests preserve raw JSON surrogate escapes; they do not decode
invalid Unicode through an intermediate Go string or require a Backend checkout.

The shared Runtime policy has a 1024-byte decoded UTF-8 limit per outcome. Empty
outcomes are omitted canonically; nonempty policy independently requires Runtime
0.3.0. Source/editor metadata flexibility and installed catalog definitions are
unchanged. Raw IR admission independently checks messages and the version floor.

## Combined automation acceptance

`automation-acceptance-parity.json` records actual Backend compilation of the
conditional and forever requests in `examples/t23/`. It names the inspected
Backend commit and stores the source SHA-256 plus the complete Runtime IR's
recursive-key-sorted JSON SHA-256. The API acceptance test compiles the same
requests through Runtime HTTP and compares those independent expectations.
Source checks normalize CRLF to LF so Windows checkout line endings do not change
the expected semantic comparison; measurement reports retain actual source hashes.
Backend compilation uses BASIC_NODE_DEFINITIONS and a mocked repository; no
catalog publication, database or Backend source edit is needed. Regenerate
expectations from the actual Backend compiler, never from Runtime output alone.
