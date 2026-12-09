package productrun_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
	compiler "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// Four local acceptance groups validate the harness without calling a live Backend.
func TestJ15HarnessAcceptance(t *testing.T) {
	t.Run("configuration-and-download", func(t *testing.T) {
		catalog, e := nodecontract.NewDefaultRegistry()
		must(t, e)
		for _, name := range []string{"finite", "cyclic"} {
			raw, e := os.ReadFile("../../../examples/j15/compile-" + name + ".json")
			must(t, e)
			var source struct {
				EditorGraph json.RawMessage `json:"editorGraph"`
				InputSchema json.RawMessage `json:"inputSchema"`
			}
			must(t, json.Unmarshal(raw, &source))
			result, e := compiler.New(catalog).Compile(source.EditorGraph, source.InputSchema)
			must(t, e)
			if len(result.RuntimeIR) == 0 {
				t.Fatal("J15 example does not compile", result.Validation)
			}
		}
		root := t.TempDir()
		cfg := j15Config{BackendBaseURL: "http://127.0.0.1:1/api/v1", EligibleTokenFile: filepath.Join(root, "eligible"), DeniedTokenFile: filepath.Join(root, "denied"), ProductID: productID, FiniteReleaseID: newID(), CyclicReleaseID: newID(), RuntimeBinary: filepath.Join(root, "runtime"), RuntimeConfig: filepath.Join(root, "runtime.yaml"), OutputDirectory: filepath.Join(root, "output"), DeviceMode: "CONTROLLED", ADBSerials: []string{"device-a"}, ScenarioTimeout: "10m"}
		cfg.DeviceInputs = map[string]map[string]json.RawMessage{cfg.FiniteReleaseID: {"device-a": json.RawMessage(`{}`)}, cfg.CyclicReleaseID: {"device-a": json.RawMessage(`{}`)}}
		path := filepath.Join(root, "private.json")
		write := func(v any) { raw, e := json.Marshal(v); must(t, e); must(t, os.WriteFile(path, raw, 0600)) }
		write(cfg)
		_, e = j15Load(path)
		must(t, e)
		bad := cfg
		bad.DeviceMode = ""
		write(bad)
		if _, e = j15Load(path); e == nil {
			t.Fatal("implicit device mode accepted")
		}
		bad = cfg
		bad.ADBSerials = []string{"device-a", "device-a"}
		write(bad)
		if _, e = j15Load(path); e == nil {
			t.Fatal("duplicate serial accepted")
		}
		raw, e := json.Marshal(cfg)
		must(t, e)
		raw = append(raw[:len(raw)-1], []byte(`,"unknown":true}`)...)
		must(t, os.WriteFile(path, raw, 0600))
		if _, e = j15Load(path); e == nil {
			t.Fatal("unknown config field accepted")
		}
		if j15URL("https://user:secret@example.com") || j15URL("http://example.com") || j15URL("http://127.0.0.1/?") {
			t.Fatal("unsafe URL accepted")
		}
		must(t, os.WriteFile(cfg.EligibleTokenFile, []byte(" token-value\n"), 0600))
		token, e := j15Token(cfg.EligibleTokenFile)
		must(t, e)
		if token != "token-value" {
			t.Fatal("token file normalization")
		}
		payload := []byte("encrypted synthetic package bytes")
		var storageAuth atomic.Bool
		storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			storageAuth.Store(r.Header.Get("Authorization") != "")
			_, _ = w.Write(payload)
		}))
		defer storage.Close()
		var corrupt atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			digest := hash(payload)
			if corrupt.Load() {
				digest = strings.Repeat("0", 64)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": j15Download{Package: packagevalidation.PublicPackage{ProductID: productID, ReleaseID: cfg.FiniteReleaseID, Version: "1.0.0", PackageHash: digest}, FileName: "chosen.a2m", Size: fmt.Sprint(len(payload)), URL: storage.URL + "?signature=synthetic"}})
		}))
		defer server.Close()
		backend := j15NewHTTP(server.URL, "private-token", "")
		defer backend.close()
		d, e := j15Install(t.Context(), backend, cfg, cfg.FiniteReleaseID, filepath.Join(root, "products"))
		must(t, e)
		got, e := os.ReadFile(filepath.Join(root, "products", productID, d.FileName))
		must(t, e)
		if !bytes.Equal(got, payload) || storageAuth.Load() {
			t.Fatal("download modified bytes or forwarded credential")
		}
		corrupt.Store(true)
		if _, e = j15Install(t.Context(), backend, cfg, cfg.FiniteReleaseID, filepath.Join(root, "bad")); e == nil {
			t.Fatal("bad digest accepted")
		}
	})
	t.Run("retained-requests-and-cancellation", func(t *testing.T) {
		var bodies [][]byte
		var probes atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/runtime-info" {
				probes.Add(1)
				_, _ = w.Write([]byte(`{}`))
				return
			}
			raw, _ := io.ReadAll(r.Body)
			bodies = append(bodies, raw)
			if len(bodies) == 1 {
				w.WriteHeader(503)
			} else {
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer server.Close()
		client := j15NewHTTP(server.URL, "local", "")
		client.local = true
		defer client.close()
		must(t, client.call(t.Context(), "POST", "/mutation", map[string]string{"requestId": newID()}, nil, 200))
		if len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) || probes.Load() != 2 {
			t.Fatal("retry lost original request or readiness")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, e := client.request(ctx, "POST", "/mutation", nil, true); e == nil {
			t.Fatal("cancelled request succeeded")
		}
		private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"error":{"code":"AUTHORIZATION_INVALID","message":"SECRET"}}`))
		}))
		defer private.Close()
		reject := j15NewHTTP(private.URL, "", "")
		defer reject.close()
		if e := reject.call(t.Context(), "POST", "/bad", nil, nil, 200); e == nil || strings.Contains(e.Error(), "SECRET") {
			t.Fatal("error body leaked")
		}
	})
	t.Run("safe-event-framing", func(t *testing.T) {
		raw := []byte(`{"cursor":"9007199254740993","type":"PUBLISHER_MESSAGE","occurredAt":"2026-12-08T00:00:00.000Z","runGroupId":"group","payload":{"outcome":"SUCCESS","message":"Xin chào"}}`)
		must(t, j15SafeEvent("9007199254740993", constants.EventPublisherMessage, raw))
		if !j15CursorAfter("9007199254740993", "9007199254740992") || j15CursorAfter("2", "10") {
			t.Fatal("cursor precision")
		}
		for _, bad := range []string{strings.Replace(string(raw), `"payload":`, `"nodeId":"private","payload":`, 1), strings.Replace(string(raw), `"outcome":`, `"output":"private","outcome":`, 1)} {
			if j15SafeEvent("9007199254740993", constants.EventPublisherMessage, []byte(bad)) == nil {
				t.Fatal("private Product event accepted")
			}
		}
		if j15SafeEvent("1", "NODE_ATTEMPT_STATE_CHANGED", []byte(`{"cursor":"1","type":"NODE_ATTEMPT_STATE_CHANGED","payload":{}}`)) == nil {
			t.Fatal("technical Product event accepted")
		}
	})
	t.Run("owned-agent-http-and-recovery", func(t *testing.T) {
		f := setup(t, false, false)
		// Compile the readable finite example, replacing workflow inputs with known
		// synthetic literals. No customer graph is loaded or printed by this test.
		rawGraph, e := os.ReadFile("../../../examples/j15/compile-finite.json")
		must(t, e)
		var source struct {
			EditorGraph map[string]any `json:"editorGraph"`
		}
		must(t, json.Unmarshal(rawGraph, &source))
		values := map[string]any{"resourceId": "com.a2matex.test:id/value", "finishText": "never-finish", "tapX": 100, "sharedMarker": "shared-ready"}
		for _, raw := range source.EditorGraph["nodes"].([]any) {
			for key, b := range raw.(map[string]any)["bindings"].(map[string]any) {
				binding := b.(map[string]any)
				if binding["kind"] == "WORKFLOW_INPUT" {
					raw.(map[string]any)["bindings"].(map[string]any)[key] = map[string]any{"kind": "LITERAL", "value": values[binding["inputName"].(string)]}
				}
			}
		}
		graph, e := json.Marshal(source.EditorGraph)
		must(t, e)
		catalog, e := nodecontract.NewDefaultRegistry()
		must(t, e)
		compiled, e := compiler.New(catalog).Compile(graph, []byte(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`))
		must(t, e)
		if len(compiled.RuntimeIR) == 0 {
			t.Fatal("controlled J15 example failed compilation", compiled.Validation)
		}
		f.workflowChange = func(doc map[string]any) {
			clear(doc)
			must(t, json.Unmarshal(compiled.RuntimeIR, &doc))
		}
		f.install(t, true)
		root := t.TempDir()
		binary := j15Executable(filepath.Join(root, "agent"))
		must(t, j15Build(t.Context(), binary, "../../../cmd/agent"))
		adb := j15Executable(filepath.Join(root, "adb"))
		must(t, j15Build(t.Context(), adb, "./testdata/j15-adb"))
		must(t, os.WriteFile(adb+".json", []byte(`{"serials":["device-a","device-b"]}`), 0600))
		// Exercise actual helper argument handling, output and bounded digest journal.
		helper := execHelper(t, adb, "-s", "device-a", "shell", "-T", "input", "tap", "10", "20")
		if len(helper) != 0 {
			t.Fatal("tap unexpectedly returned output")
		}
		der, e := x509.MarshalPKIXPublicKey(f.signer.Public())
		must(t, e)
		keyFile := filepath.Join(root, "public.pem")
		must(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600))
		config := filepath.Join(root, "runtime.yaml")
		raw, e := json.Marshal(map[string]any{"production": map[string]any{"authorization_enabled": true, "clock_skew": "0s", "verification_key_files": map[string]string{"test": keyFile}}, "adb": map[string]any{"executable_path": adb, "allow_path_fallback": false}})
		must(t, e)
		must(t, os.WriteFile(config, raw, 0600))
		a, e := j15StartAgent(t.Context(), binary, config, root)
		must(t, e)
		defer func() { must(t, a.stop(context.WithoutCancel(t.Context()))) }()
		a.http.root = f.packageRoot
		d := j15Download{Package: packagevalidation.PublicPackage{ProductID: productID, ReleaseID: "22222222-2222-4222-8222-222222222222", Version: "1.0.0", PackageHash: f.hash}, FileName: "package.a2m"}
		// This is explicitly a fixture signer, not live Backend evidence.
		p := j15Prepare(t, t.Context(), a, d, "START", "")
		request := f.authorize(t, p, 45*time.Second, 2)
		body := map[string]any{"requestId": newID(), "runtimeSessionId": p.RuntimeSessionID, "authorization": request.Authorization, "devices": []map[string]any{{"adbSerial": "device-a", "inputs": json.RawMessage(`{}`)}, {"adbSerial": "device-b", "inputs": json.RawMessage(`{}`)}}}
		var start productrun.Snapshot
		must(t, a.http.call(t.Context(), "POST", "/product-runs", body, &start, 201))
		events, e := j15Observe(t.Context(), a.http, start.Cursor)
		must(t, e)
		finish, e := j15Wait(t.Context(), a, start.RunGroup.ID, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionSucceeded })
		must(t, e)
		must(t, j15WaitMessages(t.Context(), events))
		cursor, counts, e := events.stop()
		must(t, e)
		if counts[constants.EventPublisherMessage] == 0 || len(finish.Devices) != 2 || !j15CursorAfter(cursor, start.Cursor) {
			t.Fatal("missing startup replay/device/message evidence")
		}
		reconnect, e := j15Observe(t.Context(), a.http, cursor)
		must(t, e)
		_, _, e = reconnect.stop()
		must(t, e)
		var replay productrun.Snapshot
		must(t, a.http.call(t.Context(), "POST", "/product-runs", body, &replay, 200))
		if replay.RunGroup.ID != start.RunGroup.ID {
			t.Fatal("replay changed identity")
		}
		countsDB, e := j15DB(t.Context(), a)
		must(t, e)
		if countsDB["groups"] != 1 || countsDB["attempts"] == 0 {
			t.Fatal("SQLite evidence missing")
		}
		must(t, a.stop(context.WithoutCancel(t.Context())))
		// D4 intentionally checkpoints node outputs. J11 denies their Product
		// disclosure; it does not erase Read Text results from internal history.
		must(t, j15PrivateStore(t.Context(), a, request.Authorization.Lease, a.http.token, "shared-ready"))
		next, e := j15StartAgent(t.Context(), binary, config, root)
		must(t, e)
		defer func() { must(t, next.stop(context.WithoutCancel(t.Context()))) }()
		next.http.root = f.packageRoot
		must(t, next.http.call(t.Context(), "POST", "/product-runs", body, &replay, 200))
		if replay.RunGroup.Status != constants.ExecutionSucceeded {
			t.Fatal("finished result lost after reopen")
		}
		// Independently verify the private transcript never receives a compact lease.
		if a.logs.contains(request.Authorization.Lease) || a.logs.contains(a.http.token) {
			t.Fatal("secret leaked into agent stderr")
		}
	})
}

func execHelper(t *testing.T, path string, args ...string) []byte {
	t.Helper()
	out, e := exec.CommandContext(t.Context(), path, args...).Output()
	must(t, e)
	return out
}
