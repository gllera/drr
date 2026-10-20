package srrimport

import (
	"encoding/json/jsontext"
	"fmt"

	"drr/internal/jsonx"
)

// ConfigKey is the backend-only configuration sidecar. tag:config_sidecar.go:33
const ConfigKey = "config.gz"

// Recipe is a named {ingest, pipe, secrets} bundle referenced by feeds. An
// empty field inherits the default recipe's value for that axis.
// tag:db.go:125-133
type Recipe struct {
	Ingest string   `json:"ingest,omitempty"`
	Pipe   []string `json:"pipe,omitempty"`
	// Secrets grants srr.yaml secret scopes to this recipe's external
	// ingest/pipe commands.
	Secrets []string `json:"secrets,omitempty"`
}

// Config is the config.gz document. tag:config_sidecar.go:53-57 (configSidecar)
type Config struct {
	Version int `json:"v"`
	StoreConfig
	Feeds map[int]FeedConfig `json:"feeds,omitempty"`
}

// StoreConfig is the store-wide operator configuration. tag:db.go:496-523
type StoreConfig struct {
	Recipes map[string]Recipe `json:"recipes,omitempty"`
	// DedupDays is the store-wide default seen horizon in days (0 = unset).
	DedupDays int `json:"dd,omitzero"`
	// Out holds srr's syndication slots, decoded raw: drr has no syndication,
	// and the importer only reports that slots were present (edit 2).
	Out []jsontext.Value `json:"out,omitempty"`
	// Watch is the watch-rule set: rule name → its #filter-syntax spec.
	Watch map[string]string `json:"watch,omitempty"`
}

// DecodeConfig decodes a gunzipped config.gz. Absence is legal: nil data (the
// object does not exist) is the all-defaults configuration. A present but
// corrupt object, or one from a newer srr, is an error.
// tag:config_sidecar.go:214-241 (loadConfig)
func DecodeConfig(data []byte) (*Config, error) {
	if data == nil {
		return &Config{}, nil
	}
	var c Config
	if err := jsonx.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("decode %s: %w", ConfigKey, err)
	}
	if c.Version > FormatVersion {
		return nil, &FormatError{Key: ConfigKey, Version: c.Version}
	}
	return &c, nil
}

// ReadConfig reads and decodes <dir>/config.gz, absent or not. Edit 4:
// tag:config_sidecar.go:214-217 (loadConfig's read), reading through
// ReadGzOptional instead of a store.Backend.
func ReadConfig(dir string) (*Config, error) {
	data, err := ReadGzOptional(dir, ConfigKey)
	if err != nil {
		return nil, err
	}
	return DecodeConfig(data)
}
