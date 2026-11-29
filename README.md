# A2MaTeX Runtime Agent

Local Go agent responsible for executing approved A2MaTeX workflows against selected Android devices.

The current codebase is the initial process foundation:

- typed configuration with Viper;
- structured logging with `log/slog`, central key-based redaction, and safe
  lifecycle and Local API records;
- compile-time dependency wiring with Google Wire;
- supervisor-owned startup, failure monitoring, and bounded graceful shutdown;
- a loopback-only Gin HTTP server;
- per-start local session authentication material and protected connection-file
  publication;
- public health and authenticated runtime-information endpoints.

B1 establishes the buildable Go project foundation, B2 provides validated
startup configuration, B3 coordinates the lifecycle of the currently
implemented HTTP component, and B4 protects operational logs through stable
fields, route-pattern request records, and redaction. B5 creates the local
session verifier and publishes its connection handoff after listener readiness,
and B6 applies that verifier to the Local API compatibility handshake. Device
discovery, workflow execution, persistence, and node handlers belong to later
phases and are not implemented yet.

## Requirements

- Go 1.25 or newer.
- Wire when regenerating dependency wiring.
- golangci-lint when running lint checks.

## Configuration

Runtime uses built-in defaults when no configuration file is supplied. Copy
`configs/config.example.yaml` to `configs/config.yaml`, edit the YAML, then run
`make run`. To select another file, use `make run CONFIG=/absolute/path/runtime.yaml`
or pass `--config /absolute/path/runtime.yaml` to the binary.
Supported file formats are YAML (`.yaml`, `.yml`) and JSON (`.json`).

Configuration precedence is:

1. command-line overrides;
2. explicitly selected configuration file;
3. built-in defaults.

Application settings come from the configuration file; Runtime does not load
`.env` files or read `A2MATEX_RUNTIME_*` environment overrides. Existing deployments
must move those values into YAML. OS conventions such as `PATH`, `XDG_*`, and
`LOCALAPPDATA` still apply to tool discovery and per-user directories.

```yaml
adb:
  executable_path: /absolute/path/platform-tools/adb
  allow_path_fallback: false

production:
  authorization_enabled: false
  verification_key_files: {}
  clock_skew: 30s
```

To enable Production authorization, populate `production.verification_key_files`
with the Backend's exact, case-sensitive signing kid mapped to an Ed25519 SPKI
`PUBLIC KEY` PEM file path, then set `authorization_enabled: true`. Relative paths
resolve from the selected YAML/JSON file directory. Files are read once at startup.
Only public PEM file paths are accepted as startup trust. Runtime receives only
public signing keys. See the [Runtime authorization setup guide](docs/production-authorization-setup.md)
for installation, YAML and restart commands, and the [Local API guide](docs/local-api.md)
for authentication and examples.

Supported command-line overrides:

```text
-config configs/config.yaml
-listen-address 127.0.0.1:9000
-log-level debug
```

The HTTP listener rejects non-loopback addresses.

Execution capacity equals the number of admitted selected devices. Users control
resource usage through device selection; there is no separate maximum-device
setting in YAML, environment, CLI or the run request. Only selected devices may
execute. The current public start API still accepts one device; H3/H4 add full
multi-device completion and public dispatch. Practical capacity depends on hardware.

Remove the former execution-concurrency section from local YAML files; unknown
configuration keys remain errors. Configuration loads only when selected with
`--config`; `make run` supplies `configs/config.yaml` by default. Managed clients
must also pass `--config` in their native spawn arguments to load deployment YAML.
The current Studio process manager does not yet supply this argument.

Unknown configuration-file keys and invalid values stop startup before the HTTP server is created. Configuration is loaded once; changing the file requires restarting Runtime.

## Commands

```bash
make wire
make fmt
make test
make build
make run
make lint
```

Local API foundation endpoints:

```text
GET /api/v1/health
GET /api/v1/runtime-info
```

`GET /api/v1/health` is the only unauthenticated endpoint and returns only the
process-liveness status. Every other request requires the per-start bearer token
published in `runtime-connection.json`. The authenticated Runtime-information
response exposes only the Runtime version, accepted Runtime IR format versions,
and currently implemented node handlers. Every non-health response uses
`Cache-Control: no-store`.
