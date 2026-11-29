package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProductionVerificationKeyFiles(t *testing.T) {
	root := t.TempDir()
	key := filepath.Join(root, "public.pem")
	if err := os.WriteFile(key, []byte("PUBLIC-FILE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"public.pem", key} {
		file := filepath.Join(root, "runtime.yaml")
		raw := fmt.Sprintf("production:\n  authorization_enabled: true\n  verification_key_files:\n    Execution.Test: %q\n", path)
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(Overrides{ConfigFile: file})
		if err != nil || cfg.Production.VerificationKeys["Execution.Test"] != "PUBLIC-FILE\n" {
			t.Fatalf("file trust not loaded: %v", err)
		}
		if err := os.Remove(key); err != nil {
			t.Fatal(err)
		}
		if cfg.Production.VerificationKeys["Execution.Test"] != "PUBLIC-FILE\n" {
			t.Fatal("loaded trust changed after file removal")
		}
		if _, err := Load(Overrides{ConfigFile: file}); err == nil || strings.Contains(err.Error(), root) {
			t.Fatal("missing trust file accepted or path leaked", err)
		}
		if err := os.WriteFile(key, []byte("PUBLIC-FILE\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProductionFileAndCaseSensitiveTrust(t *testing.T) {
	key := filepath.Join(t.TempDir(), "public.pem")
	if err := os.WriteFile(key, []byte("PUBLIC-FILE"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"YAML", "JSON"} {
		t.Run(format, func(t *testing.T) {
			content := fmt.Sprintf("production:\n  authorization_enabled: true\n  clock_skew: 12s\n  verification_key_files:\n    Execution.Test: %q\n", key)
			if format == "JSON" {
				raw, err := json.Marshal(map[string]any{"production": map[string]any{
					"authorization_enabled": true, "clock_skew": "12s", "verification_key_files": map[string]string{"Execution.Test": key},
				}})
				if err != nil {
					t.Fatal(err)
				}
				content = string(raw)
			}
			cfg, err := Load(Overrides{ConfigFile: writeConfigFile(t, content)})
			if err != nil || !cfg.Production.AuthorizationEnabled || cfg.Production.ClockSkew != 12*time.Second ||
				cfg.Production.VerificationKeys["Execution.Test"] != "PUBLIC-FILE" || len(cfg.Production.VerificationKeys) != 1 {
				t.Fatal("file lost trust identifier/cfg", err)
			}
		})
	}
}

func TestProductionRejectsInlineVerificationKeys(t *testing.T) {
	for _, value := range []string{"{}", "{Key: PUBLIC}", "null"} {
		_, err := Load(Overrides{ConfigFile: writeConfigFile(t, "production:\n  verification_keys: "+value)})
		if err == nil {
			t.Fatal("removed inline trust setting accepted")
		}
	}
}

func TestProductionRejectsMalformedStructureWithoutPayloadLeaks(t *testing.T) {
	for _, content := range []string{
		`production: null`, `production: []`, `production: {unknown: {}}`, `production.authorization_enabled: true`,
		`production: {}
Production: {}`,
		`production: {authorization_enabled: "true"}`, `production: {authorization_enabled: null}`,
		`production: {authorization_enabled: true}`, `production: {authorization_enabled: true, verification_keys: {}}`,
		`production: {clock_skew: ""}`, `production: {clock_skew: 30}`, `production: {clock_skew: -1s}`, `production: {clock_skew: 31s}`,
		`production: {verification_keys: null}`, `production: {verification_keys: {key: 12}}`,
		`production: {verification_keys: {key: PRIVATE, key: other}}`,
		`production: {verification_keys: "PRIVATE"}`, `production: {clock_skew: 1s, CLOCK_SKEW: 2s}`,
		`production: {verification_key_files: null}`, `production: {verification_key_files: {key: 12}}`,
		`production: {verification_key_files: {key: ""}}`, `production: {verification_key_files: {key: PRIVATE}}`,
		`production: {verification_keys: {key: PUBLIC}, verification_key_files: {key: PRIVATE}}`,
	} {
		t.Run(content, func(t *testing.T) {
			_, err := Load(Overrides{ConfigFile: writeConfigFile(t, content)})
			if err == nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("invalid config accepted or leaked", err)
			}
		})
	}
}
