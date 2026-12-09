package productrun_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productsession"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"gopkg.in/yaml.v3"
)

var j15ConfigFile = flag.String("j15-config", "", "opt-in private live Backend acceptance configuration")

type j15CheckResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}
type j15Report struct {
	Version     string               `json:"runtimeVersion"`
	Host        string               `json:"host"`
	Mode        string               `json:"deviceMode"`
	Commit      string               `json:"runtimeCommit"`
	DiffHash    string               `json:"runtimeDiffHash"`
	BinaryHash  string               `json:"binaryHash"`
	HarnessHash string               `json:"harnessHash"`
	Checks      []j15CheckResult     `json:"checks"`
	Counts      map[string]int64     `json:"sqliteCounts,omitempty"`
	Packages    []j15PackageEvidence `json:"packages,omitempty"`
}

type j15PackageEvidence struct {
	ProductID string `json:"productId"`
	ReleaseID string `json:"releaseId"`
	Hash      string `json:"packageHash"`
}

func TestJ15BackendIntegration(t *testing.T) {
	if *j15ConfigFile == "" {
		t.Skip("J15 live Backend acceptance is opt-in: supply -args -j15-config=/absolute/private/j15.json")
	}
	c, err := j15Load(*j15ConfigFile)
	must(t, err)
	if entries, e := os.ReadDir(c.OutputDirectory); e == nil && len(entries) > 0 {
		t.Fatal("J15 requires an empty output directory")
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		t.Fatal("cannot inspect evidence directory")
	}
	must(t, os.MkdirAll(c.OutputDirectory, 0700))
	eligible, err := j15Token(c.EligibleTokenFile)
	must(t, err)
	denied, err := j15Token(c.DeniedTokenFile)
	must(t, err)
	backend := j15NewHTTP(c.BackendBaseURL, eligible, "")
	defer backend.close()
	report := j15Report{Version: "0.3.0", Host: runtime.GOOS + "/" + runtime.GOARCH, Mode: c.DeviceMode}
	binary, err := os.ReadFile(c.RuntimeBinary)
	must(t, err)
	report.BinaryHash = hash(binary)
	clear(binary)
	sourceHash := sha256.New()
	for _, name := range []string{"backend_integration_test.go", "backend_client_test.go", "backend_agent_test.go", "backend_harness_test.go", "testdata/j15-adb/main.go"} {
		_, _ = sourceHash.Write([]byte(name + "\x00"))
		file, e := os.Open(name)
		must(t, e)
		_, e = io.Copy(sourceHash, file)
		closeErr := file.Close()
		must(t, e)
		must(t, closeErr)
	}
	report.HarnessHash = hex.EncodeToString(sourceHash.Sum(nil))
	for _, entry := range []struct {
		args   []string
		target *string
	}{{[]string{"rev-parse", "HEAD"}, &report.Commit}, {[]string{"diff", "HEAD", "--binary"}, &report.DiffHash}} {
		cmd := exec.Command("git", entry.args...)
		if out, e := cmd.Output(); e == nil {
			if entry.target == &report.DiffHash {
				*entry.target = hash(out)
			} else {
				*entry.target = strings.TrimSpace(string(out))
			}
		}
	}
	t.Cleanup(func() {
		raw, e := json.MarshalIndent(report, "", "  ")
		if e != nil || os.WriteFile(filepath.Join(c.OutputDirectory, "results.json"), raw, 0600) != nil {
			t.Error("write redacted J15 report")
		}
	})
	if c.OlderReleaseID == "" {
		report.Checks = append(report.Checks, j15CheckResult{"eligible older installed Release", "Pending"})
	}
	for _, gate := range []string{"Launcher UI acceptance", "Android UI/business observations", "8-12 hour sustained workload"} {
		report.Checks = append(report.Checks, j15CheckResult{gate, "Pending"})
	}
	if runtime.GOOS != "windows" {
		report.Checks = append(report.Checks, j15CheckResult{"native Windows execution", "Pending"})
	}
	if c.DeviceMode != "ANDROID" {
		report.Checks = append(report.Checks, j15CheckResult{"real Android execution", "Pending"})
	}
	run := func(name string, fn func(*testing.T, context.Context, *j15Agent)) {
		t.Run(name, func(t *testing.T) {
			status := "Fail"
			defer func() { report.Checks = append(report.Checks, j15CheckResult{name, status}) }()
			timeout, _ := time.ParseDuration(c.ScenarioTimeout)
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			root := filepath.Join(c.OutputDirectory, name)
			must(t, os.MkdirAll(root, 0700))
			config := filepath.Join(root, "runtime.yaml")
			adb := ""
			if c.DeviceMode == "CONTROLLED" {
				adb = j15Executable(filepath.Join(root, "adb"))
				must(t, j15Build(ctx, adb, "./testdata/j15-adb"))
				raw, e := json.Marshal(map[string]any{"serials": c.ADBSerials})
				must(t, e)
				must(t, os.WriteFile(adb+".json", raw, 0600))
			}
			must(t, j15YAML(c.RuntimeConfig, config, adb))
			a, e := j15StartAgent(ctx, c.RuntimeBinary, config, root)
			must(t, e)
			defer func() {
				if e := a.stop(context.WithoutCancel(ctx)); e != nil {
					t.Error(e)
					status = "Fail"
				}
			}()
			a.http.root = filepath.Join(root, "products")
			fn(t, ctx, a)
			if !t.Failed() {
				status = "Pass"
			}
		})
	}
	run("A-package-execution", func(t *testing.T, ctx context.Context, a *j15Agent) {
		for _, release := range []string{c.FiniteReleaseID, c.OlderReleaseID} {
			if release == "" {
				continue
			}
			d, e := j15Install(ctx, backend, c, release, a.http.root)
			must(t, e)
			report.Packages = append(report.Packages, j15PackageEvidence{d.Package.ProductID, d.Package.ReleaseID, d.Package.PackageHash})
			baseline := j15JournalCount(t, a, c)
			start, body := j15StartProduct(t, ctx, backend, a, c, d)
			events, e := j15Observe(ctx, a.http, start.Cursor)
			must(t, e)
			defer events.stop()
			finish, e := j15Wait(ctx, a, start.RunGroup.ID, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionSucceeded })
			must(t, e)
			if finish.Product != d.Package || len(finish.Devices) != len(c.ADBSerials) {
				t.Fatal("finite Product identity/device count changed")
			}
			if c.DeviceMode == "CONTROLLED" && j15JournalCount(t, a, c)-baseline != 2*len(c.ADBSerials) {
				t.Fatal("finite example did not dispatch exactly one Tap and one bound Input Text per device")
			}
			must(t, j15WaitMessages(ctx, events))
			var replay productrun.Snapshot
			before := j15JournalCount(t, a, c)
			must(t, a.http.call(ctx, "POST", "/product-runs", body, &replay, 200))
			if replay.RunGroup.ID != start.RunGroup.ID || before != j15JournalCount(t, a, c) {
				t.Fatal("START replay dispatched another action")
			}
			cursor, _, e := events.stop()
			must(t, e)
			reconnect, e := j15Observe(ctx, a.http, cursor)
			must(t, e)
			_, _, e = reconnect.stop()
			must(t, e)
			// End the use of this Release before downloading another to the same folder.
		}
		counts, e := j15DB(ctx, a)
		must(t, e)
		if counts["attempts"] == 0 {
			t.Fatal("HTTP success without persisted execution")
		}
		report.Counts = counts
	})
	run("B-permission-continuation", func(t *testing.T, ctx context.Context, a *j15Agent) {
		d, e := j15Install(ctx, backend, c, c.CyclicReleaseID, a.http.root)
		must(t, e)
		report.Packages = append(report.Packages, j15PackageEvidence{d.Package.ProductID, d.Package.ReleaseID, d.Package.PackageHash})
		start, body := j15StartProduct(t, ctx, backend, a, c, d)
		id := start.RunGroup.ID
		events, e := j15Observe(ctx, a.http, start.Cursor)
		must(t, e)
		defer events.stop()
		must(t, j15WaitMessages(ctx, events))
		must(t, j15Action(ctx, a, id, "PAUSE"))
		paused, e := j15Wait(ctx, a, id, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionPaused })
		must(t, e)
		auth := body["authorization"].(productrun.Authorization)
		claim, e := j15Claims(auth.Lease)
		must(t, e)
		refresh, e := time.Parse(constants.ExecutionTimestampLayout, paused.Authorization.RefreshAfter)
		must(t, e)
		must(t, j15Sleep(ctx, time.Until(refresh)+time.Second))
		renewBody := map[string]any{"requestId": newID(), "executionId": id, "runtimeSessionId": paused.Authorization.RuntimeSessionID, "currentLeaseId": claim.LeaseID, "sequence": claim.Sequence}
		var issued struct {
			Data struct {
				Authorization struct {
					Lease      string `json:"lease"`
					ServerTime string `json:"serverTime"`
				} `json:"authorization"`
			} `json:"data"`
		}
		route := "/execution-authorizations/" + paused.Authorization.LeaseFamilyID + "/renew"
		must(t, backend.call(ctx, "POST", route, renewBody, &issued, 201, 200))
		local := map[string]any{"requestId": newID(), "runtimeSessionId": paused.Authorization.RuntimeSessionID, "authorization": issued.Data.Authorization}
		var view productrun.AuthorizationView
		must(t, a.http.call(ctx, "POST", "/product-runs/"+id+"/authorization/renew", local, &view, 200))
		must(t, a.http.call(ctx, "POST", "/product-runs/"+id+"/authorization/renew", local, nil, 200)) // deliberately discarded first reply, same exact intent
		must(t, backend.call(ctx, "POST", route, renewBody, nil, 200))
		if view.RuntimeSessionID != paused.Authorization.RuntimeSessionID || view.Sequence <= paused.Authorization.Sequence {
			t.Fatal("renewal changed session or failed to advance")
		}
		paused, e = j15Wait(ctx, a, id, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionPaused })
		must(t, e)
		if paused.Authorization.Sequence != view.Sequence {
			t.Fatal("renewed view did not commit")
		}
		must(t, j15Action(ctx, a, id, "RESUME"))
		_, e = j15Wait(ctx, a, id, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionRunning })
		must(t, e)
		// Preserve explicit Pause across both hard expiry and reauthorization.
		must(t, j15Action(ctx, a, id, "PAUSE"))
		expired, e := j15Wait(ctx, a, id, func(s productrun.Snapshot) bool {
			return s.RunGroup.Status == constants.ExecutionPaused && s.Authorization.State == "EXPIRED"
		})
		must(t, e)
		expires, e := time.Parse(constants.ExecutionTimestampLayout, expired.Authorization.ExpiresAt)
		must(t, e)
		must(t, j15Sleep(ctx, time.Until(expires)+time.Second))
		prepared := j15Prepare(t, ctx, a, d, "REAUTHORIZE", id)
		replacement, e := j15Authorize(ctx, backend, prepared)
		must(t, e)
		rebody := map[string]any{"requestId": newID(), "runtimeSessionId": prepared.RuntimeSessionID, "authorization": replacement}
		var resumed productrun.Snapshot
		rePath := "/product-runs/" + id + "/authorization/reauthorize"
		before := j15JournalCount(t, a, c)
		must(t, a.http.call(ctx, "POST", rePath, rebody, &resumed, 200))
		must(t, a.http.call(ctx, "POST", rePath, rebody, nil, 200))
		if resumed.RunGroup.Status != constants.ExecutionPaused || resumed.RunGroup.ID != id || resumed.Authorization.RuntimeSessionID == expired.Authorization.RuntimeSessionID || resumed.Authorization.Sequence <= expired.Authorization.Sequence || resumed.Authorization.LeaseFamilyID != expired.Authorization.LeaseFamilyID {
			t.Fatal("reauthorization lost paused owner/family binding")
		}
		for i, d := range resumed.Devices {
			if i >= len(expired.Devices) || d.ID != expired.Devices[i].ID {
				t.Fatal("reauthorization created device executions")
			}
		}
		if before != j15JournalCount(t, a, c) {
			t.Fatal("paused reauthorization redispatched an action")
		}
		changed := map[string]any{"requestId": rebody["requestId"], "runtimeSessionId": newID(), "authorization": replacement}
		status, _, e := a.http.request(ctx, "POST", rePath, changed, false)
		must(t, e)
		if status != 409 {
			t.Fatal("changed reauthorization replay did not conflict")
		}
		must(t, j15Action(ctx, a, id, "RESUME"))
		must(t, j15WaitMessagesAfter(ctx, events, events.count(constants.EventPublisherMessage)))
		must(t, j15Action(ctx, a, id, "CANCEL"))
		_, e = j15Wait(ctx, a, id, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionCancelled })
		must(t, e)
		if a.logs.contains(eligible) || a.logs.contains(auth.Lease) || a.logs.contains(replacement.Lease) {
			t.Fatal("private authorization leaked to agent logs")
		}
		_, _, e = events.stop()
		must(t, e)
		must(t, a.stop(context.WithoutCancel(ctx)))
		must(t, j15PrivateStore(ctx, a, eligible, a.http.token, auth.Lease, replacement.Lease))
	})
	run("C-rejection-privacy", func(t *testing.T, ctx context.Context, a *j15Agent) { j15Negatives(t, ctx, backend, a, c, denied) })
	run("D-owner-recovery", func(t *testing.T, ctx context.Context, a *j15Agent) {
		d, e := j15Install(ctx, backend, c, c.CyclicReleaseID, a.http.root)
		must(t, e)
		start, body := j15StartProduct(t, ctx, backend, a, c, d)
		_, e = j15Wait(ctx, a, start.RunGroup.ID, func(s productrun.Snapshot) bool { return s.RunGroup.Status == constants.ExecutionRunning })
		must(t, e)
		must(t, a.crash())
		before := j15JournalCount(t, a, c)
		// Reopen the same disposable store, but with new local credentials and no RAM continuation.
		next, e := j15StartAgent(ctx, c.RuntimeBinary, filepath.Join(filepath.Dir(a.http.root), "runtime.yaml"), filepath.Dir(a.http.root))
		must(t, e)
		defer func() { must(t, next.stop(context.WithoutCancel(ctx))) }()
		next.http.root = a.http.root
		var history productrun.Snapshot
		must(t, next.http.call(ctx, "GET", "/product-runs/"+start.RunGroup.ID, nil, &history, 200))
		if history.RunGroup.Status != constants.ExecutionInterrupted {
			t.Fatal("crashed old run was not interrupted")
		}
		must(t, next.http.call(ctx, "POST", "/product-runs", body, &history, 200))
		if before != j15JournalCount(t, next, c) {
			t.Fatal("restart replay dispatched old work")
		}
		status, _, e := next.http.request(ctx, "POST", "/product-sessions", map[string]any{"requestId": newID(), "purpose": "REAUTHORIZE", "runGroupId": start.RunGroup.ID, "package": map[string]string{"packageRef": c.ProductID + "/" + d.FileName, "packageHash": d.Package.PackageHash, "launcherVersion": "0.3.0"}}, false)
		must(t, e)
		if status != 409 {
			t.Fatal("restarted old run offered reauthorization")
		}
		// A fresh independent run still works, and intentional owner exit must settle it.
		fresh, _ := j15StartProduct(t, ctx, backend, next, c, d)
		must(t, next.stop(context.WithoutCancel(ctx)))
		reopened, e := j15StartAgent(ctx, c.RuntimeBinary, filepath.Join(filepath.Dir(a.http.root), "runtime.yaml"), filepath.Dir(a.http.root))
		must(t, e)
		defer func() { must(t, reopened.stop(context.WithoutCancel(ctx))) }()
		reopened.http.root = a.http.root
		must(t, reopened.http.call(ctx, "GET", "/product-runs/"+fresh.RunGroup.ID, nil, &history, 200))
		if history.RunGroup.Status != constants.ExecutionCancelled {
			t.Fatal("intentional owner exit did not commit Cancel")
		}
	})
}

func j15StartProduct(t *testing.T, ctx context.Context, b *j15HTTP, a *j15Agent, c j15Config, d j15Download) (productrun.Snapshot, map[string]any) {
	t.Helper()
	var inspected struct {
		Package struct {
			ProductID   string `json:"productId"`
			ReleaseID   string `json:"releaseId"`
			PackageHash string `json:"packageHash"`
		} `json:"package"`
	}
	must(t, a.http.call(ctx, "POST", "/product-packages/input-schema", map[string]string{"packageRef": c.ProductID + "/" + d.FileName, "launcherVersion": "0.3.0"}, &inspected, 200))
	if inspected.Package.PackageHash != d.Package.PackageHash || inspected.Package.ReleaseID != d.Package.ReleaseID {
		t.Fatal("schema did not identify installed Release")
	}
	var inventory struct {
		Devices []struct {
			Serial string `json:"adbSerial"`
			Status string `json:"status"`
		} `json:"devices"`
	}
	must(t, a.http.call(ctx, "POST", "/devices/refresh", nil, &inventory, 200))
	ready := map[string]bool{}
	for _, dev := range inventory.Devices {
		ready[dev.Serial] = dev.Status == "READY"
	}
	for _, serial := range c.ADBSerials {
		if !ready[serial] {
			t.Fatal("selected test device is not ready")
		}
	}
	p := j15Prepare(t, ctx, a, d, "START", "")
	authorization, e := j15Authorize(ctx, b, p)
	must(t, e)
	claim, e := j15Claims(authorization.Lease)
	must(t, e)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(time.Unix(claim.ExpiresAt, 0)) {
		t.Fatal("scenarioTimeout is shorter than actual grant lifetime; configure shorter test Backend leases")
	}
	devices := make([]map[string]any, len(c.ADBSerials))
	for i, serial := range c.ADBSerials {
		devices[i] = map[string]any{"adbSerial": serial, "inputs": c.DeviceInputs[d.Package.ReleaseID][serial]}
	}
	body := map[string]any{"requestId": newID(), "runtimeSessionId": p.RuntimeSessionID, "authorization": authorization, "devices": devices}
	var s productrun.Snapshot
	must(t, a.http.call(ctx, "POST", "/product-runs", body, &s, 201))
	if s.RunGroup.ID != p.ExecutionID || s.Authorization.RuntimeSessionID != p.RuntimeSessionID || s.RunGroup.Summary.Queued != len(devices) || s.Authorization.State != "ACTIVE" {
		t.Fatal("protected start lost frozen admission identity")
	}
	return s, body
}
func j15Prepare(t *testing.T, ctx context.Context, a *j15Agent, d j15Download, purpose, id string) productsession.Prepared {
	t.Helper()
	body := map[string]any{"requestId": newID(), "purpose": purpose, "package": map[string]string{"packageRef": d.Package.ProductID + "/" + d.FileName, "packageHash": d.Package.PackageHash, "launcherVersion": "0.3.0"}}
	if id != "" {
		body["runGroupId"] = id
	}
	var p productsession.Prepared
	for {
		err := a.http.call(ctx, "POST", "/product-sessions", body, &p, 201, 200)
		if err == nil {
			break
		}
		var status *j15StatusError
		if purpose != "REAUTHORIZE" || !errors.As(err, &status) || status.code != "RUNTIME_BUSY" {
			must(t, err)
		}
		must(t, j15Sleep(ctx, j15PollInterval))
	}
	if p.Package != d.Package || p.Purpose != constants.ProductSessionPurpose(purpose) || p.RuntimeSessionID == "" {
		t.Fatal("preparation package/purpose mismatch")
	}
	return p
}

type j15UntrustedClaims struct {
	LeaseID   string `json:"leaseId"`
	Sequence  int64  `json:"sequence"`
	ExpiresAt int64  `json:"expiresAt"`
}

func j15Claims(lease string) (j15UntrustedClaims, error) {
	var c j15UntrustedClaims
	parts := strings.Split(lease, ".")
	if len(parts) != 3 {
		return c, errors.New("invalid Backend lease format")
	}
	raw, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil || json.Unmarshal(raw, &c) != nil || c.LeaseID == "" || c.Sequence <= 0 {
		return c, errors.New("invalid Backend lease metadata")
	}
	return c, nil
}
func j15Action(ctx context.Context, a *j15Agent, id, action string) error {
	return a.http.call(ctx, "POST", "/product-runs/"+id+"/actions", map[string]string{"action": action}, nil, 200, 202)
}
func j15WaitMessages(ctx context.Context, l *j15Events) error { return j15WaitMessagesAfter(ctx, l, 0) }
func j15WaitMessagesAfter(ctx context.Context, l *j15Events, before int) error {
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for l.count(constants.EventPublisherMessage) <= before {
		l.mu.Lock()
		err := l.err
		l.mu.Unlock()
		if err != nil {
			return err
		}
		if e := j15Sleep(wait, j15PollInterval); e != nil {
			return errors.New("publisher message did not arrive within observation bound")
		}
	}
	return nil
}
func j15JournalCount(t *testing.T, a *j15Agent, c j15Config) int {
	t.Helper()
	if c.DeviceMode != "CONTROLLED" {
		return -1
	}
	total := 0
	for _, serial := range c.ADBSerials {
		raw, e := os.ReadFile(filepath.Join(filepath.Dir(a.http.root), hash([]byte(serial))+".journal"))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		must(t, e)
		total += strings.Count(string(raw), "\n")
	}
	return total
}
func j15Negatives(t *testing.T, ctx context.Context, b *j15HTTP, a *j15Agent, c j15Config, denied string) {
	t.Helper()
	d, e := j15Install(ctx, b, c, c.FiniteReleaseID, a.http.root)
	must(t, e)
	bad := j15NewHTTP(a.http.base, "wrong-local-token", a.http.root)
	defer bad.close()
	status, _, e := bad.request(ctx, "GET", "/runtime-info", nil, false)
	must(t, e)
	if status != 401 {
		t.Fatal("wrong local token accepted")
	}
	p := j15Prepare(t, ctx, a, d, "START", "")
	noAuth := j15NewHTTP(b.base, "", "")
	defer noAuth.close()
	status, _, e = noAuth.request(ctx, "POST", "/execution-authorizations", j15AuthorizeBody(p), false)
	must(t, e)
	if status != 401 {
		t.Fatal("missing Backend token accepted")
	}
	deniedClient := j15NewHTTP(b.base, denied, "")
	defer deniedClient.close()
	status, denial, e := deniedClient.request(ctx, "POST", "/execution-authorizations", j15AuthorizeBody(p), false)
	must(t, e)
	if status != 403 || !bytes.Contains(denial, []byte("Error.ExecutionAuthorizationDenied")) {
		t.Fatal("denied test user did not get eligibility denial")
	}
	clear(denial)
	// Selection/session mismatch must fail before execution, independently of
	// signature tampering and the key-envelope mismatch below.
	status, _, e = a.http.request(ctx, "POST", "/product-sessions", map[string]any{"requestId": newID(), "purpose": "START", "package": map[string]string{"packageRef": c.ProductID + "/" + d.FileName, "packageHash": strings.Repeat("0", 64), "launcherVersion": "0.3.0"}}, false)
	must(t, e)
	if status != 422 {
		t.Fatal("changed installed-package hash accepted")
	}
	valid, e := j15Authorize(ctx, b, p)
	must(t, e)
	status, _, e = a.http.request(ctx, "POST", "/product-runs", map[string]any{"requestId": newID(), "runtimeSessionId": newID(), "authorization": valid, "devices": []map[string]any{{"adbSerial": c.ADBSerials[0], "inputs": c.DeviceInputs[c.FiniteReleaseID][c.ADBSerials[0]]}}}, false)
	must(t, e)
	if status != 409 {
		t.Fatal("unknown Runtime session accepted")
	}
	for _, kind := range []string{"lease", "envelope"} {
		p = j15Prepare(t, ctx, a, d, "START", "")
		auth, e := j15Authorize(ctx, b, p)
		must(t, e)
		if kind == "lease" {
			parts := strings.Split(auth.Lease, ".")
			parts[2] = strings.Repeat("A", len(parts[2]))
			auth.Lease = strings.Join(parts, ".")
		} else {
			var env map[string]any
			must(t, json.Unmarshal(auth.KeyEnvelope, &env))
			env["runtimeSessionId"] = newID()
			auth.KeyEnvelope, e = json.Marshal(env)
			must(t, e)
		}
		devices := []map[string]any{{"adbSerial": c.ADBSerials[0], "inputs": c.DeviceInputs[c.FiniteReleaseID][c.ADBSerials[0]]}}
		status, raw, e := a.http.request(ctx, "POST", "/product-runs", map[string]any{"requestId": newID(), "runtimeSessionId": p.RuntimeSessionID, "authorization": auth, "devices": devices}, false)
		must(t, e)
		var problem struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		must(t, json.Unmarshal(raw, &problem))
		if status != 422 || problem.Error.Code != "AUTHORIZATION_INVALID" {
			t.Fatal("invalid signed authorization/envelope was not rejected safely")
		}
	}
	j15WrongTrust(t, ctx, b, a, c, d)
	path := filepath.Join(a.http.root, c.ProductID, d.FileName)
	raw, e := os.ReadFile(path)
	must(t, e)
	must(t, os.WriteFile(path, raw[:len(raw)/2], 0600))
	defer func() { must(t, os.WriteFile(path, raw, 0600)) }()
	status, _, e = a.http.request(ctx, "POST", "/product-packages/input-schema", map[string]string{"packageRef": c.ProductID + "/" + d.FileName, "launcherVersion": "0.3.0"}, false)
	must(t, e)
	if status != 422 {
		t.Fatal("tampered package accepted")
	}
	counts, e := j15DB(ctx, a)
	must(t, e)
	if counts["groups"] != 0 || j15JournalCount(t, a, c) > 0 {
		t.Fatal("negative admission dispatched or persisted a group")
	}
}

func j15WrongTrust(t *testing.T, ctx context.Context, b *j15HTTP, a *j15Agent, c j15Config, d j15Download) {
	t.Helper()
	root := filepath.Join(filepath.Dir(a.http.root), "wrong-trust")
	must(t, os.MkdirAll(root, 0700))
	public, private, e := ed25519.GenerateKey(rand.Reader)
	must(t, e)
	clear(private)
	der, e := x509.MarshalPKIXPublicKey(public)
	must(t, e)
	key := filepath.Join(root, "wrong-public.pem")
	must(t, os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600))
	raw, e := os.ReadFile(a.cmd.Args[2])
	must(t, e)
	var config map[string]any
	must(t, yaml.Unmarshal(raw, &config))
	production, ok := config["production"].(map[string]any)
	if !ok {
		t.Fatal("test configuration requires production trust")
	}
	keys, ok := production["verification_key_files"].(map[string]any)
	if !ok || len(keys) == 0 {
		t.Fatal("test configuration requires verification keys")
	}
	for kid := range keys {
		keys[kid] = key
	}
	raw, e = yaml.Marshal(config)
	must(t, e)
	path := filepath.Join(root, "runtime.yaml")
	must(t, os.WriteFile(path, raw, 0600))
	clear(raw)
	other, e := j15StartAgent(ctx, c.RuntimeBinary, path, root)
	must(t, e)
	defer func() { must(t, other.stop(context.WithoutCancel(ctx))) }()
	other.http.root = a.http.root
	p := j15Prepare(t, ctx, other, d, "START", "")
	auth, e := j15Authorize(ctx, b, p)
	must(t, e)
	status, raw, e := other.http.request(ctx, "POST", "/product-runs", map[string]any{"requestId": newID(), "runtimeSessionId": p.RuntimeSessionID, "authorization": auth, "devices": []map[string]any{{"adbSerial": c.ADBSerials[0], "inputs": c.DeviceInputs[c.FiniteReleaseID][c.ADBSerials[0]]}}}, false)
	must(t, e)
	if status != 422 || !bytes.Contains(raw, []byte(`"code":"AUTHORIZATION_INVALID"`)) {
		t.Fatal("untrusted signing key accepted or rejected through the wrong boundary")
	}
}
