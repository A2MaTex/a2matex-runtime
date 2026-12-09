package productrun_test

// J15 transport is test-only. It never imports a Backend issuer or persists grants.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	reader "github.com/A2MaTex/a2matex-runtime/internal/platform/productpackage"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productsession"
	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

const (
	j15HTTPTimeout     = 30 * time.Second
	j15HeaderTimeout   = 10 * time.Second
	j15PollInterval    = 100 * time.Millisecond
	j15ReportMaxBytes  = 4 << 20
	j15EventLimit      = 100
	j15JournalMaxBytes = 1 << 20
	j15TokenMaxBytes   = 16 << 10
)

type j15Config struct {
	BackendBaseURL    string                                `json:"backendBaseUrl"`
	EligibleTokenFile string                                `json:"eligibleTokenFile"`
	DeniedTokenFile   string                                `json:"deniedTokenFile"`
	ProductID         string                                `json:"productId"`
	FiniteReleaseID   string                                `json:"finiteReleaseId"`
	CyclicReleaseID   string                                `json:"cyclicReleaseId"`
	OlderReleaseID    string                                `json:"olderReleaseId,omitempty"`
	RuntimeBinary     string                                `json:"runtimeBinary"`
	RuntimeConfig     string                                `json:"runtimeConfig"`
	DeviceMode        string                                `json:"deviceMode"`
	ADBSerials        []string                              `json:"adbSerials"`
	DeviceInputs      map[string]map[string]json.RawMessage `json:"deviceInputs"`
	OutputDirectory   string                                `json:"outputDirectory"`
	ScenarioTimeout   string                                `json:"scenarioTimeout"`
}

func j15Load(path string) (j15Config, error) {
	var c j15Config
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, errors.New("read private J15 configuration")
	}
	defer clear(raw)
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF {
		return c, errors.New("invalid J15 configuration JSON")
	}
	if !j15URL(c.BackendBaseURL) {
		return c, errors.New("Backend base must be HTTPS or loopback HTTP without credentials/query/fragment")
	}
	for _, v := range []string{c.ProductID, c.FiniteReleaseID, c.CyclicReleaseID} {
		if !execution.ValidID(v) {
			return c, errors.New("test Product and Release UUIDs are required")
		}
	}
	if c.FiniteReleaseID == c.CyclicReleaseID || (c.OlderReleaseID != "" && !execution.ValidID(c.OlderReleaseID)) {
		return c, errors.New("finite/cyclic Releases must differ and optional older Release must be a UUID")
	}
	for _, v := range []string{c.EligibleTokenFile, c.DeniedTokenFile, c.RuntimeBinary, c.RuntimeConfig, c.OutputDirectory} {
		if !filepath.IsAbs(v) {
			return c, errors.New("J15 file paths must be absolute")
		}
	}
	if c.DeviceMode != "CONTROLLED" && c.DeviceMode != "ANDROID" {
		return c, errors.New("deviceMode must explicitly select CONTROLLED or ANDROID")
	}
	if len(c.ADBSerials) == 0 {
		return c, errors.New("explicit device selection required")
	}
	seen := map[string]bool{}
	for _, serial := range c.ADBSerials {
		if strings.TrimSpace(serial) != serial || serial == "" || strings.ContainsAny(serial, "\r\n\x00") || seen[serial] {
			return c, errors.New("invalid or duplicate selected serial")
		}
		seen[serial] = true
	}
	for _, id := range []string{c.FiniteReleaseID, c.CyclicReleaseID, c.OlderReleaseID} {
		if id == "" {
			continue
		}
		for _, serial := range c.ADBSerials {
			var inputs map[string]any
			raw := c.DeviceInputs[id][serial]
			if json.Unmarshal(raw, &inputs) != nil || inputs == nil {
				return c, errors.New("each selected Release/device requires an explicit typed input object")
			}
		}
	}
	timeout, err := time.ParseDuration(c.ScenarioTimeout)
	if err != nil || timeout <= 0 {
		return c, errors.New("positive scenarioTimeout required")
	}
	return c, nil
}

func j15URL(value string) bool {
	u, e := url.Parse(value)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsLoopback())
}

func j15StorageURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil {
		return false
	}
	// Presigned object URLs require their original query. Validate a copy without
	// that query, but send the untouched URL to storage and never print it.
	u.RawQuery = ""
	u.ForceQuery = false
	return j15URL(u.String())
}
func j15Token(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", errors.New("read token file")
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, j15TokenMaxBytes+1))
	defer clear(raw)
	if e != nil || len(raw) > j15TokenMaxBytes {
		return "", errors.New("token file exceeds bound")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsAny(token, " \r\n\t") {
		return "", errors.New("token file must contain one access token")
	}
	return token, nil
}
func j15Transport() *http.Transport {
	return &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: j15HeaderTimeout}).DialContext, ResponseHeaderTimeout: j15HeaderTimeout, TLSHandshakeTimeout: j15HeaderTimeout, MaxIdleConns: 4, MaxConnsPerHost: 4}
}

type j15HTTP struct {
	base, token, root string
	client            *http.Client
	local             bool
}

func j15NewHTTP(base, token, root string) *j15HTTP {
	return &j15HTTP{base: strings.TrimRight(base, "/"), token: token, root: root, client: &http.Client{Timeout: j15HTTPTimeout, Transport: j15Transport(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (c *j15HTTP) close() { c.client.CloseIdleConnections() }
func (c *j15HTTP) request(ctx context.Context, method, path string, body any, retry bool) (int, []byte, error) {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return 0, nil, errors.New("encode request")
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		if c.local && path != "/runtime-info" {
			status, _, e := c.request(ctx, "GET", "/runtime-info", nil, false)
			if e != nil || status != 200 {
				return 0, nil, errors.New("owned Runtime readiness failed")
			}
		}
		req, e := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(raw))
		if e != nil {
			return 0, nil, errors.New("construct HTTP request")
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.root != "" {
			req.Header.Set(constants.ProductPackageDirectoryHeader, strings.ReplaceAll(url.QueryEscape(c.root), "+", "%20"))
		}
		resp, e := c.client.Do(req)
		if e != nil {
			if retry && attempt == 0 && ctx.Err() == nil {
				continue
			}
			return 0, nil, errors.New("HTTP transport failed or timed out")
		}
		data, e := io.ReadAll(io.LimitReader(resp.Body, j15ReportMaxBytes+1))
		closeErr := resp.Body.Close()
		if e != nil || closeErr != nil || len(data) > j15ReportMaxBytes {
			return 0, nil, errors.New("HTTP response exceeded bound or read failed")
		}
		if retry && attempt == 0 && resp.StatusCode >= 500 && ctx.Err() == nil {
			continue
		}
		return resp.StatusCode, data, nil
	}
	return 0, nil, errors.New("HTTP retry exhausted")
}
func (c *j15HTTP) call(ctx context.Context, method, path string, body, out any, want ...int) error {
	status, raw, err := c.request(ctx, method, path, body, method == "POST")
	defer clear(raw)
	if err != nil {
		return err
	}
	for _, v := range want {
		if status == v {
			if out != nil {
				decoder := json.NewDecoder(bytes.NewReader(raw))
				switch out.(type) {
				case *productrun.Snapshot, *productrun.AuthorizationView:
					decoder.DisallowUnknownFields()
				}
				if decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
					return errors.New("invalid or private HTTP response JSON")
				}
			}
			return nil
		}
	}
	var problem struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &problem)
	code := "unclassified"
	if len(problem.Error.Code) < 64 && !strings.ContainsAny(problem.Error.Code, " \r\n\t") && problem.Error.Code != "" {
		code = problem.Error.Code
	}
	return &j15StatusError{method, strings.Split(path, "?")[0], status, code}
}

type j15StatusError struct {
	method, path string
	status       int
	code         string
}

func (e *j15StatusError) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d (%s)", e.method, e.path, e.status, e.code)
}

type j15Download struct {
	Package  packagevalidation.PublicPackage `json:"package"`
	FileName string                          `json:"fileName"`
	Size     string                          `json:"packageSizeBytes"`
	URL      string                          `json:"downloadUrl"`
}

func j15Install(ctx context.Context, b *j15HTTP, c j15Config, release, root string) (j15Download, error) {
	var wrapper struct {
		Data j15Download `json:"data"`
	}
	err := b.call(ctx, "GET", "/products/"+c.ProductID+"/package-download?releaseId="+release, nil, &wrapper, 200)
	if err != nil {
		return j15Download{}, err
	}
	d := wrapper.Data
	if d.Package.ProductID != c.ProductID || d.Package.ReleaseID != release || len(d.Package.PackageHash) != sha256.Size*2 || !j15StorageURL(d.URL) {
		return d, errors.New("download metadata identity invalid")
	}
	loc, e := reader.ResolveLocation(reader.ReadRequest{DirectoryHeaderValues: []string{strings.ReplaceAll(url.QueryEscape(root), "+", "%20")}, ProductID: c.ProductID, PackageRef: c.ProductID + "/" + d.FileName})
	if e != nil {
		return d, errors.New("download filename is unsafe")
	}
	size, e := strconv.ParseInt(d.Size, 10, 64)
	if e != nil || size <= 0 || size > constants.ProductPackageMaxBytes {
		return d, errors.New("invalid download size")
	}
	download := j15NewHTTP("", "", "")
	defer download.close()
	origin, _ := url.Parse(d.URL)
	download.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host || req.URL.User != nil {
			return errors.New("download redirect rejected")
		}
		return nil
	}
	req, e := http.NewRequestWithContext(ctx, "GET", d.URL, nil)
	if e != nil {
		return d, errors.New("construct storage download")
	}
	resp, e := download.client.Do(req)
	if e != nil {
		return d, errors.New("storage download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return d, fmt.Errorf("storage HTTP %d", resp.StatusCode)
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, size+1))
	defer clear(raw)
	if e != nil || int64(len(raw)) != size || hash(raw) != d.Package.PackageHash {
		return d, errors.New("download length or SHA-256 mismatch")
	}
	path := filepath.Join(loc.Directory, filepath.FromSlash(loc.PackageRef))
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return d, errors.New("create isolated package directory")
	}
	if e = os.WriteFile(path, raw, 0600); e != nil {
		return d, errors.New("write verified package")
	}
	return d, nil
}

func j15AuthorizeBody(p productsession.Prepared) map[string]any {
	return map[string]any{"requestId": newID(), "purpose": p.Purpose, "executionId": p.ExecutionID, "productId": p.Package.ProductID, "releaseId": p.Package.ReleaseID, "packageHash": p.Package.PackageHash, "runtimeSessionId": p.RuntimeSessionID, "runtimePublicKey": p.RuntimePublicKey, "runtimeKeyThumbprint": p.RuntimeKeyThumbprint, "previousLeaseFamilyId": p.PreviousLeaseFamilyID}
}
func j15Authorize(ctx context.Context, b *j15HTTP, p productsession.Prepared) (productrun.Authorization, error) {
	var out struct {
		Data struct {
			ExecutionID   string                   `json:"executionId"`
			Authorization productrun.Authorization `json:"authorization"`
		} `json:"data"`
	}
	err := b.call(ctx, "POST", "/execution-authorizations", j15AuthorizeBody(p), &out, 201, 200)
	if err == nil && (out.Data.ExecutionID != p.ExecutionID || out.Data.Authorization.Lease == "" || len(out.Data.Authorization.KeyEnvelope) == 0) {
		err = errors.New("Backend authorization identity/envelope mismatch")
	}
	return out.Data.Authorization, err
}
