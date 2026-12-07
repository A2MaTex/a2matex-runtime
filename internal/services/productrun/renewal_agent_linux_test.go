package productrun_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productsession"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"github.com/google/uuid"
)

// This is the actual managed agent, configured only with disposable trust/store
// and a controlled ADB process. No live Backend, user database or device is used.
func TestRenewalBuiltAgent(t *testing.T) {
	f := setup(t, false, false)
	root := t.TempDir()
	binary := filepath.Join(root, "agent")
	build := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildvcs=false", "-ldflags", "-X github.com/A2MaTex/a2matex-runtime/internal/buildinfo.Version=0.3.0", "-o", binary, "../../../cmd/agent")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	adb := filepath.Join(root, "adb")
	must(t, os.WriteFile(adb, []byte(`#!/bin/sh
case "$*" in
 version) echo 'Android Debug Bridge version 1.0.41';;
 'devices -l') printf 'List of devices attached\ndevice-a device product:test model:test device:test\ndevice-b device product:test model:test device:test\n';;
 *getprop*) echo 1;;
 *'input tap'*) printf '%s\n' "$*" >> "$J12_JOURNAL";;
 *) exit 1;;
esac
`), 0700))
	der, err := x509.MarshalPKIXPublicKey(f.signer.Public())
	must(t, err)
	must(t, os.WriteFile(filepath.Join(root, "backend-public.pem"), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600))
	configRaw, err := json.Marshal(map[string]any{"production": map[string]any{"authorization_enabled": true, "clock_skew": "0s", "verification_key_files": map[string]string{"test": "backend-public.pem"}}, "adb": map[string]any{"executable_path": adb}})
	must(t, err)
	config := filepath.Join(root, "runtime.json")
	must(t, os.WriteFile(config, configRaw, 0600))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	address := listener.Addr().String()
	must(t, listener.Close())
	startAgent := func() (string, string, *exec.Cmd, *os.File, <-chan error) {
		commands, owner, err := os.Pipe()
		must(t, err)
		ready, childReady, err := os.Pipe()
		must(t, err)
		command := exec.Command(binary, "--config", config, "--listen-address", address, "--owner-command-pipe", "3", "--owner-ready-pipe", "4")
		command.ExtraFiles = []*os.File{commands, childReady}
		// Isolate the child store from the caller's state directory.
		for _, e := range os.Environ() {
			if !strings.HasPrefix(e, "XDG_STATE_HOME=") {
				command.Env = append(command.Env, e)
			}
		}
		command.Env = append(command.Env, "XDG_STATE_HOME="+filepath.Join(root, "state"), "J12_JOURNAL="+filepath.Join(root, "dispatch.log"))
		logs, err := os.Create(filepath.Join(root, "agent.log"))
		must(t, err)
		command.Stderr = logs
		must(t, command.Start())
		must(t, commands.Close())
		must(t, childReady.Close())
		exited := make(chan error, 1)
		completed := make(chan struct{})
		go func() { err := command.Wait(); _ = logs.Close(); exited <- err; close(completed) }()
		t.Cleanup(func() {
			_ = owner.Close()
			_ = ready.Close()
			select {
			case <-completed:
			default:
				_ = command.Process.Kill()
				<-completed
			}
		})
		line := make(chan []byte, 1)
		go func() { raw, _ := bufio.NewReader(ready).ReadBytes('\n'); line <- raw }()
		var raw []byte
		select {
		case raw = <-line:
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			t.Fatal("agent readiness timeout")
		}
		var connection struct{ APIBaseURL, SessionToken string }
		if json.Unmarshal(raw, &connection) != nil || connection.SessionToken == "" {
			out, _ := os.ReadFile(filepath.Join(root, "agent.log"))
			t.Fatalf("bad readiness %s %s", raw, out)
		}
		_ = ready.Close()
		return connection.APIBaseURL, connection.SessionToken, command, owner, exited
	}
	base, token, agent, owner, exited := startAgent()
	client := &http.Client{Timeout: 5 * time.Second}
	unauth, err := http.NewRequestWithContext(t.Context(), "POST", base+"/product-runs/"+productID+"/authorization/renew", strings.NewReader("{}"))
	must(t, err)
	unauthResponse, err := client.Do(unauth)
	must(t, err)
	must(t, unauthResponse.Body.Close())
	if unauthResponse.StatusCode != http.StatusUnauthorized {
		t.Fatal("renew route bypassed local auth")
	}

	call := func(method, path string, body any, want int, out any) {
		t.Helper()
		raw, err := json.Marshal(body)
		must(t, err)
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(raw)
		}
		request, err := http.NewRequestWithContext(t.Context(), method, base+path, reader)
		must(t, err)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(constants.ProductPackageDirectoryHeader, url.PathEscape(f.packageRoot))
		response, err := client.Do(request)
		must(t, err)
		retryDeadline := time.Now().Add(2 * time.Second)
		for response.StatusCode == http.StatusServiceUnavailable && (method == "GET" || strings.HasSuffix(path, "/authorization/renew")) && time.Now().Before(retryDeadline) {
			_ = response.Body.Close()
			time.Sleep(time.Millisecond)
			retry := request.Clone(t.Context())
			if body != nil {
				retry.Body = io.NopCloser(bytes.NewReader(raw))
			}
			response, err = client.Do(retry)
			must(t, err)
		}
		defer response.Body.Close()
		raw, err = io.ReadAll(response.Body)
		must(t, err)
		if response.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, raw)
		}
		if out != nil {
			must(t, json.Unmarshal(raw, out))
		}
	}
	// A long Delay cannot fit the initial grant. Renewal releases the budget hold,
	// and a user Pause remains authoritative even after that old expiry has passed.
	f.workflowChange = func(doc map[string]any) {
		nodes := doc["nodes"].([]any)
		doc["minimumRuntimeVersion"] = "0.3.0"
		nodes[0].(map[string]any)["messages"] = map[string]any{"success": "Product started"}
		doc["requiredCapabilities"] = []string{"android.device.control"}
		tap := map[string]any{"id": "tap", "type": "android.tap", "runtimeHandler": "android.tap", "timeoutMs": 1000, "errorPolicy": "STOP", "retryPolicy": map[string]any{"maxAttempts": 1, "delayMs": 0}, "config": map[string]any{"targetMode": "ABSOLUTE_PIXELS"}, "inputs": map[string]any{"x": map[string]any{"source": "LITERAL", "value": 10}, "y": map[string]any{"source": "LITERAL", "value": 20}}}
		doc["nodes"] = append(nodes[:2], tap, nodes[2])
		edges := doc["edges"].([]any)
		edges[1].(map[string]any)["targetNodeId"] = "tap"
		doc["edges"] = append(edges, map[string]any{"id": "e3", "sourceNodeId": "tap", "sourcePort": "success", "targetNodeId": "end"})
	}
	f.install(t, true)
	var prepared productsession.Prepared
	call("POST", "/product-sessions", map[string]any{"requestId": uuid.NewString(), "purpose": "START", "package": map[string]string{"packageRef": f.ref, "packageHash": f.hash, "launcherVersion": "0.3.0"}}, 201, &prepared)
	request := f.authorize(t, prepared, 8*time.Second, 2)
	devices := make([]map[string]any, len(request.Devices))
	for i, d := range request.Devices {
		devices[i] = map[string]any{"adbSerial": d.ADBSerial, "inputs": d.Inputs}
	}
	body := map[string]any{"requestId": request.RequestID, "runtimeSessionId": request.RuntimeSessionID, "authorization": request.Authorization, "devices": devices}
	var started productrun.Snapshot
	call("POST", "/product-runs", body, 201, &started)
	id := started.RunGroup.ID
	if started.Authorization.State != "ACTIVE" || started.RunGroup.Summary.Queued != 2 {
		t.Fatal("Product 201 not admission snapshot", started)
	}
	streamCtx, stopStream := context.WithCancel(t.Context())
	defer stopStream()
	streamRequest, err := http.NewRequestWithContext(streamCtx, "GET", base+"/product-events", nil)
	must(t, err)
	streamRequest.Header.Set("Authorization", "Bearer "+token)
	streamRequest.Header.Set("Accept", "text/event-stream")
	streamRequest.Header.Set("Last-Event-ID", started.Cursor)
	streamResponse, err := (&http.Client{}).Do(streamRequest)
	must(t, err)
	if streamResponse.StatusCode != 200 {
		t.Fatal("Product stream unavailable", streamResponse.StatusCode)
	}
	streamDone := make(chan []execution.Event, 1)
	go func() {
		defer streamResponse.Body.Close()
		scanner := bufio.NewScanner(streamResponse.Body)
		frames := make([]execution.Event, 0, 32)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event execution.Event
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) != nil {
				break
			}
			if len(frames) >= 128 {
				break
			}
			frames = append(frames, event)
			if event.Type == constants.EventAuthorizationStateChanged && strings.Contains(string(event.Payload), `"state":"ENDED"`) {
				break
			}
		}
		streamDone <- frames
	}()
	poll := func(status string) productrun.Snapshot {
		deadline := time.Now().Add(5 * time.Second)
		for {
			var snapshot productrun.Snapshot
			call("GET", "/product-runs/"+id, nil, 200, &snapshot)
			if snapshot.RunGroup.Status == status {
				return snapshot
			}
			if time.Now().After(deadline) {
				t.Fatalf("wait %s: %+v", status, snapshot)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	poll(constants.ExecutionPaused)
	call("POST", "/product-runs/"+id+"/actions", map[string]string{"action": "PAUSE"}, 202, nil)
	renew := f.renewal(t, request.Authorization.Lease, prepared.RuntimeSessionID, 2)
	var view productrun.AuthorizationView
	call("POST", "/product-runs/"+id+"/authorization/renew", renew, 200, &view)
	if view.Sequence != 2 {
		t.Fatal(view)
	}
	oldExpiry, err := time.Parse(constants.ExecutionTimestampLayout, started.Authorization.ExpiresAt)
	must(t, err)
	timer := time.NewTimer(time.Until(oldExpiry.Add(20 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	snapshot := poll(constants.ExecutionPaused)
	if snapshot.Authorization.Sequence != 2 || snapshot.Authorization.State == "EXPIRED" {
		t.Fatal("old deadline won", snapshot)
	}
	call("POST", "/product-runs/"+id+"/authorization/renew", renew, 200, nil)
	call("POST", "/product-runs/"+id+"/actions", map[string]string{"action": "RESUME"}, 202, nil)
	poll(constants.ExecutionSucceeded)
	var frames []execution.Event
	select {
	case frames = <-streamDone:
	case <-time.After(5 * time.Second):
		stopStream()
		t.Fatal("Product SSE did not deliver ENDED")
	}
	messages, required, ended := 0, 0, 0
	for _, event := range frames {
		if event.NodeID != "" || event.NodeAttemptID != "" || strings.Contains(string(event.Payload), "nextNodeId") {
			t.Fatal("private stream data", event)
		}
		if event.Type == constants.EventPublisherMessage {
			messages++
		}
		if event.Type == constants.EventAuthorizationRenewalRequired {
			required++
		}
		if event.Type == constants.EventAuthorizationStateChanged && strings.Contains(string(event.Payload), `"state":"ENDED"`) {
			ended++
		}
	}
	if messages != 2 || required != 1 || ended != 1 {
		t.Fatal("missing startup/renewal/terminal frames", messages, required, ended, frames)
	}
	call("GET", "/product-runs/"+id+"/authorization", nil, 200, &view)
	if view.State != "ENDED" || view.Sequence != 2 {
		t.Fatal(view)
	}
	devCtx, stopDev := context.WithTimeout(t.Context(), 100*time.Millisecond)
	devRequest, err := http.NewRequestWithContext(devCtx, "GET", base+"/events", nil)
	must(t, err)
	devRequest.Header.Set("Authorization", "Bearer "+token)
	devRequest.Header.Set("Accept", "text/event-stream")
	devRequest.Header.Set("Last-Event-ID", started.Cursor)
	devResponse, err := (&http.Client{}).Do(devRequest)
	must(t, err)
	devBytes, _ := io.ReadAll(devResponse.Body)
	_ = devResponse.Body.Close()
	stopDev()
	if strings.Contains(string(devBytes), "data:") {
		t.Fatal("Product data leaked to Development stream", string(devBytes))
	}
	journal, err := os.ReadFile(filepath.Join(root, "dispatch.log"))
	must(t, err)
	if strings.Count(string(journal), "input tap") != 2 || !strings.Contains(string(journal), "device-a") || !strings.Contains(string(journal), "device-b") {
		t.Fatal("dispatch journal", string(journal))
	}
	// Create a second paused, renewed group and crash the managed process.
	// Startup must retain its safe receipt and interrupt unfinished work.
	call("POST", "/product-sessions", map[string]any{"requestId": uuid.NewString(), "purpose": "START", "package": map[string]string{"packageRef": f.ref, "packageHash": f.hash, "launcherVersion": "0.3.0"}}, 201, &prepared)
	request = f.authorize(t, prepared, 8*time.Second, 2)
	call("POST", "/product-runs", map[string]any{"requestId": request.RequestID, "runtimeSessionId": request.RuntimeSessionID, "authorization": request.Authorization, "devices": devices}, 201, &started)
	id = started.RunGroup.ID
	poll(constants.ExecutionPaused)
	call("POST", "/product-runs/"+id+"/actions", map[string]string{"action": "PAUSE"}, 202, nil)
	renew = f.renewal(t, request.Authorization.Lease, prepared.RuntimeSessionID, 2)
	call("POST", "/product-runs/"+id+"/authorization/renew", renew, 200, nil)
	must(t, agent.Process.Kill())
	select {
	case err = <-exited:
		if err == nil {
			t.Fatal("forced exit succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("crashed agent did not exit")
	}
	_ = owner.Close()
	// Reopen the same store/token generation boundary after a forced exit.
	base, token, _, owner, exited = startAgent()
	call("POST", "/product-runs/"+id+"/authorization/renew", renew, 200, &view)
	if view.State != "ENDED" {
		t.Fatal(view)
	}
	poll(constants.ExecutionInterrupted)
	afterCrash, err := os.ReadFile(filepath.Join(root, "dispatch.log"))
	must(t, err)
	if !bytes.Equal(afterCrash, journal) {
		t.Fatal("restart redispatched a protected action")
	}
	_, err = owner.WriteString("shutdown\n")
	must(t, err)
	select {
	case err = <-exited:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("agent shutdown did not join")
	}
	database := filepath.Join(root, "state", "a2matex", "runtime", "execution.sqlite3")
	db, err := sql.Open("sqlite", "file:"+database+"?mode=ro")
	must(t, err)
	defer db.Close()
	var receipts, waitAttempts int
	must(t, db.QueryRowContext(context.Background(), `SELECT count(*) FROM product_authorization_mutations`).Scan(&receipts))
	must(t, db.QueryRowContext(context.Background(), `SELECT count(*) FROM node_attempts WHERE node_id='wait' AND status='SUCCEEDED'`).Scan(&waitAttempts))
	if receipts != 2 || waitAttempts != 2 {
		t.Fatal(fmt.Sprintf("receipts=%d wait attempts=%d", receipts, waitAttempts))
	}
}
