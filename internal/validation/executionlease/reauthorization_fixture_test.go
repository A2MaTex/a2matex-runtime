package executionlease

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"os"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/validation/keyenvelope"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestBackendReauthorizationHandoff(t *testing.T) {
	raw, err := os.ReadFile("testdata/reauthorization/protocol-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	manifestRaw, err := os.ReadFile("testdata/reauthorization/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Files []struct{ Path, SHA256 string }
	}
	if json.Unmarshal(manifestRaw, &manifest) != nil || len(manifest.Files) != 1 || manifest.Files[0].SHA256 != hex.EncodeToString(sum[:]) || manifest.Files[0].SHA256 != "c1ace776e63a36fe1d2ba58bebaec47610c36a7b1ffe04976f3ef07f384c7f7e" {
		t.Fatal("Backend fixture digest changed")
	}
	type authorization struct {
		Lease, ServerTime string
		KeyEnvelope       json.RawMessage
	}
	var data struct {
		SigningKeyID, PublicSigningKeySpkiPem string
		TestKeys                              struct{ OldRuntimePrivateKeyPkcs8Pem, NewRuntimePrivateKeyPkcs8Pem string }
		Initial                               struct {
			Claims        json.RawMessage
			Authorization authorization
		}
		Claims                             json.RawMessage
		Authorization, ReplayAuthorization authorization
		SupersedingRenewal                 struct{ Lease, ServerTime string }
		Cases                              []json.RawMessage
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Cases) != 5 {
		t.Fatal("missing Backend cases")
	}
	v, err := New(Options{VerificationKeys: map[string]string{data.SigningKeyID: data.PublicSigningKeySpkiPem}})
	if err != nil {
		t.Fatal(err)
	}
	v.anchor, err = time.Parse(constants.ExecutionTimestampLayout, data.Initial.Authorization.ServerTime)
	if err != nil {
		t.Fatal(err)
	}
	v.since = func(time.Time) time.Duration { return 0 }
	oldClaims, err := decodeClaims(t.Context(), data.Initial.Claims)
	if err != nil {
		t.Fatal(err)
	}
	newClaims, err := decodeClaims(t.Context(), data.Claims)
	if err != nil {
		t.Fatal(err)
	}
	old, err := v.Verify(t.Context(), Request{Compact: data.Initial.Authorization.Lease, Mode: constants.LeaseVerificationInitial, Expected: oldClaims.expected()})
	if err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(constants.ExecutionTimestampLayout, data.Authorization.ServerTime)
	if err != nil {
		t.Fatal(err)
	}
	v.since = func(time.Time) time.Duration { return now.Sub(v.anchor) }
	result, err := v.Verify(t.Context(), Request{Compact: data.Authorization.Lease, Mode: constants.LeaseVerificationReauthorize, Current: old.Grant, Expected: newClaims.expected()})
	if err != nil || result.Grant == nil {
		t.Fatal("fresh replacement rejected", err)
	}
	if data.ReplayAuthorization.Lease != data.Authorization.Lease {
		t.Fatal("Backend replay changed signed grant")
	}
	if _, err = v.Verify(t.Context(), Request{Compact: data.Authorization.Lease, Mode: constants.LeaseVerificationReauthorize, Current: old.Grant, Expected: oldClaims.expected()}); err == nil {
		t.Fatal("old session binding accepted")
	}
	parseKey := func(raw string) *rsa.PrivateKey {
		block, _ := pem.Decode([]byte(raw))
		if block == nil {
			t.Fatal("missing test RSA key")
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return key.(*rsa.PrivateKey)
	}
	expected := keyenvelope.Expected{ReleaseID: newClaims.ReleaseID, RuntimeSessionID: newClaims.RuntimeSessionID, RuntimeKeyThumbprint: newClaims.RuntimeKeyThumbprint}
	newKey, oldKey := parseKey(data.TestKeys.NewRuntimePrivateKeyPkcs8Pem), parseKey(data.TestKeys.OldRuntimePrivateKeyPkcs8Pem)
	for _, auth := range []authorization{data.Authorization, data.ReplayAuthorization} {
		if err = keyenvelope.WithContentKey(t.Context(), keyenvelope.Request{Envelope: auth.KeyEnvelope, Expected: expected, PrivateKey: newKey}, func(_ context.Context, key []byte) error {
			if len(key) != constants.ProductContentKeyBytes {
				t.Fatal("invalid opened key")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err = keyenvelope.WithContentKey(t.Context(), keyenvelope.Request{Envelope: data.Authorization.KeyEnvelope, Expected: expected, PrivateKey: oldKey}, func(context.Context, []byte) error { t.Fatal("old key opened replacement"); return nil }); err == nil {
		t.Fatal("old key accepted")
	}
	renewalClock, err := time.Parse(constants.ExecutionTimestampLayout, data.SupersedingRenewal.ServerTime)
	if err != nil {
		t.Fatal(err)
	}
	v.since = func(time.Time) time.Duration { return renewalClock.Sub(v.anchor) }
	if _, err = v.Verify(t.Context(), Request{Compact: data.SupersedingRenewal.Lease, Mode: constants.LeaseVerificationRenew, Current: result.Grant, Expected: newClaims.expected()}); err != nil {
		t.Fatal("replacement cannot renew", err)
	}
}
