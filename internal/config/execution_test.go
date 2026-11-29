package config

import (
	"strings"
	"testing"
)

func TestLoadWithoutExecutionConcurrencySetting(t *testing.T) {
	cases := []struct {
		name, file string
		wantErr    bool
	}{
		{name: "default"},
		{name: "removed zero", file: "execution:\n  max_concurrent_devices: 0", wantErr: true},
		{name: "removed positive", file: "execution:\n  max_concurrent_devices: 128", wantErr: true},
		{name: "decimal string", file: "execution:\n  max_concurrent_devices: '08'", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var overrides Overrides
			if tc.file != "" {
				overrides.ConfigFile = writeConfigFile(t, tc.file)
			}
			_, err := Load(overrides)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestLoadRejectsRemovedExecutionSection(t *testing.T) {
	for _, raw := range []string{"-1", "2.5", "2.0", "true", "[]", "{}", "'2.0'", "'2e0'", "'unlimited'", "' '", "999999999999999999999999"} {
		t.Run("yaml/"+raw, func(t *testing.T) {
			_, err := Load(Overrides{ConfigFile: writeConfigFile(t, "execution:\n  max_concurrent_devices: "+raw)})
			if err == nil || !strings.Contains(err.Error(), "execution") {
				t.Fatalf("removed YAML field accepted or misclassified: %v", err)
			}
		})
	}
	for _, file := range []string{"execution: []", "execution: true", "execution:\n  misspelled_limit: 2"} {
		t.Run(file, func(t *testing.T) {
			if _, err := Load(Overrides{ConfigFile: writeConfigFile(t, file)}); err == nil {
				t.Fatal("invalid execution section was hidden by normalization")
			}
		})
	}
}
