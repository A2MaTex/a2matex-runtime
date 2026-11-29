package config

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestLoadADBSettings(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "adb.exe")
	file := writeConfigFile(t, fmt.Sprintf("adb:\n  executable_path: %q\n  allow_path_fallback: true\n", binary))

	cfg, err := Load(Overrides{ConfigFile: file})
	if err != nil || cfg.ADB != (ADBConfig{ExecutablePath: binary, AllowPathFallback: true}) {
		t.Fatalf("ADB configuration = %+v, %v", cfg.ADB, err)
	}

	file = writeConfigFile(t, "adb:\n  executable_path: relative/adb.exe\n")
	if _, err := Load(Overrides{ConfigFile: file}); err == nil {
		t.Fatal("relative YAML path accepted")
	}
}

func TestLoadRejectsInvalidADBTypes(t *testing.T) {
	for _, setting := range []string{"executable_path: 42", `allow_path_fallback: "true"`} {
		t.Run(setting, func(t *testing.T) {
			file := writeConfigFile(t, "adb:\n  "+setting+"\n")
			if _, err := Load(Overrides{ConfigFile: file}); err == nil {
				t.Fatal("invalid YAML type accepted")
			}
		})
	}
}
