package productrun_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	"sync"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/buildinfo"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

func newID() string { return uuid.NewString() }
func j15Build(ctx context.Context, out, source string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildvcs=false", "-ldflags", "-X github.com/A2MaTex/a2matex-runtime/internal/buildinfo.Version="+buildinfo.Current().Version, "-o", out, source)
	if cmd.Run() != nil {
		return errors.New("build acceptance executable failed")
	}
	return nil
}
func j15Executable(path string) string {
	if runtime.GOOS == "windows" {
		return path + ".exe"
	}
	return path
}
func j15YAML(original, destination, adb string) error {
	raw, e := os.ReadFile(original)
	if e != nil {
		return errors.New("read selected Runtime YAML")
	}
	defer clear(raw)
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil || doc == nil {
		return errors.New("invalid selected Runtime YAML")
	}
	if p, ok := doc["production"].(map[string]any); ok {
		if keys, ok := p["verification_key_files"].(map[string]any); ok {
			for k, v := range keys {
				s, ok := v.(string)
				if !ok {
					return errors.New("invalid public key path")
				}
				if !filepath.IsAbs(s) {
					keys[k] = filepath.Join(filepath.Dir(original), s)
				}
			}
		}
	}
	ad, ok := doc["adb"].(map[string]any)
	if !ok {
		ad = map[string]any{}
		doc["adb"] = ad
	}
	if adb != "" {
		ad["executable_path"] = adb
		ad["allow_path_fallback"] = false
	} else if p, ok := ad["executable_path"].(string); ok && p != "" && !filepath.IsAbs(p) {
		ad["executable_path"] = filepath.Join(filepath.Dir(original), p)
	}
	raw, e = yaml.Marshal(doc)
	if e != nil {
		return errors.New("encode isolated Runtime YAML")
	}
	defer clear(raw)
	return os.WriteFile(destination, raw, 0600)
}

type j15Log struct {
	mu   sync.Mutex
	data []byte
}

func (l *j15Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	remaining := 64*1024 - len(l.data)
	if remaining > 0 {
		l.data = append(l.data, p[:min(n, remaining)]...)
	}
	return n, nil
}
func (l *j15Log) contains(secret string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return secret != "" && bytes.Contains(l.data, []byte(secret))
}

type j15Agent struct {
	http     *j15HTTP
	cmd      *exec.Cmd
	owner    io.WriteCloser
	ready    io.ReadCloser
	done     chan struct{}
	waitErr  error
	stopped  bool
	stateDir string
	logs     j15Log
}

func j15StartAgent(ctx context.Context, binary, config, root string) (*j15Agent, error) {
	a := &j15Agent{done: make(chan struct{})}
	if os.MkdirAll(root, 0700) != nil {
		return nil, errors.New("create agent test root")
	}
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		return nil, errors.New("reserve loopback listener")
	}
	address := listener.Addr().String()
	_ = listener.Close()
	a.cmd = exec.CommandContext(ctx, binary, "--config", config, "--owner-stdio", "--listen-address", address)
	// Only OS/test state is isolated; application settings remain in selected YAML.
	state := filepath.Join(root, "state")
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if !strings.EqualFold(key, "XDG_STATE_HOME") && !strings.EqualFold(key, "LOCALAPPDATA") {
			a.cmd.Env = append(a.cmd.Env, v)
		}
	}
	a.cmd.Env = append(a.cmd.Env, "XDG_STATE_HOME="+state, "LOCALAPPDATA="+state)
	a.stateDir = filepath.Join(state, "a2matex", "runtime")
	if runtime.GOOS == "windows" {
		a.stateDir = filepath.Join(state, "A2MaTeX", "Runtime")
	}
	a.owner, e = a.cmd.StdinPipe()
	if e != nil {
		return nil, errors.New("create owner pipe")
	}
	a.ready, e = a.cmd.StdoutPipe()
	if e != nil {
		_ = a.owner.Close()
		return nil, errors.New("create readiness pipe")
	}
	a.cmd.Stderr = &a.logs
	if a.cmd.Start() != nil {
		_ = a.owner.Close()
		_ = a.ready.Close()
		return nil, errors.New("start owned Runtime")
	}
	go func() { a.waitErr = a.cmd.Wait(); close(a.done) }()
	frame := make(chan []byte, 1)
	go func() {
		scanner := bufio.NewScanner(a.ready)
		scanner.Buffer(make([]byte, 1024), 4096)
		if scanner.Scan() {
			frame <- append([]byte(nil), scanner.Bytes()...)
		} else {
			frame <- nil
		}
	}()
	select {
	case raw := <-frame:
		var record struct {
			APIBaseURL   string `json:"apiBaseUrl"`
			SessionToken string `json:"sessionToken"`
		}
		if json.Unmarshal(raw, &record) != nil || record.APIBaseURL != "http://"+address+"/api/v1" || len(record.SessionToken) != 43 {
			_ = a.stop(context.WithoutCancel(ctx))
			return nil, errors.New("invalid private readiness frame")
		}
		clear(raw)
		a.http = j15NewHTTP(record.APIBaseURL, record.SessionToken, "")
		a.http.local = true
		var info struct {
			Version string `json:"runtimeVersion"`
		}
		if e := a.http.call(ctx, "GET", "/runtime-info", nil, &info, 200); e != nil || info.Version != buildinfo.Current().Version {
			_ = a.stop(context.WithoutCancel(ctx))
			return nil, errors.New("J15 requires a ready Runtime matching the current build")
		}
	case <-time.After(j15HeaderTimeout):
		_ = a.stop(context.WithoutCancel(ctx))
		return nil, errors.New("Runtime readiness timeout")
	case <-ctx.Done():
		_ = a.stop(context.WithoutCancel(ctx))
		return nil, errors.New("Runtime startup cancelled")
	}
	return a, nil
}
func (a *j15Agent) stop(ctx context.Context) error {
	if a.stopped {
		return nil
	}
	a.stopped = true
	if a.http != nil {
		a.http.close()
	}
	_, _ = io.WriteString(a.owner, "shutdown\n")
	_ = a.owner.Close()
	stop, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case <-a.done:
		_ = a.ready.Close()
		if a.waitErr != nil {
			return errors.New("owned Runtime exited unsuccessfully")
		}
		return nil
	case <-stop.Done():
		_ = a.cmd.Process.Kill()
		<-a.done
		_ = a.ready.Close()
		return errors.New("graceful shutdown deadline exceeded, child killed")
	}
}
func (a *j15Agent) crash() error {
	if e := a.cmd.Process.Kill(); e != nil {
		return errors.New("kill test child")
	}
	<-a.done
	a.stopped = true
	_ = a.owner.Close()
	_ = a.ready.Close()
	a.http.close()
	return nil
}

// The view keeps only bounded public events in RAM, never writes event payloads.
type j15Events struct {
	mu     sync.Mutex
	cursor string
	counts map[string]int
	recent []execution.Event
	err    error
	cancel context.CancelFunc
	done   chan struct{}
}

func j15Observe(ctx context.Context, c *j15HTTP, cursor string) (*j15Events, error) {
	if cursor == "" || cursor == "0" {
		return nil, errors.New("admission cursor required")
	}
	status, _, e := c.request(ctx, "GET", "/runtime-info", nil, false)
	if e != nil || status != 200 {
		return nil, errors.New("stream readiness failed")
	}
	work, cancel := context.WithCancel(ctx)
	req, e := http.NewRequestWithContext(work, "GET", c.base+"/product-events", nil)
	if e != nil {
		cancel()
		return nil, errors.New("create stream request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Last-Event-ID", cursor)
	transport := j15Transport()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		cancel()
		transport.CloseIdleConnections()
		return nil, errors.New("open Product SSE")
	}
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		cancel()
		_ = resp.Body.Close()
		transport.CloseIdleConnections()
		return nil, errors.New("Product SSE response invalid")
	}
	log := &j15Events{cursor: cursor, counts: map[string]int{}, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(log.done)
		defer resp.Body.Close()
		defer transport.CloseIdleConnections()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 4096), j15ReportMaxBytes)
		var id, kind, data string
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, ":") {
				continue
			}
			if line != "" {
				key, value, _ := strings.Cut(line, ":")
				value = strings.TrimPrefix(value, " ")
				switch key {
				case "id":
					id = value
				case "event":
					kind = value
				case "data":
					if len(data)+len(value)+1 > j15ReportMaxBytes {
						log.mu.Lock()
						log.err = errors.New("Product SSE frame exceeded bound")
						log.mu.Unlock()
						return
					}
					if data != "" {
						data += "\n"
					}
					data += value
				}
				continue
			}
			if data == "" {
				continue
			}
			var event execution.Event
			err := json.Unmarshal([]byte(data), &event)
			if err == nil {
				err = j15SafeEvent(id, kind, []byte(data))
			}
			log.mu.Lock()
			if err != nil {
				log.err = errors.New("invalid/private Product SSE frame")
				log.mu.Unlock()
				return
			}
			if !j15CursorAfter(id, log.cursor) {
				log.err = errors.New("Product SSE cursor is not increasing")
				log.mu.Unlock()
				return
			}
			log.cursor = id
			log.counts[kind]++
			if len(log.recent) == j15EventLimit {
				copy(log.recent, log.recent[1:])
				log.recent = log.recent[:j15EventLimit-1]
			}
			log.recent = append(log.recent, event)
			log.mu.Unlock()
			id, kind, data = "", "", ""
		}
		if work.Err() == nil {
			log.mu.Lock()
			log.err = errors.New("Product SSE disconnected unexpectedly")
			log.mu.Unlock()
		}
	}()
	return log, nil
}
func j15CursorAfter(a, b string) bool {
	for _, v := range []string{a, b} {
		if _, err := execution.ParseEventCursor(v); err != nil || strings.HasPrefix(v, "0") {
			return false
		}
	}
	return len(a) > len(b) || (len(a) == len(b) && a > b)
}
func j15SafeEvent(id, kind string, raw []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return errors.New("invalid event")
	}
	for k := range fields {
		switch k {
		case "cursor", "type", "occurredAt", "runGroupId", "deviceExecutionId", "payload":
		default:
			return errors.New("private event field")
		}
	}
	var cursor, typ string
	_ = json.Unmarshal(fields["cursor"], &cursor)
	_ = json.Unmarshal(fields["type"], &typ)
	if cursor != id || typ != kind {
		return errors.New("event framing mismatch")
	}
	allowed := map[string][]string{
		constants.EventRunGroupStateChanged: {"status"}, constants.EventDeviceStateChanged: {"status", "error"}, constants.EventPublisherMessage: {"outcome", "message"}, constants.EventAuthorizationRenewalRequired: {"authorization", "reason"}, constants.EventAuthorizationStateChanged: {"executionId", "state", "runtimeSessionId", "leaseFamilyId", "sequence", "refreshAfter", "expiresAt"},
	}
	keys, ok := allowed[kind]
	if !ok {
		return errors.New("technical event in Product SSE")
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(fields["payload"], &payload) != nil {
		return errors.New("invalid event payload")
	}
	for k := range payload {
		found := false
		for _, v := range keys {
			found = found || k == v
		}
		if !found {
			return errors.New("private event payload")
		}
	}
	if kind == constants.EventAuthorizationRenewalRequired {
		var authorization map[string]json.RawMessage
		if json.Unmarshal(payload["authorization"], &authorization) != nil {
			return errors.New("invalid public authorization")
		}
		for k := range authorization {
			ok := false
			for _, name := range allowed[constants.EventAuthorizationStateChanged] {
				ok = ok || name == k
			}
			if !ok {
				return errors.New("private authorization event field")
			}
		}
	}
	return nil
}
func (l *j15Events) stop() (string, map[string]int, error) {
	l.cancel()
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cursor, l.counts, l.err
}
func (l *j15Events) count(kind string) int { l.mu.Lock(); defer l.mu.Unlock(); return l.counts[kind] }

func j15Wait(ctx context.Context, a *j15Agent, id string, predicate func(productrun.Snapshot) bool) (productrun.Snapshot, error) {
	ticker := time.NewTicker(j15PollInterval)
	defer ticker.Stop()
	for {
		var s productrun.Snapshot
		e := a.http.call(ctx, "GET", "/product-runs/"+id, nil, &s, 200)
		if e != nil {
			var status *j15StatusError
			if !errors.As(e, &status) || status.status != 503 {
				return s, e
			}
		}
		if e == nil && predicate(s) {
			return s, nil
		}
		if s.RunGroup.Status == constants.ExecutionFailed || s.RunGroup.Status == constants.ExecutionInterrupted {
			return s, errors.New("Product run failed/interrupted while waiting")
		}
		select {
		case <-ctx.Done():
			return s, errors.New("scenario deadline while waiting for Product state")
		case <-ticker.C:
		}
	}
}
func j15Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(max(d, 0))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errors.New("scenario wait cancelled")
	case <-timer.C:
		return nil
	}
}
func j15DB(ctx context.Context, a *j15Agent) (map[string]int64, error) {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(a.stateDir, "execution.sqlite3"))}
	q := u.Query()
	q.Set("mode", "ro")
	u.RawQuery = q.Encode()
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, errors.New("open read-only evidence store")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var groups, attempts, events, receipts int64
	e = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM run_groups),(SELECT count(*) FROM node_attempts),(SELECT count(*) FROM execution_events),(SELECT count(*) FROM product_authorization_mutations)`).Scan(&groups, &attempts, &events, &receipts)
	if e != nil {
		return nil, errors.New("read committed SQLite counts")
	}
	return map[string]int64{"groups": groups, "attempts": attempts, "events": events, "receipts": receipts}, nil
}

// Scan only the owned, stopped disposable store. A rolling tail catches strings
// spanning read blocks without loading a growing database or WAL into memory.
func j15PrivateStore(ctx context.Context, a *j15Agent, secrets ...string) error {
	if !a.stopped {
		return errors.New("privacy inspection requires stopped child")
	}
	maxSecret := 0
	for _, secret := range secrets {
		maxSecret = max(maxSecret, len(secret))
		if a.logs.contains(secret) {
			return errors.New("private material in Runtime stderr")
		}
	}
	for _, name := range []string{"execution.sqlite3", "execution.sqlite3-wal"} {
		f, err := os.Open(filepath.Join(a.stateDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.New("open privacy evidence store")
		}
		buf := make([]byte, 64*1024+maxSecret)
		tail := 0
		for {
			if ctx.Err() != nil {
				_ = f.Close()
				return errors.New("privacy inspection cancelled")
			}
			n, e := f.Read(buf[tail:])
			window := buf[:tail+n]
			for index, secret := range secrets {
				if secret != "" && bytes.Contains(window, []byte(secret)) {
					_ = f.Close()
					return fmt.Errorf("private material in Runtime SQLite history (canary %d)", index)
				}
			}
			if e == io.EOF {
				break
			}
			if e != nil {
				_ = f.Close()
				return errors.New("read privacy evidence store")
			}
			tail = min(maxSecret, len(window))
			copy(buf, window[len(window)-tail:])
		}
		if f.Close() != nil {
			return errors.New("close privacy evidence store")
		}
	}
	return nil
}
