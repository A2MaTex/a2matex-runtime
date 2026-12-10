package adb

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/config"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestQueryElementWithControlledADB(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "controlled adb")
	const script = `#!/bin/sh
if [ "$#" -eq 1 ] && [ "$1" = version ]; then
    printf 'Android Debug Bridge version 1.0.41\n'
    exit 0
fi
if [ "$#" -eq 2 ] && [ "$1" = devices ] && [ "$2" = -l ]; then
    printf 'List of devices attached\nphone-a\toffline\n'
    exit 0
fi
[ "$1" = -s ] || exit 1
serial=$2
shift 2
printf '%s\n' "$*" >> "$0.calls"
case "$*" in
    'shell -T dumpsys window displays') printf 'Display: mDisplayId=0\n cur=100x200\n' ;;
    'shell -T mkdir -m 700 '*|'shell -T rm -f '*|'shell -T rmdir '*) exit 0 ;;
    'shell -T uiautomator dump '*) [ ! -f "$0.offline" ] ;;
    'exec-out cat '*) cat "$0.xml-$serial" ;;
    *) exit 1 ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	device := NewDispatcher(NewResolver(config.ADBConfig{ExecutablePath: binary}))
	const serial = "phone-a"
	const value = `<hierarchy><node resource-id="com.example:id/value" text="A"/></hierarchy>`
	var lastPath string
	for _, test := range []struct {
		name, xml, errorCode string
		resourceID           string
		want                 ElementQueryResult
	}{
		{"fresh read beyond normal stdout limit", strings.Repeat(" ", constants.ProcessOutputLimitBytes+1) + value, "", "com.example:id/value", ElementQueryResult{1, "A"}},
		{"absent in next fresh read", `<hierarchy/>`, "", "homeLazyColumn", ElementQueryResult{}},
		{"malformed", `<hierarchy>`, constants.CommandFailed, "homeLazyColumn", ElementQueryResult{}},
		{"oversized", value + strings.Repeat(" ", constants.AndroidHierarchyMaxBytes), constants.CommandFailed, "homeLazyColumn", ElementQueryResult{}},
		{"unqualified ID", strings.ReplaceAll(value, "com.example:id/value", "homeLazyColumn"), "", "homeLazyColumn", ElementQueryResult{1, "A"}},
		{"exact Unicode ID", strings.ReplaceAll(value, "com.example:id/value", "  Tiếng Việt 🐱  "), "", "  Tiếng Việt 🐱  ", ElementQueryResult{1, "A"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for name, data := range map[string]string{binary + ".xml-" + serial: test.xml, binary + ".calls": ""} {
				if err := os.WriteFile(name, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, err := device.QueryElement(ctx, serial, test.resourceID)
			if got != test.want {
				t.Fatalf("result = %#v, want %#v", got, test.want)
			}
			if test.errorCode != "" {
				assertCommandError(t, err, test.errorCode, false)
			} else if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(binary + ".calls")
			if err != nil {
				t.Fatal(err)
			}
			calls := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(calls) != 5 {
				t.Fatalf("query must only create/dump/read/remove/rmdir, got %q", calls)
			}
			path := strings.TrimPrefix(calls[0], "shell -T mkdir -m 700 ")
			if !strings.HasPrefix(path, "/data/local/tmp/a2matex-") || path == lastPath {
				t.Fatalf("unexpected or reused capture path: %q", path)
			}
			lastPath = path
			file := path + "/window.xml"
			want := []string{"shell -T mkdir -m 700 " + path, "shell -T uiautomator dump " + file,
				"exec-out cat " + file, "shell -T rm -f " + file, "shell -T rmdir " + path}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("calls = %q, want %q", calls, want)
			}
		})
	}

	t.Run("Find capture bridge refreshes dimensions and hierarchy", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		for _, text := range []string{"first", "second"} {
			if err := os.WriteFile(binary+".xml-"+serial, []byte(`<hierarchy><node text="`+text+`" bounds="[0,0][100,200]"/></hierarchy>`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(binary+".calls", nil, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := device.CaptureHierarchy(ctx, serial)
			if err != nil || got.Display.Dx() != 100 || got.Display.Dy() != 200 || len(got.Snapshot.Nodes) != 2 || got.Snapshot.Nodes[1].Text != text {
				t.Fatal(got, err)
			}
			calls, err := os.ReadFile(binary + ".calls")
			if err != nil {
				t.Fatal(err)
			}
			if len(strings.Split(strings.TrimSpace(string(calls)), "\n")) != 6 || !strings.HasPrefix(string(calls), "shell -T dumpsys window displays\n") {
				t.Fatal(string(calls))
			}
		}
	})

	t.Run("transport failure is not absence", func(t *testing.T) {
		if err := os.WriteFile(binary+".offline", nil, 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(binary + ".offline"); err != nil {
				t.Error(err)
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		got, err := device.QueryElement(ctx, serial, "com.example:id/value")
		assertCommandError(t, err, constants.DeviceOffline, false)
		if capture, err := device.CaptureHierarchy(ctx, serial); err == nil || capture.Snapshot != nil {
			t.Fatal("failed capture exposed a snapshot", capture, err)
		}
		if got != (ElementQueryResult{}) {
			t.Fatalf("failure exposed query output: %#v", got)
		}
	})

	t.Run("concurrent devices stay isolated", func(t *testing.T) {
		for serial, text := range map[string]string{"phone-a": "A", "phone-b": "B"} {
			if err := os.WriteFile(binary+".xml-"+serial, []byte(strings.Replace(value, `text="A"`, `text="`+text+`"`, 1)), 0600); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		type result struct {
			serial string
			query  ElementQueryResult
			err    error
		}
		results := make(chan result, 2)
		for _, serial := range []string{"phone-a", "phone-b"} {
			go func() {
				query, err := device.QueryElement(ctx, serial, "com.example:id/value")
				results <- result{serial, query, err}
			}()
		}
		for range 2 {
			got := <-results
			want := map[string]string{"phone-a": "A", "phone-b": "B"}[got.serial]
			if got.err != nil || got.query != (ElementQueryResult{1, want}) {
				t.Errorf("device %s: result = %#v, error = %v", got.serial, got.query, got.err)
			}
		}
	})
}
