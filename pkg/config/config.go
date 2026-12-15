/*
 * Copyright (c) 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package config

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	envldr "github.com/SENERGY-Platform/go-env-loader"
	sb_config_hdl "github.com/SENERGY-Platform/go-service-base/config-hdl"
	sb_config_types "github.com/SENERGY-Platform/go-service-base/config-hdl/types"
)

// Duration is a time.Duration that also accepts a day suffix ("7d"), which time.ParseDuration lacks.
type Duration time.Duration

// ParseDuration reads Go durations ("15m", "168h") and whole or fractional days ("7d").
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		v, err := strconv.ParseFloat(days, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(v * float64(24*time.Hour)), nil
	}
	return time.ParseDuration(s)
}

func (d Duration) Value() time.Duration {
	return time.Duration(d)
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch val := v.(type) {
	case float64:
		*d = Duration(time.Duration(val))
	case string:
		parsed, err := ParseDuration(val)
		if err != nil {
			return err
		}
		*d = Duration(parsed)
	default:
		return fmt.Errorf("invalid duration %v", val)
	}
	return nil
}

func DurationEnvTypeParser() (reflect.Type, envldr.Parser) {
	return reflect.TypeOf(Duration(0)), func(_ reflect.Type, val string, _ []string, _ map[string]string) (interface{}, error) {
		d, err := ParseDuration(val)
		return Duration(d), err
	}
}

type Config struct {
	LogLevel    string `json:"log_level" env_var:"LOG_LEVEL"`
	ConnectorId string `json:"connector_id" env_var:"CONNECTOR_ID"`

	MgwMqttBroker string                 `json:"mgw_mqtt_broker" env_var:"MGW_MQTT_BROKER"`
	MgwMqttUser   string                 `json:"mgw_mqtt_user" env_var:"MGW_MQTT_USER"`
	MgwMqttPw     sb_config_types.Secret `json:"mgw_mqtt_pw" env_var:"MGW_MQTT_PW"`

	// PlatformApiUrl points to the api gateway of the mgw cloud proxy, which adds the client certificate of the gateway.
	PlatformApiUrl            string `json:"platform_api_url" env_var:"PLATFORM_API_URL"`
	PlatformProtocolId        string `json:"platform_protocol_id" env_var:"PLATFORM_PROTOCOL_ID"`
	PlatformProtocolSegmentId string `json:"platform_protocol_segment_id" env_var:"PLATFORM_PROTOCOL_SEGMENT_ID"`

	// ExportKeys holds the export keys of the wallboxes, comma separated. A key grants read access to the
	// charging sessions of one wallbox and is therefore a secret.
	ExportKeys      sb_config_types.Secret `json:"export_keys" env_var:"EXPORT_KEYS"`
	WattpilotApiUrl string                 `json:"wattpilot_api_url" env_var:"WATTPILOT_API_URL"`

	PollInterval   Duration `json:"poll_interval" env_var:"POLL_INTERVAL"`
	Lookback       Duration `json:"lookback" env_var:"LOOKBACK"`
	DeviceIdPrefix string   `json:"device_id_prefix" env_var:"DEVICE_ID_PREFIX"`

	// ImportFrom starts the import of the history: "all", or the first day as 2006-01-02 or RFC 3339. Empty: no import.
	ImportFrom string `json:"import_from" env_var:"IMPORT_FROM"`
	// ImportChunk is the time range of one request while importing
	ImportChunk Duration `json:"import_chunk" env_var:"IMPORT_CHUNK"`
	// ImportEmptyChunks ends the import of "all" after that many empty chunks in a row
	ImportEmptyChunks int `json:"import_empty_chunks" env_var:"IMPORT_EMPTY_CHUNKS"`
	// StateFile is where the connector remembers sent readings and finished imports; empty keeps them in memory
	StateFile string `json:"state_file" env_var:"STATE_FILE"`
}

// Import is the parsed ImportFrom.
type Import struct {
	// Value is the setting as given; the state records it, so changing it starts a new import
	Value   string
	Enabled bool
	// Start is the beginning of the history; zero for "all"
	Start time.Time
}

// ParseImport reads IMPORT_FROM.
func ParseImport(s string) (Import, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return Import{}, nil
	case strings.EqualFold(s, "all"):
		return Import{Value: "all", Enabled: true}, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return Import{Value: s, Enabled: true, Start: t}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return Import{Value: s, Enabled: true, Start: t.UTC()}, nil
	}
	return Import{}, fmt.Errorf("IMPORT_FROM must be empty, \"all\", a date (2006-01-02) or an RFC 3339 time, got %q", s)
}

func (c Config) Import() (Import, error) { return ParseImport(c.ImportFrom) }

// Keys returns the export keys: trimmed, without empty entries and duplicates, in the given order.
func (c Config) Keys() []string {
	return SplitKeys(c.ExportKeys.Value())
}

func SplitKeys(s string) []string {
	var keys []string
	seen := map[string]bool{}
	for _, k := range strings.Split(s, ",") {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys
}

// Validate checks the values the connector can not work without. The messages never contain export keys.
func (c Config) Validate() error {
	var errs []error
	if len(c.Keys()) == 0 {
		errs = append(errs, errors.New("EXPORT_KEYS is empty"))
	}
	if c.PollInterval <= 0 {
		errs = append(errs, errors.New("POLL_INTERVAL must be positive"))
	}
	if c.Lookback <= 0 {
		errs = append(errs, errors.New("LOOKBACK must be positive"))
	}
	if _, err := c.Import(); err != nil {
		errs = append(errs, err)
	}
	if c.ImportChunk <= 0 {
		errs = append(errs, errors.New("IMPORT_CHUNK must be positive"))
	}
	if c.DeviceIdPrefix == "" {
		errs = append(errs, errors.New("DEVICE_ID_PREFIX must not be empty"))
	}
	return errors.Join(errs...)
}

var ConfPath string

func ParseFlags() {
	flag.StringVar(&ConfPath, "config", "", "path to config JSON file")
	flag.Parse()
}

func New(path string) (*Config, error) {
	cfg := Config{
		LogLevel:                  "info",
		ConnectorId:               "mgw-wattpilot-dc",
		MgwMqttBroker:             "tcp://localhost:1883",
		PlatformApiUrl:            "http://gateway",
		PlatformProtocolId:        "urn:infai:ses:protocol:f3a63aeb-187e-4dd9-9ef5-d97a6eb6292b",
		PlatformProtocolSegmentId: "urn:infai:ses:protocol-segment:0d211842-cef8-41ec-ab6b-9dbc31bc3a65",
		WattpilotApiUrl:           "https://data.wattpilot.io/api/v1/direct_json",
		PollInterval:              Duration(15 * time.Minute),
		Lookback:                  Duration(7 * 24 * time.Hour),
		DeviceIdPrefix:            "wattpilot-",
		ImportChunk:               Duration(180 * 24 * time.Hour),
		ImportEmptyChunks:         1,
	}
	err := sb_config_hdl.Load(&cfg, nil, []sb_config_hdl.EnvTypeParser{
		sb_config_types.SecretEnvTypeParser,
		DurationEnvTypeParser,
	}, nil, path)
	if err != nil {
		return &cfg, err
	}
	return &cfg, cfg.Validate()
}
