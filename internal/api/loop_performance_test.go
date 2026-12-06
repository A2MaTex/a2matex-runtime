package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

const (
	t11ShortWarmup    = 30 * time.Second
	t11WindowDuration = time.Minute
	t11SoakWarmup     = 15 * time.Minute
	t11MinSoak        = 8 * time.Hour
	t11MaxSoak        = 12 * time.Hour
	t11ControlSamples = 10 // Ten Pause/Resume pairs give 20 genuine action acceptances.
)

type t11Config struct {
	mode, output, adbPath, serial string
	profile                       string
	duration                      time.Duration
	x, y                          int
}

func t11Configuration(get func(string) string) (t11Config, error) {
	c := t11Config{mode: get("A2MATEX_T11_MODE"), output: get("A2MATEX_T11_OUTPUT_DIR"), duration: t11MinSoak}
	c.profile = get("A2MATEX_T11_PROFILE")
	if c.profile == "" {
		c.profile = "core"
	}
	if c.profile != "core" && c.profile != "integrated" {
		return c, errors.New("unknown A2MATEX_T11_PROFILE")
	}
	if c.profile == "integrated" && c.mode != "short" && c.mode != "soak" {
		return c, errors.New("integrated profile requires explicit short or soak mode")
	}
	switch c.mode {
	case "", "short", "soak", "android":
	default:
		return c, errors.New("unknown A2MATEX_T11_MODE")
	}
	if raw := get("A2MATEX_T11_DURATION"); raw != "" {
		d, err := time.ParseDuration(raw)
		if c.mode != "soak" || err != nil || d < t11MinSoak || d > t11MaxSoak {
			return c, errors.New("T11 duration requires soak mode and 8h through 12h")
		}
		c.duration = d
	}
	if c.mode == "android" {
		c.adbPath, c.serial = get("A2MATEX_T11_ADB_EXECUTABLE"), get("A2MATEX_T11_ADB_SERIAL")
		if get("A2MATEX_T11_ALLOW_DEVICE_COMMANDS") != "1" || !filepath.IsAbs(c.adbPath) || c.serial == "" {
			return c, errors.New("Android requires explicit device-command opt-in, absolute ADB executable and exact serial")
		}
		for key, dest := range map[string]*int{"A2MATEX_T11_TAP_X": &c.x, "A2MATEX_T11_TAP_Y": &c.y} {
			n, err := strconv.Atoi(get(key))
			if err != nil || n < 0 || n > constants.MaxAndroidPixelCoordinate {
				return c, fmt.Errorf("%s must be an integer from 0 to %d", key, constants.MaxAndroidPixelCoordinate)
			}
			*dest = n
		}
		info, err := os.Stat(c.adbPath)
		if err != nil || !info.Mode().IsRegular() {
			return c, errors.New("explicit ADB executable is not a regular file")
		}
	}
	return c, nil
}

func t11Run(t *testing.T, mode string, fn func(*testing.T, t11Config, *t11Recorder)) {
	t.Helper()
	c, err := t11Configuration(os.Getenv)
	t11Require(t, err)
	if c.mode != mode {
		t.Skip("opt-in T11 " + mode + " measurement; ordinary tests do not run it")
	}
	r, err := newT11Recorder(mode, c.output)
	t11Require(t, err)
	r.report.Profile = c.profile
	if mode == "android" {
		r.report.Classification = "real explicitly selected Android endpoint; HTTP clients/sampler share test process"
	}
	t.Log("T11 result directory:", r.dir)
	defer func() {
		if t.Failed() {
			r.report.Checks = append(r.report.Checks, t11Check{"measurement execution", "Fail", "See test failure; partial samples preserved."})
		}
		for _, check := range r.report.Checks {
			if check.Status == "Fail" {
				t.Errorf("%s: %s", check.Name, check.Detail)
			}
		}
		if err := r.close(); err != nil {
			t.Error("persist T11 evidence", err)
		}
	}()
	r.report.Checks = append(r.report.Checks,
		t11Check{"Native Windows", "Pending", "Cross-build is separate from native execution."},
		t11Check{"Studio GUI", "Pending", "Use the T10 authoring/control walkthrough."},
		t11Check{"Independent real devices", "Pending", "Controlled adapter count does not establish real-device capacity."})
	if mode != "android" {
		r.report.Checks = append(r.report.Checks, t11Check{"W1 Android", "Pending", "Run explicit Android mode on a harmless target."})
	}
	if mode != "soak" {
		r.report.Checks = append(r.report.Checks, t11Check{"8–12-hour acceptance", "Pending", "Invoke soak mode separately."})
	}
	fn(t, c, r)
}

func TestLoopPerformanceShort(t *testing.T) {
	t11Run(t, "short", func(t *testing.T, c t11Config, r *t11Recorder) {
		if c.profile == "integrated" {
			for _, messages := range []bool{false, true} {
				for _, consumers := range []int{0, 1, 2} {
					name := fmt.Sprintf("integrated_messages_%t_sse_%d", messages, consumers)
					t.Run(name, func(t *testing.T) {
						f := newT11Fixture(t, 5, "android.tap", t11Period, nil, nil, t23Workload(t, true, messages))
						defer f.close(t)
						f.observers(f.ctx, consumers, false)
						t11Observe(t, f, r, name+"_warmup", t11ShortWarmup, false)
						w := t11Observe(t, f, r, name, t11WindowDuration, true)
						r.check(name+" messages", (w.PublisherMessages > 0) == messages, fmt.Sprintf("%d committed publisher events", w.PublisherMessages))
						r.check(name+" capture work", w.Queries > 0, fmt.Sprintf("%d queries", w.Queries))
						if consumers > 0 {
							r.check(name+" delivery", (w.DeliveredPublisherFrames > 0) == messages, fmt.Sprintf("%d frames across %d consumers", w.DeliveredPublisherFrames, consumers))
						}
						if consumers == 1 {
							t11Controls(t, f, r, 1)
						}
						t11Require(t, f.action(t.Context(), "CANCEL", constants.ExecutionCancelled))
						r.check(name+" Cancel", t11LatencyP95(f.metrics.summary(false), "settle_cancel") <= 2000, "Healthy-loop terminal settlement <=2s")
					})
				}
			}
			return
		}
		for _, consumers := range []int{0, 1, 2} {
			t.Run(fmt.Sprintf("W2_sse_%d", consumers), func(t *testing.T) {
				f := newT11Fixture(t, 5, "android.tap", t11Period, nil, nil)
				defer f.close(t)
				f.observers(f.ctx, consumers, false)
				name := fmt.Sprintf("W2_sse_%d", consumers)
				r.report.Notes = append(r.report.Notes, name+" graph SHA256 "+f.graphHash)
				t11Observe(t, f, r, name+"_warmup", t11ShortWarmup, false)
				windows := 1
				if consumers == 1 {
					windows = 3
				}
				for range windows {
					t11Observe(t, f, r, name, t11WindowDuration, true)
				}
				if consumers == 1 {
					t11Controls(t, f, r, t11ControlSamples)
					var floor int64
					t11Require(t, f.store.DB().QueryRowContext(t.Context(), "SELECT replay_floor FROM event_stream_state WHERE id=1").Scan(&floor))
					if floor > 0 {
						t11Require(t, f.replayCheck(t.Context()))
						r.check("W6 expiry and reconnect", true, "Expired cursor rejected; fresh snapshot cursor opened a new stream")
					}
				}
				t11Require(t, f.action(t.Context(), "CANCEL", constants.ExecutionCancelled))
				r.check(name+" Cancel", t11LatencyP95(f.metrics.summary(false), "settle_cancel") <= 2000, "Healthy-loop terminal settlement <=2s")
				r.report.Notes = append(r.report.Notes, fmt.Sprintf("%s emitted log bytes: %d; missed paced slots: %d", name, f.logs.bytes.Load(), f.device.missed.Load()))
			})
		}
		t.Run("W4_pure_switch", func(t *testing.T) {
			f := newT11Fixture(t, 2, "flow.switch", 0, nil, nil)
			defer f.close(t)
			t11Observe(t, f, r, "W4_pure_switch", 10*time.Second, false)
			t11Controls(t, f, r, 1)
			before := time.Now()
			f.close(t)
			r.check("W4 owner lifecycle stop", time.Since(before) <= t11ShutdownTimeout, "In-process intentional stop; managed-process proof reused from supervisor suite")
		})
		t.Run("W5_artifacts", func(t *testing.T) { t11ArtifactCapacity(t, r) })
		t.Run("W7_graph_limits", func(t *testing.T) { t11GraphLimits(t, r) })
	})
}

func TestLoopPerformanceAndroid(t *testing.T) {
	t11Run(t, "android", func(t *testing.T, c t11Config, r *t11Recorder) {
		f := newT11Fixture(t, 1, "android.tap", 0, &c, nil)
		defer f.close(t)
		f.observers(f.ctx, 1, false)
		r.report.Notes = append(r.report.Notes, "W1 graph SHA256 "+f.graphHash+"; coordinates/serial are not exported")
		t11Observe(t, f, r, "W1_warmup", t11ShortWarmup, false)
		for range 3 {
			t11Observe(t, f, r, "W1_android", t11WindowDuration, true)
		}
		t11Controls(t, f, r, t11ControlSamples)
		t11Require(t, f.action(t.Context(), "CANCEL", constants.ExecutionCancelled))
		r.check("W1 Cancel", t11LatencyP95(f.metrics.summary(false), "settle_cancel") <= 2000, "Healthy Android settlement <=2s")
	})
}

func TestLoopPerformanceSoak(t *testing.T) {
	t11Run(t, "soak", func(t *testing.T, c t11Config, r *t11Recorder) {
		// Deliberately not testing.T.Parallel: one run owns one fresh store and fixed consumers.
		var workload []t11Workload
		if c.profile == "integrated" {
			workload = append(workload, t23Workload(t, true, true))
		}
		f := newT11Fixture(t, 5, "android.tap", t11Period, nil, nil, workload...)
		defer f.close(t)
		f.observers(f.ctx, 1, false)
		r.report.Notes = append(r.report.Notes, "Soak graph SHA256 "+f.graphHash)
		t11Observe(t, f, r, "soak_warmup", t11SoakWarmup, false)
		s, err := f.sample(t.Context(), true)
		t11Require(t, err)
		if s.ReplayFloor == 0 || s.Events > constants.EventRetention+constants.AttemptRetentionBacklogGoal || s.EligibleAttempts > constants.AttemptRetentionBacklogGoal {
			t.Fatal("soak warm-up has not reached healthy pruning; do not start steady clock")
		}
		hours := make([]uint64, 0, int(c.duration/t11DetailInterval))
		steps := int(c.duration / t11DetailInterval)
		for i := 0; i < steps; i++ {
			w := t11Observe(t, f, r, "soak", t11DetailInterval, true)
			hours = append(hours, w.Storage.HeapBytes)
			if i == steps/2 {
				t11Controls(t, f, r, 1)
			}
		}
		first, last := slices.Clone(hours[:60]), slices.Clone(hours[len(hours)-60:])
		slices.Sort(first)
		slices.Sort(last)
		initial, final := first[len(first)/2], last[len(last)/2]
		r.check("soak live-heap median", final <= initial+max(16*1024*1024, initial/10), fmt.Sprintf("first steady hour=%dB; last=%dB", initial, final))
		t11Controls(t, f, r, 1)
		t11Require(t, f.action(t.Context(), "CANCEL", constants.ExecutionCancelled))
		r.check("end-of-soak Cancel", t11LatencyP95(f.metrics.summary(false), "settle_cancel") <= 2000, "Must remain responsive after sustained work")
	})
}

func t11Observe(t *testing.T, f *t11Fixture, r *t11Recorder, name string, duration time.Duration, targets bool) t11Window {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, duration+t11ShutdownTimeout)
	defer cancel()
	before, visits := f.metrics.counts()
	dispatches, queries, frames := f.device.dispatches.Load(), f.device.queries.Load(), f.publisherFrames.Load()
	f.metrics.mu.Lock()
	messages := f.metrics.messages
	f.metrics.mu.Unlock()
	f.metrics.summary(true)
	started := time.Now()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	timer := time.NewTimer(duration)
	defer timer.Stop()
	var count int
	var peakDBWAL int64
	for running := true; running; {
		select {
		case <-ctx.Done():
			t.Fatal("measurement window deadline", ctx.Err())
		case <-timer.C:
			running = false
		case <-ticker.C:
			if err := f.metrics.err(); err != nil {
				t.Fatal(err)
			}
			view, err := f.view(ctx)
			t11Require(t, err)
			if view.RunGroup.Status != constants.ExecutionRunning {
				t.Fatalf("measurement expected RUNNING, got %s", view.RunGroup.Status)
			}
			member := view.DeviceExecutions[count%len(view.DeviceExecutions)]
			t11Require(t, f.http(ctx, http.MethodGet, "/device-executions/"+member.ID+"/attempts?limit=10", nil, nil, http.StatusOK, "history"))
			count++
			if count%int(t11SampleInterval/time.Second) == 0 {
				s, err := f.sample(ctx, count%int(t11DetailInterval/time.Second) == 0)
				t11Require(t, err)
				peakDBWAL = max(peakDBWAL, s.DatabaseBytes+s.WALBytes)
				t11Require(t, r.sample(name, s))
				t11Require(t, r.flush())
			}
		}
	}
	elapsed := time.Since(started).Seconds()
	after, total := f.metrics.counts()
	latency := f.metrics.summary(false) // Excludes the diagnostic GC and sampler below.
	s, err := f.sample(ctx, true)
	t11Require(t, err)
	t11Require(t, r.sample(name, s))
	w := t11Window{Case: name, DurationSeconds: elapsed, PeakDBWALBytes: max(peakDBWAL, s.DatabaseBytes+s.WALBytes), SQLite: f.sqlite, VisitsPerSecond: float64(total-visits) / elapsed, Latency: latency, Storage: s}
	f.metrics.mu.Lock()
	w.PublisherMessages = f.metrics.messages - messages
	f.metrics.mu.Unlock()
	w.Profile, w.GraphSHA256, w.MessagesEnabled, w.Consumers = f.profile, f.graphHash, f.messages, f.consumers.Load()
	w.Dispatches, w.Queries, w.DeliveredPublisherFrames = f.device.dispatches.Load()-dispatches, f.device.queries.Load()-queries, f.publisherFrames.Load()-frames
	for _, member := range f.snapshot.DeviceExecutions {
		w.CyclesPerSecond = append(w.CyclesPerSecond, float64(after[member.ID]-before[member.ID])/elapsed)
	}
	r.report.Windows = append(r.report.Windows, w)
	if targets {
		for i, rate := range w.CyclesPerSecond {
			if f.device.period > 0 && f.profile == "core" {
				r.check(name+" worker rate", rate*elapsed >= math.Floor(elapsed/t11Period.Seconds())-1, fmt.Sprintf("worker %d %.4f cycles/s", i+1, rate))
			}
			if f.device.dispatcher != nil {
				r.check(name+" real Tap rate", rate >= 5, fmt.Sprintf("%.4f confirmed cycles/s", rate))
			}
		}
		for _, m := range latency {
			target := t11CheckpointTarget
			switch m.Operation {
			case "begin", "finish", "maintenance_events", "maintenance_attempts":
			case "http_history", "http_snapshot":
				target = t11APITarget
			default:
				continue
			}
			r.check(name+" "+m.Operation+" p95", m.P95MS <= target, fmt.Sprintf("%.3fms; samples=%d overwritten=%d", m.P95MS, m.Count, m.Overwritten))
		}
		// A short run may not fill the replay window. Only an exercised retention floor establishes plateau evidence.
		if s.ReplayFloor > 0 {
			if f.profile == "core" {
				r.check(name+" DB+WAL", w.PeakDBWALBytes <= t11StorageBudget, fmt.Sprintf("sampled peak %dB", w.PeakDBWALBytes))
			}
			r.check(name+" event backlog", s.Events <= constants.EventRetention+constants.AttemptRetentionBacklogGoal, fmt.Sprintf("%d retained events", s.Events))
			r.check(name+" eligible backlog", s.EligibleAttempts <= constants.AttemptRetentionBacklogGoal, fmt.Sprintf("%d eligible attempts", s.EligibleAttempts))
		}
	}
	t11Require(t, r.flush())
	t.Logf("%s %.1fs rates=%v visits/s=%.1f events=%d eligible=%d db+wal=%dB", name, elapsed, w.CyclesPerSecond, w.VisitsPerSecond, s.Events, s.EligibleAttempts, s.DatabaseBytes+s.WALBytes)
	return w
}

func t11LatencyP95(values []t11Latency, key string) float64 {
	for _, value := range values {
		if value.Operation == key {
			return value.P95MS
		}
	}
	return math.MaxFloat64
}

func t11Controls(t *testing.T, f *t11Fixture, r *t11Recorder, pairs int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	f.metrics.summary(true)
	for range pairs {
		t11Require(t, f.action(ctx, "PAUSE", constants.ExecutionPaused))
		_, before := f.metrics.counts()
		timer := time.NewTimer(15 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatal(ctx.Err())
		case <-timer.C:
		}
		_, after := f.metrics.counts()
		if before != after {
			t.Fatal("confirmed PAUSED loop committed another visit")
		}
		t11Require(t, f.action(ctx, "RESUME", constants.ExecutionRunning))
	}
	for _, m := range f.metrics.summary(false) {
		if m.Operation == "http_action" && pairs >= t11ControlSamples {
			r.check("action acceptance p95", m.Count >= 2*t11ControlSamples && m.P95MS <= t11APITarget, fmt.Sprintf("%.3fms; %d genuine actions", m.P95MS, m.Count))
		}
	}
	t11Require(t, r.flush())
}

func t11GraphLimits(t *testing.T, r *t11Recorder) {
	t.Helper()
	catalog, err := nodecontract.NewDefaultRegistry()
	t11Require(t, err)
	compiler := validationservice.New(catalog)
	raw := t11Graph("flow.switch", 500)
	var graph map[string]any
	t11Require(t, json.Unmarshal(raw, &graph))
	if len(graph["nodes"].([]any)) != 500 || len(graph["edges"].([]any)) != 1000 {
		t.Fatal("near-limit fixture has wrong size")
	}
	started := time.Now()
	for range 3 {
		result, err := compiler.Compile(raw, []byte("{\"type\":\"object\",\"properties\":{},\"required\":[],\"additionalProperties\":false}"))
		t11Require(t, err)
		if result.Validation.Status != "VALID" {
			t.Fatalf("near-limit valid graph: %+v", result.Validation)
		}
	}
	// Replacing two adjacent Switches with actions leaves an internal uncontrolled subcycle.
	nodes := graph["nodes"].([]any)
	for _, index := range []int{1, 2} {
		n := nodes[index].(map[string]any)
		n["type"] = "android.tap"
		n["config"] = map[string]any{"targetMode": "ABSOLUTE_PIXELS"}
		n["bindings"] = map[string]any{"x": map[string]any{"kind": "LITERAL", "value": 1}, "y": map[string]any{"kind": "LITERAL", "value": 1}}
	}
	edges := graph["edges"].([]any)
	filtered := make([]any, 0, len(edges))
	for _, value := range edges {
		e := value.(map[string]any)
		if e["sourceNodeId"] == t11Body || e["sourceNodeId"] == t11Switch {
			continue
		}
		filtered = append(filtered, e)
	}
	for _, pair := range [][2]string{{t11Body, t11Switch}, {t11Switch, t11Body}} {
		filtered = append(filtered, map[string]any{"id": fmt.Sprintf("invalid-edge-%s", pair[0]), "sourceNodeId": pair[0], "sourcePort": "success", "targetNodeId": pair[1]})
	}
	graph["edges"] = filtered
	invalid, err := json.Marshal(graph)
	t11Require(t, err)
	result, err := compiler.Compile(invalid, []byte("{\"type\":\"object\",\"properties\":{},\"required\":[],\"additionalProperties\":false}"))
	t11Require(t, err)
	cycle := false
	for _, issue := range result.Validation.Errors {
		if issue.Code == "GRAPH_CYCLE_DETECTED" {
			cycle = true
		}
	}
	r.check("W7 controlled/uncontrolled near-limit", result.Validation.Status == "INVALID" && cycle, fmt.Sprintf("500 nodes/1000 edges valid; invalid subcycle rejected; total duration %s (no invented SLA)", time.Since(started)))
}

func t11PNGs(t *testing.T, size int) [][]byte {
	t.Helper()
	result := make([][]byte, 2)
	for frame := range result {
		picture := image.NewNRGBA(image.Rect(0, 0, size, size))
		var seed uint32 = uint32(frame + 1)
		for i := 0; i < len(picture.Pix); i += 4 {
			seed = 1664525*seed + 1013904223
			picture.Pix[i], picture.Pix[i+1], picture.Pix[i+2], picture.Pix[i+3] = byte(seed>>24), byte(seed>>16), byte(seed>>8), 255
		}
		var buf bytes.Buffer
		t11Require(t, (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, picture))
		result[frame] = buf.Bytes()
	}
	return result
}

func t11ArtifactCapacity(t *testing.T, r *t11Recorder) {
	t.Helper()
	for _, size := range []int{16, 1024} {
		t.Run(fmt.Sprintf("PNG_%d", size), func(t *testing.T) {
			pngs := t11PNGs(t, size)
			f := newT11Fixture(t, 1, "android.screenshot", 0, nil, pngs)
			defer f.close(t)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			// Pin an actual published read across eviction, independent of socket buffering.
			var id string
			for id == "" {
				err := f.store.DB().QueryRowContext(ctx, "SELECT id FROM artifacts ORDER BY created_at,id LIMIT 1").Scan(&id)
				if err == nil {
					break
				}
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatal("read published artifact", err)
				}
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				time.Sleep(time.Millisecond)
			}
			artifact, handle, err := f.artifacts.Open(ctx, id)
			t11Require(t, err)
			defer handle.Close()
			t11Require(t, f.download(ctx, id, artifact.Digest))
			limit := constants.ArtifactCapacityFiles
			if size > 16 {
				limit = constants.ArtifactCapacityBytes / min(len(pngs[0]), len(pngs[1]))
			}
			target := uint64(limit + 2*constants.ArtifactEvictionBatch)
			for f.device.captures.Load() < target {
				if ctx.Err() != nil {
					t.Fatal("artifact capacity not exercised", ctx.Err())
				}
				if _, err := f.view(ctx); err != nil {
					t.Fatal(err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			t11Require(t, f.action(ctx, "PAUSE", constants.ExecutionPaused))
			s, err := f.sample(ctx, true)
			t11Require(t, err)
			t11Require(t, r.sample("W5", s))
			r.check(fmt.Sprintf("W5 PNG %d capacity", size), s.ArtifactBytes <= constants.ArtifactCapacityBytes && s.ArtifactFiles <= constants.ArtifactCapacityFiles && uint64(s.Artifacts) < f.device.captures.Load(), fmt.Sprintf("owned bytes=%d files=%d metadata=%d captures=%d", s.ArtifactBytes, s.ArtifactFiles, s.Artifacts, f.device.captures.Load()))
			one := make([]byte, 1)
			_, err = handle.Read(one)
			t11Require(t, err)
			t11Require(t, handle.Close())
			t11Require(t, f.action(ctx, "CANCEL", constants.ExecutionCancelled))
		})
	}
}

// Three focused acceptance groups verify the measuring tool without running a
// one-minute benchmark, a phone command, or an overnight workload in ordinary CI.
func TestLoopPerformanceAcceptance(t *testing.T) {
	t.Run("mode_and_report_bounds", func(t *testing.T) {
		for _, tc := range []struct {
			mode, duration string
			ok             bool
		}{{"", "", true}, {"short", "", true}, {"soak", "8h", true}, {"soak", "12h", true}, {"soak", "1m", false}, {"short", "8h", false}, {"unknown", "", false}, {"android", "", false}} {
			_, err := t11Configuration(func(key string) string {
				switch key {
				case "A2MATEX_T11_MODE":
					return tc.mode
				case "A2MATEX_T11_DURATION":
					return tc.duration
				}
				return ""
			})
			if (err == nil) != tc.ok {
				t.Fatalf("mode=%s duration=%s: %v", tc.mode, tc.duration, err)
			}
		}
		r, err := newT11Recorder("acceptance", t.TempDir())
		t11Require(t, err)
		r.check("partial", true, "inspectable evidence")
		t11Require(t, r.sample("acceptance", t11Storage{At: time.Now()}))
		t11Require(t, r.close())
		raw, err := os.ReadFile(filepath.Join(r.dir, "results.json"))
		t11Require(t, err)
		var result t11Report
		t11Require(t, json.Unmarshal(raw, &result))
		if len(result.Checks) != 1 || result.Checks[0].Status != "Pass" {
			t.Fatal(result)
		}
	})
	t.Run("bounded_metrics", func(t *testing.T) {
		m := newT11Metrics()
		for range t11Samples + 10 {
			m.record("checkpoint", time.Now())
		}
		s := m.summary(true)
		if len(s) != 1 || s[0].Count != t11Samples+10 || s[0].Overwritten != 10 || len(m.summary(false)) != 0 {
			t.Fatal(s)
		}
		m.fail(errors.New("first"))
		m.fail(errors.New("second"))
		if m.err().Error() != "first" {
			t.Fatal("measurement failure was overwritten")
		}
	})
	t.Run("real_HTTP_workers_cleanup_and_controls", func(t *testing.T) {
		f := newT11Fixture(t, 5, "android.tap", 10*time.Millisecond, nil, nil)
		defer f.close(t)
		f.observers(f.ctx, 2, false)
		slowCtx, stopSlow := context.WithTimeout(f.ctx, time.Second)
		defer stopSlow()
		f.observers(slowCtx, 1, true)
		r, err := newT11Recorder("acceptance", t.TempDir())
		t11Require(t, err)
		defer func() { t11Require(t, r.close()) }()
		w := t11Observe(t, f, r, "acceptance", 1100*time.Millisecond, false)
		for _, rate := range w.CyclesPerSecond {
			if rate <= 0 {
				t.Fatal("worker made no progress", w)
			}
		}
		t11Controls(t, f, r, 1)
		t11Require(t, f.action(t.Context(), "CANCEL", constants.ExecutionCancelled))
		_, before := f.metrics.counts()
		time.Sleep(15 * time.Millisecond)
		_, after := f.metrics.counts()
		if before != after {
			t.Fatal("dispatch/commit continued after settled Cancel")
		}
		t11Require(t, f.metrics.err())
	})
}
