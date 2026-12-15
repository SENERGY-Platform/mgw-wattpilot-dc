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
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/connector"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/state"
	"github.com/SENERGY-Platform/models/go/models"
)

const platformA = "urn:infai:ses:device:" + devA

func linkRequests(e *env) int {
	n := 0
	for _, r := range e.repo.Requests {
		if strings.HasSuffix(r, "/device-links") {
			n++
		}
	}
	return n
}

// duplicateReadings returns the session readings that were sent more than once. The counter is skipped: it carries the time of the poll.
func duplicateReadings(e *env) []string {
	seen := map[string]int{}
	var dup []string
	for _, ev := range e.mgw.eventsOf(devA) {
		if strings.Contains(ev.Payload, fmt.Sprint(testNow.UnixMilli())) || strings.Contains(ev.Payload, fmt.Sprint(testNow.Add(15*time.Minute).UnixMilli())) {
			continue
		}
		seen[ev.Payload]++
		if seen[ev.Payload] == 2 {
			dup = append(dup, ev.Payload)
		}
	}
	return dup
}

func TestImportIsNotRecordedBeforeTheDeviceIsRegistered(t *testing.T) {
	tweak := func(o *connector.Options) {
		o.Lookback = 24 * time.Hour
		o.ImportValue = "all"
	}
	e := newEnv(t, onlyA(t), tweak)
	// the device-manager has not registered the device yet: every session waits
	e.mustPoll()
	if e.st.Imported("91143234") != "" {
		t.Fatal("import recorded although no session could be sent")
	}
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("%d events before the registration", n)
	}

	e.repo.Register(devA)
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if n := countLinks(e.repo.Snapshot(), platformA); n != 19 {
		t.Errorf("%d links after the registration", n)
	}
	if e.st.Imported("91143234") != "all" {
		t.Error("import not recorded after it was complete")
	}
	if dup := duplicateReadings(e); len(dup) != 0 {
		t.Errorf("duplicate readings %v", dup)
	}
}

func TestFailedLinkIsRetriedWithoutSendingTheReadingsAgain(t *testing.T) {
	for _, status := range []int{500, 403, 404, 409} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			e := newEnv(t, onlyA(t), nil)
			e.st, _ = state.Load(path)
			e.start(nil)
			e.repo.Register(devA)
			e.repo.LinkStatus = status
			if err := e.poll(); err == nil {
				t.Fatal("expected the failed links to be reported")
			}
			first := len(e.mgw.eventsOf(devA))
			if first != 1+2*(19+17) {
				t.Fatalf("%d events in the first poll", first)
			}

			// the retry comes after a restart: the markers come from the file
			e.st, _ = state.Load(path)
			e.start(nil)
			e.repo.LinkStatus = 0
			e.mgw.reset()
			e.clock = e.clock.Add(15 * time.Minute)
			e.mustPoll()
			if n := len(e.mgw.eventsOf(devA)); n != 1 {
				t.Errorf("%d events in the retry, want only the counter", n)
			}
			if n := countLinks(e.repo.Snapshot(), platformA); n != 19 {
				t.Errorf("%d links", n)
			}
			// the markers are dropped once the links exist
			e.mgw.reset()
			e.clock = e.clock.Add(15 * time.Minute)
			e.mustPoll()
			if n := len(e.mgw.eventsOf(devA)); n != 1 {
				t.Errorf("%d events in the third poll", n)
			}
		})
	}
}

func TestFailedEndReadingIsNotSentTwice(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	// event 1 is the counter, 2 the start reading of the first session, 3 its end reading, which fails once
	e.mgw.failEvent = 3
	if err := e.poll(); err == nil {
		t.Fatal("expected the failed reading to be reported")
	}
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if dup := duplicateReadings(e); len(dup) != 0 {
		t.Errorf("duplicate readings %v", dup)
	}
	if n := len(e.mgw.eventsOf(devA)); n != 2+(2*(19+17)-1)+1 {
		t.Errorf("%d events", n)
	}
	if n := countLinks(e.repo.Snapshot(), platformA); n != 19 {
		t.Errorf("%d links", n)
	}
}

func TestRejectedLinkIsRememberedAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, onlyA(t), nil)
	e.st, _ = state.Load(path)
	e.start(nil)
	e.repo.Register(devA)
	e.repo.RejectLinks = "a graph contains thing x and device y"
	e.mustPoll()
	requests := linkRequests(e)
	if requests == 0 {
		t.Fatal("no link was tried")
	}

	e.st, _ = state.Load(path)
	e.start(nil)
	e.mgw.reset()
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if n := linkRequests(e) - requests; n != 0 {
		t.Errorf("%d link requests after the restart", n)
	}
	if n := len(e.mgw.eventsOf(devA)); n != 1 {
		t.Errorf("%d events after the restart, want only the counter", n)
	}
}

func TestUnknownDeviceAnswerLooksTheDeviceUpAgain(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.mustPoll()
	// the device was deleted and registered again under another id; links on the old id are refused
	e.repo.Devices[devA] = models.Device{Id: "urn:infai:ses:device:new", LocalId: devA}
	e.repo.Things = nil
	e.repo.RejectLinks = "unknown device " + platformA
	e.clock = e.clock.Add(15 * time.Minute)
	if err := e.poll(); err == nil {
		t.Fatal("expected the unknown device to be reported")
	}
	e.repo.RejectLinks = ""
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if n := countLinks(e.repo.Snapshot(), "urn:infai:ses:device:new"); n != 19 {
		t.Errorf("%d links on the new device id", n)
	}
}

func TestSessionWithoutEndIsReportedOnce(t *testing.T) {
	sessions := onlyA(t)
	sessions[keyA] = append(sessions[keyA], map[string]any{
		"session_identifier": "91143234_1796000000000", "still_running": false, "id_chip_name": "",
		"startUnix": 1796000000000.0, "endUnix": nil, "eto_start": 900.0, "eto_end": nil, "energy": nil,
	})
	e := newEnv(t, sessions, nil)
	e.repo.Register(devA)
	e.mustPoll()
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if n := strings.Count(e.logs.String(), "session can not be used"); n != 1 {
		t.Errorf("%d reports, want 1", n)
	}
	if !strings.Contains(e.logs.String(), `"session":"91143234_1796000000000"`) {
		t.Error("report does not name the session")
	}
}

func TestMalformedEntryDoesNotStopThePoll(t *testing.T) {
	sessions := onlyA(t)
	sessions[keyA] = append(sessions[keyA],
		map[string]any{"session_identifier": "91143234_1", "startUnix": "yesterday", "link": "https://export.invalid/?e=" + keyA},
		map[string]any{"session_identifier": "91143234_2"},
	)
	e := newEnv(t, sessions, nil)
	e.repo.Register(devA)
	e.mustPoll()
	if n := countLinks(e.repo.Snapshot(), platformA); n != 19 {
		t.Errorf("%d links", n)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "export entry ignored") || !strings.Contains(logs, "91143234_1") || !strings.Contains(logs, "91143234_2") {
		t.Errorf("entries not logged: %s", logs)
	}
}

// infoLines returns the log lines at level INFO or above with the given message.
func infoLines(e *env, msg string) []map[string]any {
	var result []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if entry["msg"] == msg && entry["level"] != "DEBUG" {
			result = append(result, entry)
		}
	}
	return result
}

func TestUnregisteredDeviceIsReportedOnceAtInfo(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.mustPoll()
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if n := len(infoLines(e, "device not yet registered on the platform, sessions follow with a later poll")); n != 1 {
		t.Errorf("%d info reports while waiting, want 1", n)
	}
	e.repo.Register(devA)
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	if n := len(infoLines(e, "device registered on the platform")); n != 1 {
		t.Errorf("%d reports of the registration, want 1", n)
	}
}

func TestEachPollIsSummarised(t *testing.T) {
	e := newEnv(t, onlyA(t), nil)
	e.repo.Register(devA)
	e.mustPoll()
	e.clock = e.clock.Add(15 * time.Minute)
	e.mustPoll()
	lines := infoLines(e, "poll done")
	if len(lines) != 2 {
		t.Fatalf("%d summaries, want 2", len(lines))
	}
	first, second := lines[0], lines[1]
	if first["wallbox"] != "91143234" || first["links_created"] != 19.0 || first["things_created"] == 0.0 || first["readings_sent"] == 0.0 {
		t.Errorf("first summary %v", first)
	}
	if second["links_created"] != 0.0 || second["things_created"] != 0.0 || second["readings_sent"] != 0.0 || second["counter_sent"] != true {
		t.Errorf("second summary %v", second)
	}
}
