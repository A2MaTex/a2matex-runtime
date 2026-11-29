# Runtime production authorization setup

This guide is complete within the Runtime repository. It requires a compatible
Runtime build, a trusted public signing PEM and the exact signing key ID supplied
by the authorization issuer/deployment owner. No Backend source or planning
repository checkout is required.

## 1. Obtain public trust

Ask the issuer's deployment owner for its active key ID (`kid`) and corresponding
Ed25519 SPKI PUBLIC KEY PEM. The ID is case-sensitive. Do not generate an unrelated
key pair locally: it would not verify the issuer's signatures.

Runtime only receives the public signing key. The issuer keeps its private
signing key. Runtime separately creates a session RSA private key in memory to
decrypt the content key encrypted for its session; that key is not this PEM file.

## 2. Install the public PEM

From this repository root, create the local key directory:

```bash
mkdir -p configs/keys
```

Save the provided public PEM as `configs/keys/staging-lease-v1.public.pem`, using
the actual issuer ID in your filename/config. Its contents must have this form:

```text
-----BEGIN PUBLIC KEY-----
<issuer-provided Ed25519 SPKI public-key data>
-----END PUBLIC KEY-----
```

The placeholder is not a usable key. Check the supplied file's encoding:

```bash
openssl pkey -pubin -in configs/keys/staging-lease-v1.public.pem -pubcheck -noout
```

This checks key consistency; Runtime additionally requires Ed25519 and rejects
wrong key types during enabled startup. Local PEMs under `configs/keys` are
ignored by Git. Public PEMs may be included by a trusted packaging process.

## 3. Configure YAML

For a new local configuration, copy the template once:

```bash
cp -n configs/config.example.yaml configs/config.yaml
```

Merge this section into `configs/config.yaml`, preserving existing ADB and other
settings. ADB requires a configured absolute executable path or the bundled tool.

```yaml
production:
  authorization_enabled: true
  verification_key_files:
    staging-lease-v1: keys/staging-lease-v1.public.pem
  clock_skew: 30s
```

Public PEM paths resolve relative to the selected YAML/JSON file's directory.
Absolute paths are also accepted. The ID must match the issuer's signing ID
exactly. `verification_key_files` is the only startup trust setting; inline PEM
configuration is rejected, including the removed `verification_keys` field.
No application `.env` or `A2MATEX_RUNTIME_*` override is loaded.

`clock_skew` accepts `0s`–`30s` and allows future issuance/not-before timestamps
within that tolerance. It does not extend authorization expiry. Disabled
authorization makes protected execution unavailable; it does not skip verification.
Missing/unreadable public files fail loading, and empty or invalid enabled trust
fails before HTTP readiness. Files are read once at startup.

## 4. Start or restart

From the Runtime checkout:

```bash
make run
```

For a versioned binary or installation:

```bash
make build
./bin/a2matex-runtime --config configs/config.yaml
```

On Windows, use the installed native binary:

```powershell
.\a2matex-runtime.exe --config .\configs\config.yaml
```

Stop the existing owned Runtime before starting its replacement. Native clients
must pass `--config <trusted-absolute-path>` alongside their owner-pipe arguments
to load custom trust. Configuration changes require a new Runtime process.

Use the [Local API guide](local-api.md) to obtain current connection credentials
and check readiness. Successful startup validates configuration, not purchase
eligibility or a complete protected run. Protected execution also requires an
eligible issuer authorization, a valid installed package and ready target devices.

## 5. Key rotation

Install a newly supplied public key under a new ID before the issuer starts using
it. Keep previous public entries while their authorizations remain valid. Never
replace key material under an existing ID. Restart Runtime after changing trust.
