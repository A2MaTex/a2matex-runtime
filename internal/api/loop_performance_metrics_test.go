package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/buildinfo"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/repositories"
)

const (
	t11Samples          = 4096
	t11ResponseLimit    = 2 * 1024 * 1024
	t11RequestTimeout   = 5 * time.Second
	t11ShutdownTimeout  = 10 * time.Second
	t11StorageBudget    = 64 * 1024 * 1024
	t11CheckpointTarget = 25.0
	t11APITarget        = 250.0
	t11SampleInterval   = 10 * time.Second
	t11DetailInterval   = time.Minute
	t11Period           = time.Second / 2
)

type t11Distribution struct {
	values [t11Samples]float64
	count  uint64
}

type t11Latency struct {
	Operation           string
	Count, Overwritten  uint64
	P50MS, P95MS, MaxMS float64
}

type t11Metrics struct {
	mu       sync.Mutex
	latency  map[string]*t11Distribution
	cycles   map[string]uint64
	visits   uint64
	messages uint64
	failure  error
	exclude  bool
	gcUntil  time.Time
}

func newT11Metrics() *t11Metrics {
	return &t11Metrics{latency: make(map[string]*t11Distribution), cycles: make(map[string]uint64)}
}

func (m *t11Metrics) record(operation string, started time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if operation != "diagnostic_forced_gc" && (m.exclude || started.Before(m.gcUntil)) {
		return
	}
	d := m.latency[operation]
	if d == nil {
		d = &t11Distribution{}
		m.latency[operation] = d
	}
	d.values[d.count%t11Samples] = float64(time.Since(started)) / float64(time.Millisecond)
	d.count++
}

func (m *t11Metrics) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failure == nil {
		m.failure = err
	}
}

func (m *t11Metrics) err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failure
}

func (m *t11Metrics) counts() (map[string]uint64, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cycles := make(map[string]uint64, len(m.cycles))
	for id, n := range m.cycles {
		cycles[id] = n
	}
	return cycles, m.visits
}

func (m *t11Metrics) summary(reset bool) []t11Latency {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]t11Latency, 0, len(m.latency))
	for operation, d := range m.latency {
		n := min(d.count, uint64(t11Samples))
		if n == 0 {
			continue
		}
		values := slices.Clone(d.values[:n])
		slices.Sort(values)
		result = append(result, t11Latency{operation, d.count, d.count - n,
			values[(n-1)/2], values[(n-1)*95/100], values[n-1]})
	}
	slices.SortFunc(result, func(a, b t11Latency) int { return strings.Compare(a.Operation, b.Operation) })
	if reset {
		m.latency = make(map[string]*t11Distribution)
	}
	return result
}

// Only test wiring uses this wrapper. Transaction time includes connection wait,
// whereas the callback timer does not. Neither is an isolated fsync measurement.
type t11Repository struct {
	*repositories.ExecutionRepository
	metrics *t11Metrics
}

func (r *t11Repository) WithCheckpointTx(ctx context.Context, fn func(execution.CheckpointTx) error) error {
	defer r.metrics.record("checkpoint_transaction", time.Now())
	return r.ExecutionRepository.WithCheckpointTx(ctx, func(tx execution.CheckpointTx) error {
		defer r.metrics.record("checkpoint_sql_body", time.Now())
		return fn(tx)
	})
}

func (r *t11Repository) PruneEvents(ctx context.Context, retain, batch int) (int, error) {
	defer r.metrics.record("maintenance_events", time.Now())
	return r.ExecutionRepository.PruneEvents(ctx, retain, batch)
}

func (r *t11Repository) PruneAttempts(ctx context.Context, after execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
	defer r.metrics.record("maintenance_attempts", time.Now())
	return r.ExecutionRepository.PruneAttempts(ctx, after)
}

type t11Storage struct {
	At                                                                  time.Time
	ElapsedSeconds                                                      float64
	HeapBytes, AllocatedBytes                                           uint64
	PostGC                                                              bool
	Goroutines                                                          int
	RSSBytes, WriteBytes                                                int64
	CPUSeconds                                                          *float64
	DatabaseBytes, WALBytes, SHMBytes                                   int64
	PageCount, FreePages, Events, Attempts, EligibleAttempts, Artifacts int64
	OldestEligibleAgeMS, ReplayFloor                                    int64
	ArtifactBytes, ArtifactFiles                                        int64
}

// Optional /proc metrics are intentionally unavailable on non-Linux hosts.
// CLK_TCK is discovered, never assumed to be 100.
func t11ClockTicks(ctx context.Context) float64 {
	if runtime.GOOS != "linux" {
		return 0
	}
	raw, err := exec.CommandContext(ctx, "getconf", "CLK_TCK").Output()
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	return n
}

func t11ProcessSample(sample *t11Storage, clockTicks float64) {
	sample.RSSBytes, sample.WriteBytes = -1, -1
	if runtime.GOOS != "linux" {
		return
	}
	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		for line := range strings.SplitSeq(string(raw), "\n") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "VmRSS:" {
				n, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					sample.RSSBytes = n * 1024
				}
			}
		}
	}
	if raw, err := os.ReadFile("/proc/self/io"); err == nil {
		for line := range strings.SplitSeq(string(raw), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "write_bytes:" {
				if n, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					sample.WriteBytes = n
				}
			}
		}
	}
	if raw, err := os.ReadFile("/proc/self/stat"); err == nil && clockTicks > 0 {
		_, tail, ok := strings.Cut(string(raw), ") ")
		fields := strings.Fields(tail)
		if ok && len(fields) > 12 {
			user, a := strconv.ParseFloat(fields[11], 64)
			system, b := strconv.ParseFloat(fields[12], 64)
			if a == nil && b == nil {
				seconds := (user + system) / clockTicks
				sample.CPUSeconds = &seconds
			}
		}
	}
}

const t11Eligible = " FROM node_attempts a WHERE a.finished_at IS NOT NULL AND a.status <> 'RUNNING' AND NOT EXISTS(SELECT 1 FROM execution_events e WHERE e.node_attempt_id=a.id) AND NOT EXISTS(SELECT 1 FROM artifacts f WHERE f.attempt_id=a.id) AND EXISTS(SELECT 1 FROM node_attempts newer WHERE newer.device_execution_id=a.device_execution_id AND newer.sequence>a.sequence)"

func (f *t11Fixture) sample(ctx context.Context, postGC bool) (t11Storage, error) {
	s := t11Storage{At: time.Now().UTC(), ElapsedSeconds: time.Since(f.started).Seconds(), PostGC: postGC}
	started := time.Now()
	if postGC {
		f.metrics.mu.Lock()
		f.metrics.exclude = true
		f.metrics.mu.Unlock()
		runtime.GC()
		f.metrics.mu.Lock()
		f.metrics.exclude = false
		f.metrics.gcUntil = time.Now()
		f.metrics.mu.Unlock()
		f.metrics.record("diagnostic_forced_gc", started)
		started = time.Now()
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	s.HeapBytes, s.AllocatedBytes, s.Goroutines = mem.HeapAlloc, mem.TotalAlloc, runtime.NumGoroutine()
	t11ProcessSample(&s, f.clockTicks)
	for suffix, dest := range map[string]*int64{"": &s.DatabaseBytes, "-wal": &s.WALBytes, "-shm": &s.SHMBytes} {
		info, err := os.Stat(filepath.Join(f.store.StateDirectory(), "execution.sqlite3"+suffix))
		if err == nil {
			*dest = info.Size()
		} else if !errors.Is(err, os.ErrNotExist) {
			return s, err
		}
	}
	if !postGC {
		s.PageCount, s.FreePages, s.Events, s.Attempts, s.EligibleAttempts = -1, -1, -1, -1, -1
		s.OldestEligibleAgeMS, s.ReplayFloor, s.Artifacts, s.ArtifactBytes, s.ArtifactFiles = -1, -1, -1, -1, -1
		return s, nil
	}
	db := f.store.DB()
	queries := []struct {
		sql  string
		dest *int64
	}{
		{"PRAGMA page_count", &s.PageCount}, {"PRAGMA freelist_count", &s.FreePages},
		{"SELECT count(*) FROM execution_events", &s.Events},
		{"SELECT count(*) FROM node_attempts", &s.Attempts},
		{"SELECT count(*)" + t11Eligible, &s.EligibleAttempts},
		{"SELECT coalesce(min(a.finished_at),0)" + t11Eligible, &s.OldestEligibleAgeMS},
		{"SELECT replay_floor FROM event_stream_state WHERE id=1", &s.ReplayFloor},
		{"SELECT count(*) FROM artifacts", &s.Artifacts},
	}
	for _, q := range queries {
		if err := db.QueryRowContext(ctx, q.sql).Scan(q.dest); err != nil {
			return s, fmt.Errorf("sample storage: %w", err)
		}
	}
	if s.OldestEligibleAgeMS > 0 {
		s.OldestEligibleAgeMS = max(0, time.Now().UnixMilli()-s.OldestEligibleAgeMS)
	}
	// At most 1,024 owned files. This scan runs at minute boundaries, never per visit.
	artifactRoot := filepath.Join(f.store.StateDirectory(), "artifacts")
	err := filepath.WalkDir(artifactRoot, func(path string, entry os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		s.ArtifactBytes += info.Size()
		s.ArtifactFiles++
		return nil
	})
	f.metrics.record("sampler_storage", started)
	return s, err
}

type t11Check struct{ Name, Status, Detail string }
type t11Window struct {
	Profile                                                          string
	GraphSHA256                                                      string
	MessagesEnabled                                                  bool
	Consumers                                                        int64
	Dispatches, Queries, PublisherMessages, DeliveredPublisherFrames uint64
	SQLite                                                           t11SQLiteSettings
	Case                                                             string
	DurationSeconds                                                  float64
	PeakDBWALBytes                                                   int64
	CyclesPerSecond                                                  []float64
	VisitsPerSecond                                                  float64
	Latency                                                          []t11Latency
	Storage                                                          t11Storage
}
type t11SQLiteSettings struct {
	JournalMode           string
	Synchronous, PageSize int
}
type t11Report struct {
	Profile              string
	Runtime              buildinfo.Info
	Go, OS, Architecture string
	GOMAXPROCS           int
	Classification       string
	StartedAt            time.Time
	Windows              []t11Window
	Checks               []t11Check
	Notes                []string
}
type t11Recorder struct {
	dir    string
	file   *os.File
	csv    *csv.Writer
	report t11Report
}

func newT11Recorder(mode, parent string) (*t11Recorder, error) {
	if parent != "" {
		if err := os.MkdirAll(parent, 0700); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp(parent, "a2matex-t11-"+mode+"-")
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "samples.csv"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	r := &t11Recorder{dir: dir, file: file, csv: csv.NewWriter(file)}
	r.report = t11Report{Runtime: buildinfo.Current(), Go: runtime.Version(), OS: runtime.GOOS,
		Architecture: runtime.GOARCH, GOMAXPROCS: runtime.GOMAXPROCS(0), StartedAt: time.Now().UTC(),
		Classification: "controlled adapters; HTTP clients/sampler share the test process"}
	r.report.Notes = []string{
		"Repository transaction timing includes connection wait; isolated writer-gate wait is unavailable.",
		"Heap/RSS/CPU include HTTP clients, metrics, fixture and sampler; not isolated built-agent usage.",
		"Linux optional CPU/RSS/write counters unavailable on other platforms; -1/null means unavailable.",
		"Latency has a bounded 4096-sample tail; allocation counters are churn, not retained RAM.",
		"CPU/RAM/filesystem/power-mode context must be attached by the operator for cross-host comparisons.",
	}
	if err := r.csv.Write([]string{"case", "utc", "elapsed_s", "post_gc", "heap_B", "allocated_B", "goroutines", "rss_B", "write_B", "cpu_s", "db_B", "wal_B", "shm_B", "pages", "free_pages", "events", "attempts", "eligible", "oldest_eligible_ms", "replay_floor", "artifacts", "artifact_B", "artifact_files"}); err != nil {
		_ = file.Close()
		return nil, err
	}
	return r, nil
}

func (r *t11Recorder) sample(name string, s t11Storage) error {
	cpu := "unavailable"
	if s.CPUSeconds != nil {
		cpu = strconv.FormatFloat(*s.CPUSeconds, 'f', 3, 64)
	}
	fields := []string{name, s.At.Format(time.RFC3339Nano), fmt.Sprintf("%.3f", s.ElapsedSeconds), strconv.FormatBool(s.PostGC),
		strconv.FormatUint(s.HeapBytes, 10), strconv.FormatUint(s.AllocatedBytes, 10), strconv.Itoa(s.Goroutines),
		strconv.FormatInt(s.RSSBytes, 10), strconv.FormatInt(s.WriteBytes, 10), cpu}
	for _, n := range []int64{s.DatabaseBytes, s.WALBytes, s.SHMBytes, s.PageCount, s.FreePages, s.Events, s.Attempts, s.EligibleAttempts, s.OldestEligibleAgeMS, s.ReplayFloor, s.Artifacts, s.ArtifactBytes, s.ArtifactFiles} {
		fields = append(fields, strconv.FormatInt(n, 10))
	}
	if err := r.csv.Write(fields); err != nil {
		return err
	}
	r.csv.Flush()
	return r.csv.Error()
}

func (r *t11Recorder) check(name string, pass bool, detail string) {
	status := "Pass"
	if !pass {
		status = "Fail"
	}
	r.report.Checks = append(r.report.Checks, t11Check{name, status, detail})
}

func (r *t11Recorder) flush() error {
	raw, err := json.MarshalIndent(r.report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.dir, "results.json"), append(raw, '\n'), 0600)
}

func (r *t11Recorder) close() error {
	r.csv.Flush()
	return errors.Join(r.csv.Error(), r.flush(), r.file.Close())
}
