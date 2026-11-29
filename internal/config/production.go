package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

const defaultProductionClockSkew = 30 * time.Second

type ProductionConfig struct {
	AuthorizationEnabled bool              `mapstructure:"authorization_enabled"`
	VerificationKeys     map[string]string `mapstructure:"-"`
	VerificationKeyFiles map[string]string `mapstructure:"verification_key_files"`
	ClockSkew            time.Duration     `mapstructure:"clock_skew"`
}

func (c ProductionConfig) Validate() error {
	if c.ClockSkew < 0 || c.ClockSkew > constants.ExecutionLeaseMaxClockSkew {
		return productionInvalid("clock_skew")
	}
	if c.AuthorizationEnabled && len(c.VerificationKeys) == 0 {
		return productionInvalid("verification_key_files")
	}
	return nil
}

// Viper folds nested map keys, including signing kid values. Read only this
// typed section before its normal strict decode, preserving exact trust IDs.
// YAML also accepts JSON, matching the supported configuration file formats.
func loadProduction(loader *viper.Viper, file string) (ProductionConfig, error) {
	cfg := ProductionConfig{ClockSkew: defaultProductionClockSkew}
	fields := map[string]any{}
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return cfg, productionInvalid("file_unavailable")
		}
		var document map[string]any
		if err := yaml.Unmarshal(raw, &document); err != nil {
			return cfg, productionInvalid("section_invalid")
		}
		found := false
		for name, value := range document {
			if strings.HasPrefix(strings.ToLower(name), "production.") {
				return cfg, productionInvalid("section_invalid")
			}
			if strings.EqualFold(name, "production") {
				if found {
					return cfg, productionInvalid("field_duplicate")
				}
				found = true
				var ok bool
				fields, ok = value.(map[string]any)
				if !ok {
					return cfg, productionInvalid("section_invalid")
				}
			}
		}
	}
	seen := make(map[string]bool, len(fields))
	for name, value := range fields {
		name = strings.ToLower(name)
		if seen[name] {
			return cfg, productionInvalid("field_duplicate")
		}
		seen[name] = true
		switch name {
		case "authorization_enabled":
			enabled, ok := value.(bool)
			if !ok {
				return cfg, productionInvalid(name)
			}
			cfg.AuthorizationEnabled = enabled
		case "clock_skew":
			text, ok := value.(string)
			duration, err := time.ParseDuration(text)
			if !ok || err != nil {
				return cfg, productionInvalid(name)
			}
			cfg.ClockSkew = duration
		case "verification_key_files":
			values, ok := value.(map[string]any)
			if !ok {
				return cfg, productionInvalid(name)
			}
			keys := make(map[string]string, len(values))
			for kid, raw := range values {
				key, ok := raw.(string)
				if !ok {
					return cfg, productionInvalid(name)
				}
				keys[kid] = key
			}
			cfg.VerificationKeyFiles = keys
		default:
			return cfg, productionInvalid("field_unknown")
		}
	}
	if cfg.VerificationKeyFiles != nil {
		if cfg.VerificationKeys == nil {
			cfg.VerificationKeys = make(map[string]string, len(cfg.VerificationKeyFiles))
		}
		for kid, path := range cfg.VerificationKeyFiles {
			if strings.TrimSpace(path) == "" {
				return cfg, productionInvalid("verification_key_files")
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(filepath.Dir(file), path)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return cfg, productionInvalid("verification_key_files")
			}
			cfg.VerificationKeys[kid] = string(raw)
		}
	}
	// Hide only the already validated section from Viper's lossy map conversion.
	// Config receives the original case-sensitive map after UnmarshalExact.
	loader.Set("production.authorization_enabled", cfg.AuthorizationEnabled)
	loader.Set("production.clock_skew", cfg.ClockSkew)
	loader.Set("production.verification_key_files", map[string]string{})
	return cfg, cfg.Validate()
}

func productionInvalid(field string) error {
	return invalidSetting("production."+field, fmt.Errorf("production authorization configuration is invalid"))
}
