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

package config_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/config"
)

func TestParseDuration(t *testing.T) {
	for in, expected := range map[string]time.Duration{
		"15m": 15 * time.Minute, "7d": 7 * 24 * time.Hour, "168h": 168 * time.Hour, "0.5d": 12 * time.Hour, " 1h30m ": 90 * time.Minute,
	} {
		got, err := config.ParseDuration(in)
		if err != nil || got != expected {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "d", "xd", "7x"} {
		if _, err := config.ParseDuration(in); err == nil {
			t.Errorf("%q must fail", in)
		}
	}
}

func TestParseImport(t *testing.T) {
	if i, err := config.ParseImport(""); err != nil || i.Enabled {
		t.Errorf("%+v %v", i, err)
	}
	if i, err := config.ParseImport("ALL"); err != nil || !i.Enabled || !i.Start.IsZero() || i.Value != "all" {
		t.Errorf("%+v %v", i, err)
	}
	if i, err := config.ParseImport("2026-11-02"); err != nil || !i.Enabled || !i.Start.Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("%+v %v", i, err)
	}
	if i, err := config.ParseImport("2026-11-02T10:00:00+01:00"); err != nil || !i.Start.Equal(time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("%+v %v", i, err)
	}
	if _, err := config.ParseImport("yesterday"); err == nil {
		t.Error("must fail")
	}
}

func TestSplitKeys(t *testing.T) {
	got := config.SplitKeys(" k1 ,k2,,k1, k3 ")
	if strings.Join(got, "|") != "k1|k2|k3" {
		t.Errorf("%v", got)
	}
}

func TestEnvDefaultsAndKeys(t *testing.T) {
	t.Setenv("EXPORT_KEYS", "KEYONE, KEYTWO")
	t.Setenv("IMPORT_EMPTY_CHUNKS", "5")
	t.Setenv("LOOKBACK", "3d")
	cfg, err := config.New("")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Keys()) != 2 || cfg.PollInterval.Value() != 15*time.Minute || cfg.Lookback.Value() != 72*time.Hour ||
		cfg.ImportEmptyChunks != 5 || cfg.ImportChunk.Value() != 180*24*time.Hour || cfg.DeviceIdPrefix != "wattpilot-" || cfg.StateFile != "" {
		t.Errorf("%+v", cfg)
	}
	// printing the configuration must not show the keys
	for _, text := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", *cfg)} {
		if strings.Contains(text, "KEYONE") || strings.Contains(text, "KEYTWO") {
			t.Errorf("keys in printed config: %s", text)
		}
	}
}

func TestValidate(t *testing.T) {
	t.Setenv("EXPORT_KEYS", "")
	if _, err := config.New(""); err == nil {
		t.Error("no key must fail")
	}
	t.Setenv("EXPORT_KEYS", "SECRETXYZ")
	t.Setenv("IMPORT_FROM", "garbage")
	_, err := config.New("")
	if err == nil || strings.Contains(err.Error(), "SECRETXYZ") {
		t.Errorf("unexpected %v", err)
	}
	t.Setenv("IMPORT_FROM", "all")
	t.Setenv("POLL_INTERVAL", "0s")
	if _, err = config.New(""); err == nil {
		t.Error("poll interval 0 must fail")
	}
}
