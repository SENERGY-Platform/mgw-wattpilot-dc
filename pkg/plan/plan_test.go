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

package plan_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/internal/testexport"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/device"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/plan"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
	"github.com/SENERGY-Platform/models/go/models"
)

func fixture(t *testing.T, name string) []wattpilot.Session {
	t.Helper()
	sessions, err := wattpilot.Parse(testexport.FixtureBytes(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return sessions
}

func TestNormalizeVehicle(t *testing.T) {
	for _, c := range []struct{ a, b string }{
		{"MSH- S 161E", "MSH-S161E"},
		{"msh-s161e", "MSH-S161E"},
		{" QFT- PA 11 ", "QFT-PA-11"},
		{"MQ- CL 61E", "MQCL61E"},
	} {
		if plan.NormalizeVehicle(c.a) != plan.NormalizeVehicle(c.b) {
			t.Errorf("%q and %q differ: %q %q", c.a, c.b, plan.NormalizeVehicle(c.a), plan.NormalizeVehicle(c.b))
		}
	}
	if got := plan.NormalizeVehicle("MSH- S 161E"); got != "MSHS161E" {
		t.Errorf("got %q", got)
	}
	if plan.NormalizeVehicle(" - ") != "" {
		t.Error("only separators must give an empty key")
	}
	if plan.NormalizeVehicle("QFT- PA 11") == plan.NormalizeVehicle("QFT- PA 12") {
		t.Error("different vehicles must differ")
	}
}

// s builds a finished session by start and end in milliseconds.
func s(id string, start, end int64) wattpilot.Session {
	sessions, err := wattpilot.Parse([]byte(fmt.Sprintf(`{"data":[{"session_identifier":"1_%s","startUnix":%d,"endUnix":%d,"eto_start":1,"eto_end":2,"energy":1,"id_chip_name":"X"}]}`, id, start, end)))
	if err != nil {
		panic(err)
	}
	return sessions[0]
}

func period(t *testing.T, sessions []wattpilot.Session, i int) (int64, int64) {
	t.Helper()
	from, until, ok := plan.PlanLink(sessions, i)
	if !ok {
		t.Fatalf("no link for session %d", i)
	}
	return from.UnixMilli(), until.UnixMilli()
}

func TestPlanLinkSingleSession(t *testing.T) {
	from, until := period(t, []wattpilot.Session{s("a", 10000, 20000)}, 0)
	if from != 9999 || until != 20001 {
		t.Errorf("[%d, %d)", from, until)
	}
}

func TestPlanLinkIsClosedOverTheReadings(t *testing.T) {
	from, until := period(t, []wattpilot.Session{s("a", 10000, 20000)}, 0)
	// the readings at start and end must lie inside the half-open period
	if !(from <= 10000 && 20000 < until) {
		t.Errorf("readings outside [%d, %d)", from, until)
	}
}

func TestPlanLinkAdjacentSessions(t *testing.T) {
	for _, gap := range []int64{-5, 0, 1, 2, 3, 100} {
		sessions := []wattpilot.Session{s("a", 10000, 20000), s("b", 20000+gap, 30000+gap)}
		fromA, untilA := period(t, sessions, 0)
		fromB, untilB := period(t, sessions, 1)
		if untilA > fromB {
			t.Errorf("gap %d: links overlap [%d,%d) [%d,%d)", gap, fromA, untilA, fromB, untilB)
		}
		if gap >= 2 && (untilA != 20001 || fromB != 20000+gap-1) {
			t.Errorf("gap %d: links clipped without need [%d,%d) [%d,%d)", gap, fromA, untilA, fromB, untilB)
		}
		if gap == 1 && (untilA != 20001 || fromB != 20001) {
			t.Errorf("gap 1: boundary [%d,%d) [%d,%d)", fromA, untilA, fromB, untilB)
		}
		if gap == 0 && (untilA != 20000 || fromB != 20000) {
			t.Errorf("gap 0: boundary [%d,%d) [%d,%d)", fromA, untilA, fromB, untilB)
		}
	}
}

func TestPlanLinkBoundaryIsTheSameWhicheverSessionComesFirst(t *testing.T) {
	// the later poll sees both sessions, the earlier one only the first: the link of the first must be the same
	both := []wattpilot.Session{s("a", 10000, 20000), s("b", 20001, 30000)}
	fromAlone, untilAlone := period(t, both[:1], 0)
	fromBoth, untilBoth := period(t, both, 0)
	if untilAlone != 20001 || untilBoth != 20001 || fromAlone != fromBoth {
		t.Errorf("alone [%d,%d) together [%d,%d)", fromAlone, untilAlone, fromBoth, untilBoth)
	}
	_, untilA := period(t, both, 0)
	fromB, _ := period(t, both, 1)
	if untilA > fromB {
		t.Error("overlap")
	}
}

func TestPlanLinkRunningNeighbour(t *testing.T) {
	running := s("b", 20001, 30000)
	running.StillRunning = true
	sessions := []wattpilot.Session{s("a", 10000, 20000), running}
	if _, _, ok := plan.PlanLink(sessions, 1); ok {
		t.Error("a running session gets no link")
	}
	if _, until := period(t, sessions, 0); until != 20001 {
		t.Errorf("until %d", until)
	}
	sessions[1] = s("b", 20000, 30000)
	sessions[1].StillRunning = true
	if _, until := period(t, sessions, 0); until != 20000 {
		t.Errorf("a running session that starts right after still bounds the link, until %d", until)
	}
}

func TestPlanLinkFixturesNeverOverlap(t *testing.T) {
	for _, name := range []string{"wallbox-a", "wallbox-b"} {
		sessions := plan.Sorted(fixture(t, name))
		var lastUntil int64
		for i, session := range sessions {
			if !session.Finished() {
				continue
			}
			from, until := period(t, sessions, i)
			if from < lastUntil {
				t.Errorf("%s: link of session %d starts at %d before the previous ends at %d", name, i, from, lastUntil)
			}
			if !(from <= session.StartUnix && session.EndUnix < until) {
				t.Errorf("%s: readings of session %d outside its link", name, i)
			}
			lastUntil = until
		}
	}
}

func dev() device.Device {
	return device.Device{Id: "wattpilot-91143234", Name: "Wattpilot 91143234", DeviceTypeId: "dt", Online: true}
}

var now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func TestBuildFixtureA(t *testing.T) {
	sessions := fixture(t, "wallbox-a")
	p := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true}})
	sum := p.Summary()
	// 37 sessions: 1 running (with chip), 20 with chip of which the running one waits, 17 without chip
	if sum.Sessions != 37 || sum.Running != 1 || sum.LinksCreate != 19 || sum.NoChip != 17 {
		t.Errorf("summary %+v", sum)
	}
	if diff := sum.NoChipKWh - 220.24; diff > 0.001 || diff < -0.001 {
		t.Errorf("no chip kWh %v", sum.NoChipKWh)
	}
	// counter + 2 readings for each of 19 linked and 17 chipless sessions
	if sum.Events != 1+2*(19+17) {
		t.Errorf("%d events", sum.Events)
	}
	if sum.ThingsCreate != 6 {
		t.Errorf("%d vehicles", sum.ThingsCreate)
	}
	// the counter is the reading the running session reports
	if p.Counter == nil || p.Counter.Data.Energy.Value != 951.92 || p.Counter.Data.Energy.Time != now.UnixMilli() {
		t.Errorf("counter %+v", p.Counter)
	}
	for _, v := range p.Vehicles {
		if len(v.Attributes) != 1 || v.Attributes[0].Key != "wattpilot/vehicle" || v.Attributes[0].Value != v.Key {
			t.Errorf("vehicle %+v", v)
		}
	}
	// events are in session order, start before end
	var last int64
	for _, e := range p.Events()[1:] {
		if e.Data.Energy.Time < last {
			t.Fatalf("events out of order at %d", e.Data.Energy.Time)
		}
		last = e.Data.Energy.Time
	}
}

func TestBuildSessionWithoutChipHasNoLink(t *testing.T) {
	p := plan.Build(plan.Input{Device: dev(), Sessions: fixture(t, "wallbox-a")[:1], Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true}})
	sp := p.Sessions[0]
	if sp.Vehicle != "" || !sp.From.IsZero() || sp.Action != plan.Create || len(sp.Events) != 2 || sp.DoneKey == "" || len(p.Vehicles) != 0 {
		t.Errorf("unexpected %+v", sp)
	}
	if sp.Events[0].Data.Energy.Value != 417.78 || sp.Events[0].Data.Energy.Time != 1793597085000 ||
		sp.Events[1].Data.Energy.Value != 427.72 || sp.Events[1].Data.Energy.Time != 1793614025000 {
		t.Errorf("events %+v", sp.Events)
	}
	if sp.Events[0].Topic() != "event/wattpilot-91143234/energy" {
		t.Errorf("topic %s", sp.Events[0].Topic())
	}
}

func TestBuildRunningSessionWaits(t *testing.T) {
	sessions := fixture(t, "wallbox-a")
	p := plan.Build(plan.Input{Device: dev(), Sessions: sessions[len(sessions)-1:], Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true}})
	if sp := p.Sessions[0]; sp.Action != plan.Skip || sp.Reason != "session still running" || len(p.Vehicles) != 0 {
		t.Errorf("unexpected %+v", sp)
	}
	if len(p.Events()) != 1 {
		t.Errorf("only the counter is sent, got %d events", len(p.Events()))
	}
}

func TestBuildIdempotentAgainstExistingLinks(t *testing.T) {
	sessions := fixture(t, "wallbox-a")
	first := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true}})
	var links []plan.Link
	var things []models.Thing
	for _, v := range first.Vehicles {
		things = append(things, models.Thing{Id: "thing-" + v.Key, Attributes: v.Attributes})
	}
	for _, sp := range first.Sessions {
		if sp.Vehicle != "" && sp.Action == plan.Create {
			until := sp.Until
			links = append(links, plan.Link{From: sp.From, Until: &until})
		}
	}
	done := map[string]bool{}
	for _, sp := range first.Sessions {
		if sp.Vehicle == "" && sp.Action == plan.Create {
			done[sp.DoneKey] = true
		}
	}
	second := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Done: func(k string) bool { return done[k] },
		Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true, Links: links, Vehicles: things}})
	sum := second.Summary()
	if sum.LinksCreate != 0 || sum.ThingsCreate != 0 || sum.Events != 1 {
		t.Errorf("second plan is not empty: %+v", sum)
	}
}

func TestBuildExistingVehicleIsReused(t *testing.T) {
	sessions := fixture(t, "wallbox-a")
	things := []models.Thing{
		{Id: "z-thing", Attributes: []models.Attribute{{Key: "wattpilot/vehicle", Value: "MSHS161E"}}},
		{Id: "a-thing", Attributes: []models.Attribute{{Key: "wattpilot/vehicle", Value: "MSHS161E"}}},
		{Id: "other", Attributes: []models.Attribute{{Key: "something/else", Value: "QFTPA11"}}},
	}
	p := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true, Vehicles: things}})
	for _, v := range p.Vehicles {
		switch v.Key {
		case "MSHS161E":
			if v.Action != plan.Exists || v.ThingId != "a-thing" {
				t.Errorf("%+v", v)
			}
		case "QFTPA11":
			if v.Action != plan.Create {
				t.Errorf("an attribute of another key must not match: %+v", v)
			}
		}
	}
}

func TestBuildOverlapWithExistingLinkSkips(t *testing.T) {
	sessions := []wattpilot.Session{s("a", 10000, 20000)}
	until := time.UnixMilli(15000)
	p := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true,
		Links: []plan.Link{{From: time.UnixMilli(5000), Until: &until}}}})
	if sp := p.Sessions[0]; sp.Action != plan.Skip || len(sp.Events) != 0 || len(p.Vehicles) != 0 {
		t.Errorf("unexpected %+v", sp)
	}
	// an open link overlaps too
	p = plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true,
		Links: []plan.Link{{From: time.UnixMilli(5000)}}}})
	if p.Sessions[0].Action != plan.Skip {
		t.Error("open link must block")
	}
}

func TestBuildWaitsForDevice(t *testing.T) {
	p := plan.Build(plan.Input{Device: dev(), Sessions: fixture(t, "wallbox-a")[:3], Now: now})
	for _, sp := range p.Sessions {
		if sp.Action != plan.Skip {
			t.Errorf("unexpected %+v", sp)
		}
	}
	if len(p.Events()) != 1 || p.Counter == nil {
		t.Errorf("only the counter is sent, got %d events", len(p.Events()))
	}
}

func TestBuildLookupBeforeVehiclesAreLoaded(t *testing.T) {
	p := plan.Build(plan.Input{Device: dev(), Sessions: fixture(t, "wallbox-a"), Now: now, Snapshot: plan.Snapshot{DeviceKnown: true}})
	if !p.NeedsVehicleLookup() {
		t.Error("expected lookup")
	}
	p = plan.Build(plan.Input{Device: dev(), Sessions: fixture(t, "wallbox-a")[:1], Now: now, Snapshot: plan.Snapshot{DeviceKnown: true}})
	if p.NeedsVehicleLookup() {
		t.Error("a session without chip needs no lookup")
	}
}

func TestBuildLastCounterWithoutSessions(t *testing.T) {
	v := 123.4
	p := plan.Build(plan.Input{Device: dev(), Now: now, LastCounter: &v, Snapshot: plan.Snapshot{DeviceKnown: true}})
	if p.Counter == nil || p.Counter.Data.Energy.Value != 123.4 {
		t.Errorf("counter %+v", p.Counter)
	}
	if plan.Build(plan.Input{Device: dev(), Now: now}).Counter != nil {
		t.Error("no counter without data")
	}
}

func TestSortedDeduplicates(t *testing.T) {
	got := plan.Sorted([]wattpilot.Session{s("b", 2000, 3000), s("a", 1000, 1500), s("b", 2000, 3500)})
	if len(got) != 2 || got[0].StartUnix != 1000 || got[1].EndUnix != 3500 {
		t.Errorf("unexpected %+v", got)
	}
}

func TestVehiclesOfBothFixturesMatchAcrossWallboxes(t *testing.T) {
	keys := func(name string) map[string]bool {
		m := map[string]bool{}
		for _, session := range fixture(t, name) {
			if k := plan.NormalizeVehicle(session.ChipName); k != "" {
				m[k] = true
			}
		}
		return m
	}
	a, b := keys("wallbox-a"), keys("wallbox-b")
	shared := 0
	for k := range a {
		if b[k] {
			shared++
		}
	}
	if shared != 5 || len(a)+len(b)-shared != 7 {
		t.Errorf("shared %d, distinct %d", shared, len(a)+len(b)-shared)
	}
}

func TestBuildLeavesOutReadingsSentBefore(t *testing.T) {
	sessions := fixture(t, "wallbox-a")
	snap := plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true}
	full := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: snap})
	var first plan.SessionPlan
	for _, sp := range full.Sessions {
		if sp.Action == plan.Create && sp.Vehicle != "" {
			first = sp
			break
		}
	}
	sent := map[string]bool{first.Events[0].Key: true}
	p := plan.Build(plan.Input{Device: dev(), Sessions: sessions, Now: now, Snapshot: snap, Sent: func(k string) bool { return sent[k] }})
	for _, sp := range p.Sessions {
		if sp.Session.Identifier != first.Session.Identifier {
			continue
		}
		if sp.Action != plan.Create || len(sp.Events) != 1 || sp.Events[0].Key != first.Events[1].Key {
			t.Errorf("only the end reading is left, and the link is still planned: %+v", sp)
		}
	}
	if len(p.Events()) != len(full.Events())-1 {
		t.Errorf("%d events, want %d", len(p.Events()), len(full.Events())-1)
	}
}
