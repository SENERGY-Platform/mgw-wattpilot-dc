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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/internal/testexport"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/plan"
	"github.com/SENERGY-Platform/models/go/models"
)

const (
	keyA = "KEYAAAAAAAAAAAAAAAAAAAA"
	keyB = "KEYBBBBBBBBBBBBBBBBBBBB"
)

var testNow = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

func newOptions(t *testing.T, export *testexport.Export, keys string) options {
	return options{
		keysEnv: "EXPORT_KEYS", from: "all", apiURL: export.Endpoint(), idPrefix: "wattpilot-",
		chunk: 30 * 24 * time.Hour, emptyChunks: 3, tokenEnv: "PLATFORM_TOKEN",
		env: func(name string) string {
			return map[string]string{"EXPORT_KEYS": keys, "PLATFORM_TOKEN": "TOKEN123"}[name]
		},
		now: func() time.Time { return testNow },
	}
}

func bothFixtures(t *testing.T) *testexport.Export {
	return testexport.NewExport(t, map[string][]map[string]any{keyA: testexport.Fixture(t, "wallbox-a"), keyB: testexport.Fixture(t, "wallbox-b")})
}

func runJSON(t *testing.T, o options) report {
	t.Helper()
	o.asJSON = true
	var out bytes.Buffer
	if err := run(context.Background(), o, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), keyA) || strings.Contains(out.String(), keyB) || strings.Contains(out.String(), "export.invalid") {
		t.Fatal("key or link in the output")
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	return rep
}

func TestOfflinePlanOfBothFixtures(t *testing.T) {
	rep := runJSON(t, newOptions(t, bothFixtures(t), keyA+","+keyB))
	if len(rep.Wallboxes) != 2 {
		t.Fatalf("%d wallboxes", len(rep.Wallboxes))
	}
	if rep.DeviceType.Action != plan.Create || rep.DeviceType.Definition == nil || rep.DeviceType.Definition.Name != "Fronius Wattpilot (MGW)" {
		t.Errorf("device type %+v", rep.DeviceType)
	}
	s := rep.Summary
	// 37 + 44 sessions; links for the finished ones with chip: 19 + 26; chipless: 17 + 18 with 220.24 + 348.62 kWh
	if s.Wallboxes != 2 || s.Sessions != 81 || s.Running != 1 || s.Devices != 2 || s.Links != 45 || s.NoChip != 35 {
		t.Errorf("summary %+v", s)
	}
	if diff := s.NoChipKWh - 568.86; diff > 0.01 || diff < -0.01 {
		t.Errorf("kWh %v", s.NoChipKWh)
	}
	// 7 distinct vehicles: the second wallbox finds the five of the first
	if s.Things != 7 {
		t.Errorf("%d things", s.Things)
	}
	if s.Events != 2*1+2*(45+35) {
		t.Errorf("%d events", s.Events)
	}
	w := rep.Wallboxes[0]
	if w.Device.Id != "wattpilot-91143234" || w.Device.Action != plan.Create || w.Device.State != "online" {
		t.Errorf("device %+v", w.Device)
	}
	if raw, _ := json.Marshal(w.Device.Attributes); string(raw) != `[{"key":"graph-provider/no-meter","value":"true"}]` {
		t.Errorf("attributes %s", raw)
	}
	second := 0
	for _, v := range rep.Wallboxes[1].Vehicles {
		if v.Action == plan.Exists && v.ThingId == "(planned)" {
			second++
		}
	}
	if second != 5 {
		t.Errorf("%d vehicles found from the first wallbox", second)
	}
	// every link in the plan has the margin around its session or is clipped by a neighbour; none is empty
	for _, sess := range w.Sessions {
		if sess.Vehicle != "" && sess.Action == plan.Create && (sess.From == "" || sess.Until == "" || sess.From >= sess.Until) {
			t.Errorf("session %+v", sess)
		}
	}
	// the first linked session of wallbox A
	for _, sess := range w.Sessions {
		if sess.Vehicle != "" && sess.Action == plan.Create {
			start, _ := time.Parse(time.RFC3339Nano, sess.Start)
			from, _ := time.Parse(time.RFC3339Nano, sess.From)
			if start.Sub(from) != time.Millisecond {
				t.Errorf("link starts %v before the session", start.Sub(from))
			}
			break
		}
	}
	// the first event is the counter at the time of the poll
	if first := w.Events[0]; first.Topic != "event/wattpilot-91143234/energy" || first.UnixMs != testNow.UnixMilli() || first.KWh != 951.92 {
		t.Errorf("first event %+v", first)
	}
}

func TestTimeRange(t *testing.T) {
	o := newOptions(t, bothFixtures(t), keyA)
	o.from = "2026-12-01"
	o.to = "2026-12-05"
	rep := runJSON(t, o)
	for _, s := range rep.Wallboxes[0].Sessions {
		if s.Start < "2026-12-01" || s.Start >= "2026-12-06" {
			t.Errorf("session %s outside the range", s.Start)
		}
	}
	if len(rep.Wallboxes[0].Sessions) == 0 {
		t.Error("no session in range")
	}
	o.from = "garbage"
	if err := run(context.Background(), o, &bytes.Buffer{}); err == nil {
		t.Error("expected error")
	}
}

func TestTextOutputLeadsWithWhatToCreateByHand(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), newOptions(t, bothFixtures(t), keyA), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, expected := range []string{"TO CREATE BY HAND", "not compared with the platform", "1. device type (admin only)", "senergy/time_path",
		"name         Wattpilot 91143234", "local id     wattpilot-91143234", "attribute    graph-provider/no-meter = true",
		"device type  (id of the device type with attribute wattpilot/type=wattpilot)",
		"the connector then does itself: 6 vehicle things, 19 links, 73 events; 17 sessions without chip (220.24 kWh) get no link"} {
		if !strings.Contains(text, expected) {
			t.Errorf("output lacks %q", expected)
		}
	}
	for _, detail := range []string{"event/wattpilot-91143234/energy", "MSHS161E", "3. things"} {
		if strings.Contains(text, detail) {
			t.Errorf("output without -details shows %q", detail)
		}
	}
}

func TestTextOutputWithDetails(t *testing.T) {
	o := newOptions(t, bothFixtures(t), keyA)
	o.details = true
	var out bytes.Buffer
	if err := run(context.Background(), o, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, expected := range []string{"TO CREATE BY HAND", "== device wattpilot-91143234", "event/wattpilot-91143234/energy", "senergy/time_path", "MSHS161E", "summary: 1 wallboxes, 37 sessions (1 running), 1 devices, 6 things, 19 links, 73 events to create; 17 sessions without chip, 220.24 kWh"} {
		if !strings.Contains(text, expected) {
			t.Errorf("output lacks %q", expected)
		}
	}
	if strings.Contains(text, keyA) {
		t.Error("key in output")
	}
}

func TestKeysFromFileNotFromArguments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(path, []byte(keyA+"\n"+keyB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := newOptions(t, bothFixtures(t), "")
	o.keysFile = path
	if rep := runJSON(t, o); len(rep.Wallboxes) != 2 {
		t.Errorf("%d wallboxes", len(rep.Wallboxes))
	}
	if err := run(context.Background(), newOptions(t, bothFixtures(t), ""), &bytes.Buffer{}); err == nil || strings.Contains(err.Error(), keyA) {
		t.Errorf("expected an error about the missing key, got %v", err)
	}
}

func TestExportErrorDoesNotShowTheKey(t *testing.T) {
	export := bothFixtures(t)
	export.Mode(keyA, "drop")
	err := run(context.Background(), newOptions(t, export, keyA), &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), keyA) || strings.Contains(err.Error(), "http://") {
		t.Errorf("%v", err)
	}
}

func TestExistingCorrectDeviceNeedsNothingByHand(t *testing.T) {
	repo := testexport.NewRepository(t)
	repo.DeviceTypes = append(repo.DeviceTypes, models.DeviceType{Id: "urn:infai:ses:device-type:exists", Attributes: []models.Attribute{{Key: "wattpilot/type", Value: "wattpilot"}}})
	d := repo.Register("wattpilot-91143234")
	d.DeviceTypeId = "urn:infai:ses:device-type:exists"
	d.Attributes = []models.Attribute{{Key: "graph-provider/no-meter", Value: "true"}}
	repo.Devices[d.LocalId] = d
	o := newOptions(t, bothFixtures(t), keyA)
	o.platformURL = repo.URL
	var out bytes.Buffer
	if err := run(context.Background(), o, &out); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "nothing: device type and devices exist") || strings.Contains(text, "create:") {
		t.Errorf("output:\n%s", text)
	}
}

func TestPlatformComparisonOnlyReads(t *testing.T) {
	export := bothFixtures(t)
	repo := testexport.NewRepository(t)
	dev := repo.Register("wattpilot-91143234")
	// the platform has the device type, the vehicle MSHS161E and a link of the device to it
	repo.DeviceTypes = append(repo.DeviceTypes, models.DeviceType{Id: "urn:infai:ses:device-type:exists", Attributes: []models.Attribute{{Key: "wattpilot/type", Value: "wattpilot"}}})
	repo.Things = []models.Thing{{Id: "thing-msh", Name: "MSH- S 161E", Attributes: []models.Attribute{{Key: "wattpilot/vehicle", Value: "MSHS161E"}}, DeviceLinks: []models.ThingDeviceLink{}}}
	first := runJSON(t, newOptions(t, export, keyA))
	var linkFrom, linkUntil string
	for _, s := range first.Wallboxes[0].Sessions {
		if s.Vehicle == "MSHS161E" && s.Action == plan.Create {
			linkFrom, linkUntil = s.From, s.Until
			break
		}
	}
	from, _ := time.Parse(time.RFC3339Nano, linkFrom)
	until, _ := time.Parse(time.RFC3339Nano, linkUntil)
	repo.Things[0].DeviceLinks = []models.ThingDeviceLink{{Id: "l1", DeviceId: dev.Id, From: from, Until: &until}}
	repo.Requests = nil

	o := newOptions(t, export, keyA+","+keyB)
	o.platformURL = repo.URL
	rep := runJSON(t, o)

	if methods := repo.Methods(); len(methods) != 1 || !methods["GET"] {
		t.Errorf("methods %v: the CLI must only read", methods)
	}
	if rep.DeviceType.Action != plan.Exists || rep.DeviceType.Id != "urn:infai:ses:device-type:exists" {
		t.Errorf("device type %+v", rep.DeviceType)
	}
	if rep.Wallboxes[0].Device.Action != plan.Exists || rep.Wallboxes[1].Device.Action != plan.Create {
		t.Errorf("devices %v %v", rep.Wallboxes[0].Device.Action, rep.Wallboxes[1].Device.Action)
	}
	linked := 0
	for _, s := range rep.Wallboxes[0].Sessions {
		if s.Action == plan.Exists && s.Reason == "linked" {
			linked++
		}
	}
	// wallbox B is missing on the platform: it is to be created by hand, so the plan assumes it and links its sessions
	linksB := 0
	for _, s := range rep.Wallboxes[1].Sessions {
		if s.Action == plan.Create && s.Vehicle != "" {
			linksB++
		}
	}
	if linked != 1 || linksB == 0 || rep.Summary.Links != 18+linksB {
		t.Errorf("linked %d, links of B %d, links to create %d", linked, linksB, rep.Summary.Links)
	}
	if !strings.Contains(rep.Wallboxes[1].Device.Note, "create it by hand") || !strings.Contains(rep.Wallboxes[0].Device.Note, "exists") {
		t.Errorf("notes %q, %q", rep.Wallboxes[0].Device.Note, rep.Wallboxes[1].Device.Note)
	}
	// the registered device of A lacks device type and attribute; B is to be created with the found device type
	m := rep.Manual
	if !m.Compared || m.DeviceType.Action != plan.Exists || len(m.Devices) != 2 || m.Open != 2 {
		t.Fatalf("manual %+v", m)
	}
	if a := m.Devices[0]; a.Action != actionFix || a.PlatformId != dev.Id || len(a.Problems) != 2 {
		t.Errorf("device A %+v", a)
	}
	if b := m.Devices[1]; b.Action != plan.Create || b.LocalId != "wattpilot-91142528" || b.DeviceType != "urn:infai:ses:device-type:exists" {
		t.Errorf("device B %+v", b)
	}
	for _, v := range rep.Wallboxes[0].Vehicles {
		if v.Key == "MSHS161E" && (v.Action != plan.Exists || v.ThingId != "thing-msh") {
			t.Errorf("vehicle %+v", v)
		}
	}
	// MSHS161E exists; every other vehicle of both wallboxes is counted once
	if rep.Summary.Things < 5 {
		t.Errorf("%d things", rep.Summary.Things)
	}
}

func TestPlatformRequestsCarryTheTokenInTheHeaderOnly(t *testing.T) {
	var auth, rawQuery string
	var mux = http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		auth, rawQuery = r.Header.Get("Authorization"), r.URL.RawQuery
		if strings.Contains(r.URL.Path, "local-devices") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	o := newOptions(t, bothFixtures(t), keyA)
	o.platformURL = srv.URL
	runJSON(t, o)
	if auth != "Bearer TOKEN123" || strings.Contains(rawQuery, "TOKEN123") {
		t.Errorf("auth %q query %q", auth, rawQuery)
	}
}

func TestReadOnlyTransportRefusesWrites(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { methods = append(methods, r.Method) }))
	defer srv.Close()
	client := &http.Client{Transport: readOnly{next: http.DefaultTransport}}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, _ := http.NewRequest(m, srv.URL, strings.NewReader("{}"))
		if _, err := client.Do(req); err == nil {
			t.Errorf("%s passed", m)
		}
	}
	if len(methods) != 0 {
		t.Errorf("the server saw %v", methods)
	}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(methods) != 1 || methods[0] != http.MethodGet {
		t.Errorf("methods %v", methods)
	}
}

func TestOfflineDryRunSaysTheDeviceIsAssumedCreated(t *testing.T) {
	export := bothFixtures(t)
	rep := runJSON(t, newOptions(t, export, keyA))
	if note := rep.Wallboxes[0].Device.Note; !strings.Contains(note, "assumed created by hand") {
		t.Errorf("note %q", note)
	}
	o := newOptions(t, export, keyA)
	var out bytes.Buffer
	o.details = true
	if err := run(context.Background(), o, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "device assumed created by hand") {
		t.Error("text output does not label the assumption")
	}
}

func TestCounterEventUsesTheEndOfTheRange(t *testing.T) {
	export := bothFixtures(t)
	o := newOptions(t, export, keyA)
	to := testNow.Add(-24 * time.Hour)
	o.to = to.Format(time.RFC3339)
	rep := runJSON(t, o)
	// the counter is the first event; it carries the end of the range, not the time of the run
	if got := rep.Wallboxes[0].Events[0].UnixMs; got != to.UnixMilli() {
		t.Errorf("counter at %d, want %d (-to), run at %d", got, to.UnixMilli(), testNow.UnixMilli())
	}
}
