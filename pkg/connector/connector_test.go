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

package connector_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-dc-lib-go/pkg/mgw"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/internal/testexport"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/connector"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/platform"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/state"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
	"github.com/SENERGY-Platform/models/go/models"
)

const (
	keyA = "KEYAAAAAAAAAAAAAAAAAAAA"
	keyB = "KEYBBBBBBBBBBBBBBBBBBBB"
	devA = "wattpilot-91143234"
	devB = "wattpilot-91142528"
)

// testNow lies after the last session of both fixtures
var testNow = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

type sentEvent struct {
	Device, Service, Payload string
}

type fakeMgw struct {
	mux     sync.Mutex
	infos   []mgw.DeviceInfo
	events  []sentEvent
	errors  []string
	failSet bool
	// failEvent makes the n-th event (counted from 1 over the lifetime) fail once, if not 0
	failEvent int
	sentCount int
}

func (f *fakeMgw) SetDevice(d connector.Device) error {
	f.mux.Lock()
	defer f.mux.Unlock()
	if f.failSet {
		return errors.New("broker down")
	}
	f.infos = append(f.infos, d.GetInfo())
	return nil
}

func (f *fakeMgw) MarshalAndSendEvent(deviceId, serviceId string, value interface{}) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f.mux.Lock()
	defer f.mux.Unlock()
	f.sentCount++
	if f.failEvent != 0 && f.sentCount == f.failEvent {
		f.failEvent = 0
		return errors.New("broker down")
	}
	f.events = append(f.events, sentEvent{deviceId, serviceId, string(raw)})
	return nil
}

func (f *fakeMgw) SendDeviceError(deviceId, message string) {
	f.mux.Lock()
	defer f.mux.Unlock()
	f.errors = append(f.errors, deviceId+": "+message)
}

func (f *fakeMgw) eventsOf(device string) []sentEvent {
	f.mux.Lock()
	defer f.mux.Unlock()
	var result []sentEvent
	for _, e := range f.events {
		if e.Device == device {
			result = append(result, e)
		}
	}
	return result
}

func (f *fakeMgw) reset() {
	f.mux.Lock()
	defer f.mux.Unlock()
	f.events, f.errors = nil, nil
}

type env struct {
	t      *testing.T
	export *testexport.Export
	repo   *testexport.Repository
	mgw    *fakeMgw
	conn   *connector.Connector
	logs   *bytes.Buffer
	keys   []string
	st     *state.State
	client *platform.Client
	clock  time.Time
}

func newEnv(t *testing.T, sessions map[string][]map[string]any, tweak func(*connector.Options)) *env {
	t.Helper()
	e := &env{t: t, mgw: &fakeMgw{}, clock: testNow}
	e.export = testexport.NewExport(t, sessions)
	e.repo = testexport.NewRepository(t)
	e.client = platform.New(e.repo.URL)
	for k := range sessions {
		e.keys = append(e.keys, k)
	}
	slices.Sort(e.keys)
	e.st, _ = state.Load("")
	e.start(tweak)
	return e
}

func (e *env) start(tweak func(*connector.Options)) {
	e.logs = &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(&lockedWriter{b: e.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	opts := connector.Options{
		IdPrefix:       "wattpilot-",
		Interval:       15 * time.Minute,
		Lookback:       400 * 24 * time.Hour,
		ImportChunk:    30 * 24 * time.Hour,
		ImportMaxEmpty: 3,
		Now:            func() time.Time { return e.clock },
	}
	if tweak != nil {
		tweak(&opts)
	}
	e.conn = connector.New(wattpilot.New(e.export.Endpoint()).WithLogger(logger), e.client, e.client, devicetype.Protocol{Id: "p", SegmentId: "s"}, e.keys, opts, e.st, logger)
	e.conn.SetMgw(e.mgw)
	e.t.Cleanup(func() { e.noKeyLeaked() })
}

type lockedWriter struct {
	mux sync.Mutex
	b   *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mux.Lock()
	defer w.mux.Unlock()
	return w.b.Write(p)
}

// noKeyLeaked checks that no export key shows up in logs, device errors, events or announced devices.
func (e *env) noKeyLeaked() {
	e.t.Helper()
	e.mgw.mux.Lock()
	defer e.mgw.mux.Unlock()
	haystack := e.logs.String() + strings.Join(e.mgw.errors, "\n")
	for _, ev := range e.mgw.events {
		haystack += ev.Payload + ev.Device
	}
	for _, i := range e.mgw.infos {
		raw, _ := json.Marshal(i)
		haystack += string(raw)
	}
	for _, key := range []string{keyA, keyB} {
		if strings.Contains(haystack, key) {
			e.t.Errorf("export key %s... found in logs, errors or events", key[:6])
		}
	}
	if strings.Contains(haystack, "export.invalid") {
		e.t.Error("link of the export found in logs, errors or events")
	}
}

func (e *env) poll() error {
	e.t.Helper()
	return e.conn.Poll(context.Background())
}

func (e *env) mustPoll() {
	e.t.Helper()
	if err := e.poll(); err != nil {
		e.t.Fatal(err)
	}
}

func fixtures(t *testing.T) map[string][]map[string]any {
	return map[string][]map[string]any{keyA: testexport.Fixture(t, "wallbox-a"), keyB: testexport.Fixture(t, "wallbox-b")}
}

func onlyA(t *testing.T) map[string][]map[string]any {
	return map[string][]map[string]any{keyA: testexport.Fixture(t, "wallbox-a")}
}

func thingsByKey(things []models.Thing) map[string][]models.Thing {
	m := map[string][]models.Thing{}
	for _, th := range things {
		for _, a := range th.Attributes {
			if a.Key == "wattpilot/vehicle" {
				m[a.Value] = append(m[a.Value], th)
			}
		}
	}
	return m
}

func countLinks(things []models.Thing, device string) int {
	n := 0
	for _, th := range things {
		for _, l := range th.DeviceLinks {
			if l.DeviceId == device {
				n++
			}
		}
	}
	return n
}

func TestFirstPollOneWallbox(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.mustPoll()

	// one device, announced with the attribute that keeps it out of the graph as a meter
	if len(e.mgw.infos) != 1 {
		t.Fatalf("%d announcements", len(e.mgw.infos))
	}
	info := e.mgw.infos[0]
	if info.Id != devA || info.Name != "Wattpilot 91143234" || info.State != mgw.Online || info.DeviceType != "urn:infai:ses:device-type:test" ||
		len(info.Attributes) != 1 || info.Attributes[0] != (mgw.Attribute{Key: "graph-provider/no-meter", Value: "true"}) {
		t.Errorf("device %+v", info)
	}
	if len(e.repo.DeviceTypes) != 1 || e.repo.DeviceTypes[0].Attributes[0].Key != "wattpilot/type" {
		t.Errorf("device types %+v", e.repo.DeviceTypes)
	}
	// things: 6 vehicles with the normalized key as attribute, named like the chip
	things := e.repo.Snapshot()
	byKey := thingsByKey(things)
	if len(things) != 6 || len(byKey) != 6 {
		t.Fatalf("%d things", len(things))
	}
	for key, ts := range byKey {
		if len(ts) != 1 || ts[0].Kind != "" || ts[0].Name == "" || plainName(ts[0].Name) != key {
			t.Errorf("thing %s: %+v", key, ts)
		}
	}
	// 19 links, one per finished session with chip
	if n := countLinks(things, "urn:infai:ses:device:"+devA); n != 19 {
		t.Errorf("%d links", n)
	}
	// events: counter, then two readings per linked or chipless session
	events := e.mgw.eventsOf(devA)
	if len(events) != 1+2*(19+17) {
		t.Errorf("%d events", len(events))
	}
	if events[0].Service != "energy" || events[0].Payload != fmt.Sprintf(`{"energy":{"value":951.92,"time":%d}}`, testNow.UnixMilli()) {
		t.Errorf("counter event %+v", events[0])
	}
	if events[1].Payload != `{"energy":{"value":427.72,"time":1793614025000}}` && events[1].Payload != `{"energy":{"value":417.78,"time":1793597085000}}` {
		t.Errorf("first session reading %+v", events[1])
	}
	for _, ev := range events {
		var p struct {
			Energy struct {
				Value float64 `json:"value"`
				Time  int64   `json:"time"`
			} `json:"energy"`
		}
		if err := json.Unmarshal([]byte(ev.Payload), &p); err != nil || p.Energy.Time == 0 || strings.Contains(ev.Payload, "\"time\":\"") {
			t.Errorf("payload %s", ev.Payload)
		}
	}
	// the Wattpilot export was only asked for sessions, with GET on direct_json
	for _, r := range e.export.Requests {
		if !strings.HasPrefix(r, "GET /api/v1/direct_json ") {
			t.Errorf("request %s", r)
		}
	}
}

func plainName(name string) string {
	return strings.NewReplacer(" ", "", "-", "").Replace(strings.ToUpper(name))
}

func TestSecondPollSendsOnlyTheCounter(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.mustPoll()
	things := e.repo.Snapshot()
	e.mgw.reset()
	requests := len(e.repo.Requests)
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()

	if len(e.mgw.infos) != 1 {
		t.Errorf("device announced again: %d announcements", len(e.mgw.infos))
	}
	events := e.mgw.eventsOf(devA)
	if len(events) != 1 || !strings.Contains(events[0].Payload, fmt.Sprint(e.clock.UnixMilli())) {
		t.Errorf("events %+v", events)
	}
	after := e.repo.Snapshot()
	if len(after) != len(things) || countLinks(after, "urn:infai:ses:device:"+devA) != 19 {
		t.Error("things or links changed")
	}
	for _, r := range e.repo.Requests[requests:] {
		if strings.HasPrefix(r, "POST") {
			t.Errorf("unexpected write %s", r)
		}
	}
}

func TestRestartWithoutLinksStateResendsOnlyReadingsOfSessionsWithoutChip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, onlyA(t), nil)
	e.st, _ = state.Load(path)
	e.start(nil)
	e.repo.Register(devA)
	e.mustPoll()

	// restart with the state file: nothing is sent again but the counter
	e.st, _ = state.Load(path)
	e.start(nil)
	e.mgw.reset()
	e.mustPoll()
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("with state: %d events", n)
	}

	// restart without it: the 17 sessions without chip have no marker on the platform, their readings are sent again,
	// but no thing and no link is created twice
	things := len(e.repo.Snapshot())
	e.st, _ = state.Load("")
	e.start(nil)
	e.mgw.reset()
	e.mustPoll()
	if n := len(e.mgw.eventsOf(devA)); n != 1+2*17 {
		t.Errorf("without state: %d events", n)
	}
	if len(e.repo.Snapshot()) != things || countLinks(e.repo.Snapshot(), "urn:infai:ses:device:"+devA) != 19 {
		t.Error("things or links duplicated")
	}
}

func TestDeviceNotRegisteredYetWaits(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.mustPoll()
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("%d events before the platform knows the device", n)
	}
	if len(e.repo.Snapshot()) != 0 {
		t.Error("things created for a device the platform does not know")
	}
	e.repo.Register(devA)
	e.mustPoll()
	if n := len(e.mgw.eventsOf(devA)); n != 1+1+2*(19+17) {
		t.Errorf("%d events after registration", n)
	}
	if countLinks(e.repo.Snapshot(), "urn:infai:ses:device:"+devA) != 19 {
		t.Error("links missing")
	}
}

func TestTwoWallboxesShareVehicles(t *testing.T) {
	e := newEnv(t, fixtures(t), nil)
	e.repo.Register(devA)
	e.repo.Register(devB)
	e.mustPoll()

	things := e.repo.Snapshot()
	byKey := thingsByKey(things)
	if len(things) != 7 || len(byKey) != 7 {
		t.Fatalf("%d things, %d keys: a vehicle must be one thing for both wallboxes", len(things), len(byKey))
	}
	for key, ts := range byKey {
		if len(ts) != 1 {
			t.Errorf("%s: %d things", key, len(ts))
		}
	}
	if a, b := countLinks(things, "urn:infai:ses:device:"+devA), countLinks(things, "urn:infai:ses:device:"+devB); a != 19 || b != 26 {
		t.Errorf("links a=%d b=%d", a, b)
	}
	// a vehicle that charged at both wallboxes holds links to both devices
	shared := byKey["MSHS161E"][0]
	devices := map[string]bool{}
	for _, l := range shared.DeviceLinks {
		devices[l.DeviceId] = true
	}
	if len(devices) != 2 {
		t.Errorf("shared vehicle is linked to %d devices", len(devices))
	}
	if len(e.repo.DeviceTypes) != 1 {
		t.Errorf("%d device types", len(e.repo.DeviceTypes))
	}
	if len(e.mgw.infos) != 2 || len(e.mgw.eventsOf(devA)) != 73 || len(e.mgw.eventsOf(devB)) != 1+2*(26+18) {
		t.Errorf("%d devices, %d + %d events", len(e.mgw.infos), len(e.mgw.eventsOf(devA)), len(e.mgw.eventsOf(devB)))
	}
	// no two links of one device overlap
	for _, dev := range []string{devA, devB} {
		var links []models.ThingDeviceLink
		for _, th := range things {
			for _, l := range th.DeviceLinks {
				if l.DeviceId == "urn:infai:ses:device:"+dev {
					links = append(links, l)
				}
			}
		}
		for i := range links {
			for j := range links[:i] {
				if links[i].Overlaps(links[j]) {
					t.Errorf("%s: links overlap", dev)
				}
			}
		}
	}
}

func TestNoDuplicateThingWhenTheListLagsBehind(t *testing.T) {
	e := newEnv(t, fixtures(t), nil)
	e.repo.Register(devA)
	e.repo.Register(devB)
	// the list of things does not show what the first wallbox creates in this poll
	e.repo.Freeze()
	e.mustPoll()
	byKey := thingsByKey(e.repo.Snapshot())
	if len(byKey) != 7 {
		t.Fatalf("%d vehicles", len(byKey))
	}
	for key, ts := range byKey {
		if len(ts) != 1 {
			t.Errorf("%s: %d things", key, len(ts))
		}
	}
}

func syntheticSession(serial string, start, end int64, chip string) map[string]any {
	return map[string]any{
		"session_identifier": fmt.Sprintf("%s_%d", serial, start/1000), "still_running": false, "id_chip_name": chip,
		"startUnix": float64(start), "endUnix": float64(end), "energy": 10.0, "eto_start": 100.0, "eto_end": 110.0,
	}
}

func TestOneVehicleAtTwoWallboxesAtTheSameTime(t *testing.T) {
	start := testNow.Add(-5 * time.Hour).UnixMilli()
	end := testNow.Add(-3 * time.Hour).UnixMilli()
	e := newEnv(t, map[string][]map[string]any{
		keyA: {syntheticSession("1111", start, end, "AB- 1")},
		keyB: {syntheticSession("2222", start+1000, end+1000, "ab 1")},
	}, nil)
	e.repo.Register("wattpilot-1111")
	e.repo.Register("wattpilot-2222")
	e.mustPoll()
	things := e.repo.Snapshot()
	if len(things) != 1 || len(things[0].DeviceLinks) != 2 || things[0].DeviceLinks[0].DeviceId == things[0].DeviceLinks[1].DeviceId {
		t.Errorf("%+v", things)
	}
	if things[0].Name != "AB- 1" {
		t.Errorf("name %q", things[0].Name)
	}
}

func TestPlatformRefusesLinkIsLoggedAndSkipped(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.repo.RejectLinks = "a graph contains thing x and device y"
	if err := e.poll(); err != nil {
		t.Fatalf("a rejected link is not an error: %v", err)
	}
	if !strings.Contains(e.logs.String(), "platform rejected the link") {
		t.Error("rejection not logged")
	}
	rejected := 0
	for _, r := range e.repo.Requests {
		if strings.HasSuffix(r, "/device-links") {
			rejected++
		}
	}
	e.mgw.reset()
	e.mustPoll()
	again := 0
	for _, r := range e.repo.Requests {
		if strings.HasSuffix(r, "/device-links") {
			again++
		}
	}
	if again != rejected {
		t.Errorf("rejected links were tried again: %d requests, then %d", rejected, again)
	}
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("readings sent again: %d events", n)
	}
}

func TestOverlapAnswerIsLoggedSkippedAndRemembered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, onlyA(t), nil)
	e.st, _ = state.Load(path)
	e.start(nil)
	dev := e.repo.Register(devA)
	// the list shows no links, but the platform holds one that overlaps the first session with chip
	e.repo.Freeze()
	thing, err := e.client.CreateThing(context.Background(), models.Thing{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	first := testexport.Fixture(t, "wallbox-a")
	var chipStart, chipEnd int64
	var identifier string
	for _, s := range first {
		if s["id_chip_name"] != "" {
			chipStart, chipEnd, identifier = int64(s["startUnix"].(float64)), int64(s["endUnix"].(float64)), s["session_identifier"].(string)
			break
		}
	}
	until := time.UnixMilli(chipEnd - 1000)
	if err = e.client.AddDeviceLink(context.Background(), thing.Id, platform.DeviceLink{DeviceId: dev.Id, From: time.UnixMilli(chipStart - 60000), Until: &until}); err != nil {
		t.Fatal(err)
	}
	if err = e.poll(); err != nil {
		t.Fatalf("an overlap is not an error: %v", err)
	}
	if !strings.Contains(e.logs.String(), "overlapping") {
		t.Error("overlap not logged")
	}
	state2, _ := state.Load(path)
	if !state2.IsDone(devA + "/" + identifier) {
		t.Error("the rejected session is not remembered")
	}
	if n := countLinks(e.repo.Snapshot(), dev.Id); n != 1+18 {
		t.Errorf("%d links", n)
	}
}

func TestLinksAreIdempotentWithoutAnyState(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.mustPoll()
	before := e.repo.Snapshot()
	e.st, _ = state.Load("")
	e.start(nil)
	e.mustPoll()
	after := e.repo.Snapshot()
	if len(before) != len(after) || countLinks(after, "urn:infai:ses:device:"+devA) != 19 {
		t.Errorf("things %d -> %d, links %d", len(before), len(after), countLinks(after, "urn:infai:ses:device:"+devA))
	}
}

func TestOneWallboxFailsTheOtherContinues(t *testing.T) {
	e := newEnv(t, fixtures(t), nil)
	e.repo.Register(devA)
	e.repo.Register(devB)
	e.mustPoll()
	e.mgw.reset()
	infos := len(e.mgw.infos)

	e.export.Mode(keyB, "drop")
	e.clock = e.clock.Add(15 * time.Minute)
	err := e.poll()
	if err == nil || !strings.Contains(err.Error(), "91142528") || strings.Contains(err.Error(), "91143234") {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(err.Error(), keyB) || strings.Contains(err.Error(), "http://") {
		t.Errorf("error leaks: %v", err)
	}
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("wallbox A: %d events", n)
	}
	if len(e.mgw.infos) != infos+1 || e.mgw.infos[infos].Id != devB || e.mgw.infos[infos].State != mgw.Offline {
		t.Errorf("announcements %+v", e.mgw.infos[infos:])
	}
	if len(e.mgw.errors) != 1 || !strings.HasPrefix(e.mgw.errors[0], devB+": ") {
		t.Errorf("device errors %v", e.mgw.errors)
	}
	for _, i := range e.mgw.infos[infos:] {
		if i.Id == devA {
			t.Error("wallbox A was touched")
		}
	}

	// a second failure does not announce the same state again
	e.clock = e.clock.Add(15 * time.Minute)
	_ = e.poll()
	if len(e.mgw.infos) != infos+1 {
		t.Error("offline state announced twice")
	}

	e.export.Mode(keyB, "")
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if last := e.mgw.infos[len(e.mgw.infos)-1]; last.Id != devB || last.State != mgw.Online {
		t.Errorf("wallbox B not online again: %+v", last)
	}
}

func TestStatusErrorOfExportIsReported(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.mustPoll()
	e.export.Mode(keyA, "status")
	err := e.poll()
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("%v", err)
	}
	if len(e.mgw.errors) != 1 || !strings.Contains(e.mgw.errors[0], "status 500") {
		t.Errorf("%v", e.mgw.errors)
	}
}

func TestWallboxWithoutSessionHasNoDeviceYet(t *testing.T) {
	e := newEnv(t, map[string][]map[string]any{keyA: {}}, nil)
	e.mustPoll()
	if len(e.mgw.infos) != 0 || len(e.mgw.events) != 0 {
		t.Error("nothing can be named without a session")
	}
	// the serial is found in a session older than the lookback
	old := syntheticSession("5555", testNow.Add(-200*24*time.Hour).UnixMilli(), testNow.Add(-200*24*time.Hour+time.Hour).UnixMilli(), "")
	e.export.Set(keyA, []map[string]any{old})
	e.st, _ = state.Load("")
	e.start(func(o *connector.Options) { o.Lookback = 7 * 24 * time.Hour })
	e.mustPoll()
	if len(e.mgw.infos) != 1 || e.mgw.infos[0].Id != "wattpilot-5555" {
		t.Errorf("devices %+v", e.mgw.infos)
	}
	// the counter is known, the old session is not planned again
	if events := e.mgw.eventsOf("wattpilot-5555"); len(events) != 1 {
		t.Errorf("%d events", len(events))
	}
}

func TestPollDueSchedulesPerWallbox(t *testing.T) {
	e := newEnv(t, fixtures(t), nil)
	e.repo.Register(devA)
	e.repo.Register(devB)
	ctx := context.Background()
	if wait := e.conn.PollDueForTest(ctx, 15*time.Minute); wait != 15*time.Minute {
		t.Errorf("wait %v", wait)
	}
	if e.export.Count(keyA) != 1 || e.export.Count(keyB) != 1 {
		t.Fatal("both wallboxes must be polled first")
	}
	e.export.Mode(keyB, "drop")
	e.clock = e.clock.Add(15 * time.Minute)
	e.conn.PollDueForTest(ctx, 15*time.Minute)
	countB := e.export.Count(keyB) // the HTTP client repeats a request on a dropped connection, so more than one
	if e.export.Count(keyA) != 2 || countB < 2 {
		t.Fatalf("a=%d b=%d", e.export.Count(keyA), countB)
	}
	// B failed: it waits twice the interval, A keeps its interval
	e.clock = e.clock.Add(15 * time.Minute)
	e.conn.PollDueForTest(ctx, 15*time.Minute)
	if e.export.Count(keyA) != 3 || e.export.Count(keyB) != countB {
		t.Errorf("a=%d b=%d", e.export.Count(keyA), e.export.Count(keyB))
	}
	e.clock = e.clock.Add(15 * time.Minute)
	e.conn.PollDueForTest(ctx, 15*time.Minute)
	if e.export.Count(keyA) != 4 || e.export.Count(keyB) <= countB {
		t.Errorf("a=%d b=%d", e.export.Count(keyA), e.export.Count(keyB))
	}
	// the warning names the wallbox, not the key
	if !strings.Contains(e.logs.String(), "next_poll_in") || !strings.Contains(e.logs.String(), "91142528") {
		t.Error("failure not logged")
	}
}

func TestImportReadsTheWholeHistoryOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	tweak := func(o *connector.Options) {
		o.Lookback = 24 * time.Hour
		o.ImportValue = "all"
	}
	e := newEnv(t, onlyA(t), tweak)
	e.st, _ = state.Load(path)
	e.start(tweak)
	e.repo.Register(devA)
	e.mustPoll()

	// regular window, two chunks with the sessions (2 Nov to 11 Dec), then three empty chunks
	if n := e.export.Count(keyA); n != 1+2+3 {
		t.Errorf("%d requests", n)
	}
	if n := countLinks(e.repo.Snapshot(), "urn:infai:ses:device:"+devA); n != 19 {
		t.Errorf("%d links", n)
	}
	if n := len(e.mgw.eventsOf(devA)); n != 1+2*(19+17) {
		t.Errorf("%d events", n)
	}
	done, _ := state.Load(path)
	if done.Imported("91143234") != "all" {
		t.Error("import not recorded")
	}

	// next poll and next start: no walk through the history again, nothing sent twice
	e.mgw.reset()
	e.clock = e.clock.Add(time.Hour)
	e.mustPoll()
	e.st = done
	e.start(tweak)
	e.mustPoll()
	if n := e.export.Count(keyA); n != 6+1+1 {
		t.Errorf("%d requests after the import", n)
	}
	if n := len(e.mgw.eventsOf(devA)); n != 2 {
		t.Errorf("%d events after the import", n)
	}
	if n := countLinks(e.repo.Snapshot(), "urn:infai:ses:device:"+devA); n != 19 {
		t.Errorf("%d links", n)
	}

	// another setting starts another import, which finds everything done
	other := func(o *connector.Options) {
		o.Lookback = 24 * time.Hour
		o.ImportValue = "2026-11-01"
		o.ImportStart = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	}
	e.start(other)
	e.mgw.reset()
	e.mustPoll()
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("repeated import sent %d events", n)
	}
	if n := countLinks(e.repo.Snapshot(), "urn:infai:ses:device:"+devA); n != 19 {
		t.Errorf("%d links", n)
	}
}

func TestImportFailureIsRetriedAndNotRecorded(t *testing.T) {
	tweak := func(o *connector.Options) {
		o.Lookback = 24 * time.Hour
		o.ImportValue = "all"
	}
	e := newEnv(t, onlyA(t), tweak)
	e.repo.Register(devA)
	e.repo.FailThings = true
	if err := e.poll(); err == nil {
		t.Fatal("expected error")
	}
	if e.st.Imported("91143234") != "" {
		t.Error("incomplete import recorded")
	}
	e.repo.FailThings = false
	e.mustPoll()
	if e.st.Imported("91143234") != "all" {
		t.Error("completed import not recorded")
	}
	if n := countLinks(e.repo.Snapshot(), "urn:infai:ses:device:"+devA); n != 19 {
		t.Errorf("%d links", n)
	}
}

func TestSessionsAreReadsOnlyOnTheExport(t *testing.T) {
	e := newEnv(t, fixtures(t), nil)
	e.repo.Register(devA)
	e.repo.Register(devB)
	e.mustPoll()
	for _, r := range e.export.Requests {
		if !strings.HasPrefix(r, "GET /api/v1/direct_json e=KEY&") || strings.Contains(r, "get_status") {
			t.Errorf("request %s", r)
		}
	}
}
