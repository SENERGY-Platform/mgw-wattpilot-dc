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

// Package plan decides what the connector sends to the platform for the sessions of one wallbox, without sending anything.
//
// The connector executes the plan, the CLI prints it. Both therefore show and do the same, and the plan
// can be checked against the platform state by reading only.
package plan

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/device"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
	"github.com/SENERGY-Platform/models/go/models"
)

type Action string

const (
	// Create: the item does not exist and is sent or created.
	Create Action = "create"
	// Exists: the item is already there or was handled before, nothing is sent.
	Exists Action = "exists"
	// Skip: the item is not sent now; the reason says why.
	Skip Action = "skip"
	// Lookup: the vehicle things are not loaded yet, see Plan.NeedsVehicleLookup.
	Lookup Action = "lookup"
)

// Reasons of skipped sessions that other code reacts to.
const (
	ReasonRunning       = "session still running"
	ReasonNoEnd         = "session without end"
	ReasonNoPeriod      = "no period left for a link"
	ReasonDeviceUnknown = "device not registered on the platform yet"
)

// Margin widens a link around its session, so the readings at the start and at the end of the session lie inside
// the half-open period [from, until) of the link.
const Margin = time.Millisecond

// VehicleAttribute is the attribute that identifies the thing of a vehicle.
const VehicleAttribute = devicetype.AttrVehicle

// Link is an existing link of the wallbox device to any thing.
type Link struct {
	From  time.Time
	Until *time.Time
}

func (l Link) overlaps(from, until time.Time) bool {
	return (l.Until == nil || from.Before(*l.Until)) && l.From.Before(until)
}

// Snapshot is what the platform already holds. Its zero value is a platform on which the wallbox device
// is not registered yet.
type Snapshot struct {
	// DeviceKnown is true once the platform registered the wallbox device. Before that, readings would get lost
	// and links can not be created, so sessions wait.
	DeviceKnown bool
	// Links are the links of the wallbox device, to any thing
	Links []Link
	// VehiclesLoaded is true if Vehicles lists all things; without it the vehicle actions are Lookup
	VehiclesLoaded bool
	Vehicles       []models.Thing
}

type Input struct {
	Device   device.Device
	Sessions []wattpilot.Session
	Now      time.Time
	// LastCounter is the counter of an earlier poll, sent as current reading if the sessions give none
	LastCounter *float64
	Snapshot    Snapshot
	// Done tells which sessions were handled before, see DoneKey; may be nil
	Done func(key string) bool
	// Sent tells which readings were sent before, see Event.Key; may be nil. They are left out of the plan,
	// so a retry after a failed link sends nothing twice.
	Sent func(key string) bool
}

// EventKey identifies the i-th reading of a session in the state file.
func EventKey(doneKey string, i int) string { return fmt.Sprintf("%s#%d", doneKey, i) }

// DoneKey identifies a session in the state file.
func DoneKey(deviceId string, s wattpilot.Session) string {
	id := s.Identifier
	if id == "" {
		id = "start-" + time.UnixMilli(s.StartUnix).UTC().Format(time.RFC3339Nano)
	}
	return deviceId + "/" + id
}

// Event is one message on event/<device>/<service>.
type Event struct {
	// Key identifies the reading of a session in the state file, empty for the counter
	Key      string
	DeviceId string
	Service  string
	Data     devicetype.Event
}

func (e Event) Topic() string { return "event/" + e.DeviceId + "/" + e.Service }

func (e Event) Time() time.Time { return time.UnixMilli(e.Data.Energy.Time).UTC() }

// Vehicle is a consumer thing for a vehicle.
type Vehicle struct {
	// Key is the normalized chip name
	Key        string
	Name       string
	Attributes []models.Attribute
	Action     Action
	// ThingId is set if the thing exists
	ThingId string
}

// SessionPlan is what happens for one session.
type SessionPlan struct {
	Session wattpilot.Session
	// Vehicle is the key of the vehicle, empty for a session without chip name
	Vehicle string
	// From and Until are the period of the link; zero for a session without link
	From, Until time.Time
	Action      Action
	Reason      string
	// Events are the readings at the start and end of the session, in the order they are sent
	Events []Event
	// DoneKey is the key under which the state records the session: after the readings of a session without chip
	// name were sent, or if the platform rejected the link of a session for good. Linked sessions need no record, their link is the marker.
	DoneKey string
}

type Plan struct {
	Device device.Device
	// Counter is the reading of the current counter at the time of the poll
	Counter  *Event
	Vehicles []Vehicle
	Sessions []SessionPlan
}

// NeedsVehicleLookup reports that vehicle things must be loaded and the plan built again.
func (p Plan) NeedsVehicleLookup() bool {
	return slices.ContainsFunc(p.Vehicles, func(v Vehicle) bool { return v.Action == Lookup })
}

// Events lists all events in the order they are sent: the counter, then the readings of each session by start.
func (p Plan) Events() []Event {
	var events []Event
	if p.Counter != nil {
		events = append(events, *p.Counter)
	}
	for _, s := range p.Sessions {
		if s.Action == Create {
			events = append(events, s.Events...)
		}
	}
	return events
}

type Summary struct {
	Sessions       int
	Running        int
	Devices        int
	ThingsCreate   int
	LinksCreate    int
	Events         int
	NoChip         int
	NoChipKWh      float64
	SessionsCreate int
}

func (p Plan) Summary() Summary {
	sum := Summary{Sessions: len(p.Sessions), Devices: 1, Events: len(p.Events())}
	for _, v := range p.Vehicles {
		if v.Action == Create {
			sum.ThingsCreate++
		}
	}
	for _, s := range p.Sessions {
		if s.Session.StillRunning {
			sum.Running++
		}
		if s.Vehicle == "" && s.Session.Finished() {
			sum.NoChip++
			sum.NoChipKWh += s.Session.Energy
		}
		if s.Action == Create {
			sum.SessionsCreate++
			if s.Vehicle != "" {
				sum.LinksCreate++
			}
		}
	}
	return sum
}

// NormalizeVehicle turns the chip name of a session into the key of the vehicle: upper case, without
// white space and hyphens. The wallbox export writes the same vehicle in different forms
// ("MSH- S 161E" and "MSH-S161E"), the key makes them one.
func NormalizeVehicle(chipName string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' {
			return -1
		}
		return unicode.ToUpper(r)
	}, chipName)
}

// PlanLink returns the period of the device link of sessions[i], which must be sorted by start.
//
// The period is [start-1ms, end+1ms). Where the margin reaches into the neighbouring session, which happens
// if the sessions are less than 2ms apart, the period ends or starts at the boundary between them, so the
// links of two sessions never overlap. The boundary is the same whichever of the two sessions is linked first,
// which keeps a later poll from computing another start for a link that already exists.
// ok is false if the session is not finished or nothing is left of the period.
func PlanLink(sessions []wattpilot.Session, i int) (from, until time.Time, ok bool) {
	s := sessions[i]
	if !s.Finished() {
		return from, until, false
	}
	m := Margin.Milliseconds()
	fromMs := s.StartUnix - m
	untilMs := s.EndUnix + m
	if i > 0 {
		if prev := sessions[i-1]; prev.Finished() && s.StartUnix-prev.EndUnix < 2*m {
			fromMs = min(prev.EndUnix+m, s.StartUnix)
		}
	}
	if i+1 < len(sessions) {
		// a running neighbour has no end, but its start still bounds this period
		if next := sessions[i+1]; next.StartUnix-s.EndUnix < 2*m {
			untilMs = min(s.EndUnix+m, next.StartUnix)
		}
	}
	if untilMs <= fromMs {
		return from, until, false
	}
	return time.UnixMilli(fromMs).UTC(), time.UnixMilli(untilMs).UTC(), true
}

// Counter returns the current counter of the wallbox: the end reading of the latest session, or for a running
// session the latest reading it reports, which is its start reading as long as it reports no end reading.
// sessions must be sorted by start.
func Counter(sessions []wattpilot.Session) (float64, bool) {
	if len(sessions) == 0 {
		return 0, false
	}
	last := sessions[len(sessions)-1]
	if last.EtoEnd > 0 && last.EtoEnd >= last.EtoStart {
		return last.EtoEnd, true
	}
	return last.EtoStart, last.EtoStart > 0
}

// Sorted returns the sessions by start, without duplicates (by identifier; the later entry wins).
func Sorted(sessions []wattpilot.Session) []wattpilot.Session {
	byKey := map[string]wattpilot.Session{}
	order := []string{}
	for _, s := range sessions {
		k := DoneKey("", s)
		if _, ok := byKey[k]; !ok {
			order = append(order, k)
		}
		byKey[k] = s
	}
	result := make([]wattpilot.Session, 0, len(order))
	for _, k := range order {
		result = append(result, byKey[k])
	}
	slices.SortStableFunc(result, func(a, b wattpilot.Session) int {
		switch {
		case a.StartUnix < b.StartUnix:
			return -1
		case a.StartUnix > b.StartUnix:
			return 1
		}
		return strings.Compare(a.Identifier, b.Identifier)
	})
	return result
}

// Build plans the sends for the sessions of one wallbox.
//
//   - The counter is sent with the time of the poll, always.
//   - A running session waits until it is finished, because the end of its link is not known before.
//   - A finished session with chip name gets the readings at its start and end and a link of its vehicle to the
//     wallbox, unless a link of the wallbox starts at the planned start (already linked), or the planned period
//     overlaps another link of the wallbox (skipped).
//   - A finished session without chip name gets the readings only, once: the state file is the marker.
//   - Nothing but the counter is sent while the platform does not know the wallbox device.
func Build(in Input) Plan {
	sessions := Sorted(in.Sessions)
	p := Plan{Device: in.Device}
	if value, ok := Counter(sessions); ok {
		p.Counter = counterEvent(in.Device.Id, value, in.Now)
	} else if in.LastCounter != nil {
		p.Counter = counterEvent(in.Device.Id, *in.LastCounter, in.Now)
	}
	vehicleIndex := map[string]int{}
	for i, s := range sessions {
		sp := SessionPlan{Session: s}
		switch {
		case s.StillRunning:
			sp.Action, sp.Reason = Skip, ReasonRunning
			p.Sessions = append(p.Sessions, sp)
			continue
		case !s.Finished():
			sp.Action, sp.Reason = Skip, ReasonNoEnd
			p.Sessions = append(p.Sessions, sp)
			continue
		}
		key := NormalizeVehicle(s.ChipName)
		sp.Vehicle = key
		doneKey := DoneKey(in.Device.Id, s)
		sp.Events = []Event{
			{Key: EventKey(doneKey, 0), DeviceId: in.Device.Id, Service: devicetype.EnergyService, Data: devicetype.NewEvent(s.EtoStart, s.StartUnix)},
			{Key: EventKey(doneKey, 1), DeviceId: in.Device.Id, Service: devicetype.EnergyService, Data: devicetype.NewEvent(s.EtoEnd, s.EndUnix)},
		}
		if in.Sent != nil {
			sp.Events = slices.DeleteFunc(sp.Events, func(e Event) bool { return in.Sent(e.Key) })
		}
		if key == "" {
			sp.DoneKey = doneKey
			switch {
			case in.Done != nil && in.Done(doneKey):
				sp.Action, sp.Reason, sp.Events = Exists, "readings sent before", nil
			case !in.Snapshot.DeviceKnown:
				sp.Action, sp.Reason = Skip, ReasonDeviceUnknown
			default:
				sp.Action, sp.Reason = Create, "readings only, no chip name"
			}
			p.Sessions = append(p.Sessions, sp)
			continue
		}

		from, until, ok := PlanLink(sessions, i)
		if !ok {
			sp.Action, sp.Reason, sp.Events = Skip, ReasonNoPeriod, nil
			p.Sessions = append(p.Sessions, sp)
			continue
		}
		sp.From, sp.Until = from, until
		linked, overlapped := false, false
		for _, l := range in.Snapshot.Links {
			if l.From.UnixMilli() == from.UnixMilli() {
				linked = true
			} else if l.overlaps(from, until) {
				overlapped = true
			}
		}
		switch {
		case linked:
			sp.Action, sp.Reason, sp.Events = Exists, "linked", nil
		case in.Done != nil && in.Done(doneKey):
			sp.Action, sp.Reason, sp.Events = Exists, "rejected by the platform before", nil
		case !in.Snapshot.DeviceKnown:
			sp.Action, sp.Reason = Skip, ReasonDeviceUnknown
		case overlapped:
			sp.Action, sp.Reason, sp.Events = Skip, "period overlaps an existing link of the wallbox", nil
		default:
			sp.Action = Create
			sp.DoneKey = doneKey
			if _, seen := vehicleIndex[key]; !seen {
				vehicleIndex[key] = len(p.Vehicles)
				p.Vehicles = append(p.Vehicles, vehicle(key, s.ChipName, in.Snapshot))
			}
		}
		p.Sessions = append(p.Sessions, sp)
	}
	return p
}

func counterEvent(deviceId string, kwh float64, now time.Time) *Event {
	return &Event{DeviceId: deviceId, Service: devicetype.EnergyService, Data: devicetype.NewEvent(kwh, now.UnixMilli())}
}

// vehicle finds the thing of the vehicle in the snapshot; of several the smallest id wins.
func vehicle(key, name string, snap Snapshot) Vehicle {
	v := Vehicle{
		Key:        key,
		Name:       name,
		Attributes: []models.Attribute{{Key: VehicleAttribute, Value: key}},
	}
	if !snap.VehiclesLoaded {
		v.Action = Lookup
		return v
	}
	v.Action = Create
	for _, t := range snap.Vehicles {
		for _, a := range t.Attributes {
			if a.Key == VehicleAttribute && a.Value == key && (v.ThingId == "" || t.Id < v.ThingId) {
				v.Action, v.ThingId = Exists, t.Id
			}
		}
	}
	return v
}
