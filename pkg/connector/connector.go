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

// Package connector polls the export of Wattpilot wallboxes, maps each wallbox to an mgw device and
// links the vehicles that charged to the wallbox.
//
// Per wallbox the connector sends the current energy counter on every poll. For each finished charging
// session it sends the counter at the start and at the end of the session with the times of the session; if
// the session has a chip name it also links a consumer thing, the vehicle, to the wallbox device for the
// duration of the session. The platform attributes the energy between the two readings to the vehicle.
// What is sent is decided by package plan.
//
// Any number of wallboxes can be configured. Each has its own schedule and failures: one wallbox that
// can not be read is reported offline and polled less often, the others are not affected.
package connector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/SENERGY-Platform/mgw-dc-lib-go/pkg/mgw"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/device"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/plan"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/platform"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/state"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
	"github.com/SENERGY-Platform/models/go/models"
)

type Cloud = wattpilot.Fetcher

type DeviceTypes interface {
	Ensure(ctx context.Context, attrKey, attrValue string, candidate func() (models.DeviceType, error)) (models.DeviceType, bool, error)
}

// Things is the part of the device-repository the connector uses.
type Things interface {
	DeviceByLocalId(ctx context.Context, localId string) (models.Device, error)
	ListThings(ctx context.Context, deviceIds []string) ([]models.Thing, error)
	CreateThing(ctx context.Context, thing models.Thing) (models.Thing, error)
	AddDeviceLink(ctx context.Context, thingId string, link platform.DeviceLink) error
}

type Mgw interface {
	SetDevice(device Device) error
	MarshalAndSendEvent(deviceId string, serviceId string, value interface{}) error
	SendDeviceError(localDeviceId string, message string)
}

// Device is the mgw view of one wallbox.
type Device = device.Device

type Options struct {
	IdPrefix string
	// Interval is the time between two polls of a wallbox
	Interval time.Duration
	// Lookback is how far back each poll reads sessions
	Lookback time.Duration
	// ImportValue is the import setting (IMPORT_FROM); empty means no import. The import runs for a wallbox once
	// per value, which the state records.
	ImportValue string
	// ImportStart is the beginning of the history to import; zero for all of it
	ImportStart    time.Time
	ImportChunk    time.Duration
	ImportMaxEmpty int
	ImportPause    time.Duration
	// Now is the clock; nil means time.Now
	Now func() time.Time
}

// wallbox is the state kept per export key. The key is only ever passed to the cloud client.
type wallbox struct {
	index   int
	key     string
	serial  string
	device  Device
	counter *float64
	// platformDeviceId is the id of the device on the platform, known once the device-manager registered it
	platformDeviceId string
	// waitingReported is set once the missing registration of the device was logged at info level
	waitingReported bool

	// failures count the polls in a row that failed; next is when the wallbox is polled again
	failures int
	next     time.Time
}

func (w *wallbox) label() string {
	if w.serial != "" {
		return w.serial
	}
	return fmt.Sprintf("#%d", w.index+1)
}

type Connector struct {
	cloud       Cloud
	deviceTypes DeviceTypes
	things      Things
	mgw         Mgw
	protocol    devicetype.Protocol
	opts        Options
	state       *state.State
	logger      *slog.Logger
	now         func() time.Time

	mux       sync.Mutex
	boxes     []*wallbox
	announced map[string]mgw.DeviceInfo
	// warned holds the sessions that were reported as unusable, so each is reported once
	warned map[string]bool
	// vehicles holds the vehicle things created during the current poll, by key, so that a second wallbox
	// that finds the same new vehicle does not create it again, even if the list of the platform lags behind
	vehicles map[string]models.Thing
}

func New(cloud Cloud, deviceTypes DeviceTypes, things Things, protocol devicetype.Protocol, keys []string, opts Options, st *state.State, logger *slog.Logger) *Connector {
	c := &Connector{
		cloud:       cloud,
		deviceTypes: deviceTypes,
		things:      things,
		protocol:    protocol,
		opts:        opts,
		state:       st,
		logger:      logger,
		now:         time.Now,
		announced:   map[string]mgw.DeviceInfo{},
		warned:      map[string]bool{},
		vehicles:    map[string]models.Thing{},
	}
	if opts.Now != nil {
		c.now = opts.Now
	}
	for i, key := range keys {
		c.boxes = append(c.boxes, &wallbox{index: i, key: key})
	}
	return c
}

// SetMgw is separate from New because the mgw client needs the refresh callback of the connector.
func (c *Connector) SetMgw(m Mgw) {
	c.mux.Lock()
	defer c.mux.Unlock()
	c.mgw = m
}

// MinPollInterval keeps the connector from hammering the Wattpilot cloud.
const MinPollInterval = time.Minute

const maxBackoff = time.Hour

// discoveryWindow is how far back the connector looks for a session if the lookback holds none, to learn the serial number.
const discoveryWindow = 366 * 24 * time.Hour

// Run polls until ctx ends. Every wallbox is polled at its own time; after a failed poll the wait of that wallbox
// doubles up to one hour, the others keep their interval.
func (c *Connector) Run(ctx context.Context) {
	interval := max(c.opts.Interval, MinPollInterval)
	for {
		wait := c.pollDue(ctx, interval)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// pollDue polls the wallboxes whose time has come and returns the time until the next one is due.
func (c *Connector) pollDue(ctx context.Context, interval time.Duration) time.Duration {
	c.mux.Lock()
	defer c.mux.Unlock()
	wait := interval
	if c.mgw == nil {
		return time.Second
	}
	c.vehicles = map[string]models.Thing{}
	for _, box := range c.boxes {
		if now := c.now(); now.Before(box.next) {
			wait = min(wait, box.next.Sub(now))
			continue
		}
		err := c.pollBox(ctx, box)
		if ctx.Err() != nil {
			return 0
		}
		if err != nil {
			box.failures++
			delay := min(interval<<min(box.failures, 10), max(maxBackoff, interval))
			box.next = c.now().Add(delay)
			c.logger.Warn("poll failed", "wallbox", box.label(), "error", err, "next_poll_in", delay.String())
		} else {
			box.failures = 0
			box.next = c.now().Add(interval)
		}
		wait = min(wait, box.next.Sub(c.now()))
	}
	return max(wait, time.Second)
}

// Poll polls every wallbox once, whatever its schedule. A failing wallbox does not keep the others from being polled.
func (c *Connector) Poll(ctx context.Context) error {
	c.mux.Lock()
	defer c.mux.Unlock()
	if c.mgw == nil {
		return errors.New("mgw client not ready")
	}
	c.vehicles = map[string]models.Thing{}
	var errs []error
	for _, box := range c.boxes {
		if err := c.pollBox(ctx, box); err != nil {
			errs = append(errs, fmt.Errorf("wallbox %s: %w", box.label(), err))
		}
	}
	return errors.Join(errs...)
}

func (c *Connector) pollBox(ctx context.Context, box *wallbox) error {
	now := c.now()
	sessions, err := c.cloud.Sessions(ctx, box.key, now.Add(-c.opts.Lookback), now)
	if err == nil && box.serial == "" && serialOf(sessions) == "" {
		sessions, err = c.cloud.Sessions(ctx, box.key, now.Add(-discoveryWindow), now)
	}
	if err != nil {
		if ctx.Err() == nil {
			c.setOffline(box, err)
		}
		return err
	}
	if box.serial == "" {
		box.serial = serialOf(sessions)
	}
	if box.serial == "" {
		// the serial number is part of the session identifier, so a wallbox without any session can not be named yet
		c.logger.Warn("export holds no session, device is created with the first one", "wallbox", box.label())
		return nil
	}

	if value, ok := plan.Counter(plan.Sorted(sessions)); ok {
		box.counter = &value
	}
	// the discovery above may have read further back than the lookback
	sessions = slices.DeleteFunc(slices.Clone(sessions), func(s wattpilot.Session) bool {
		return s.StartUnix < now.Add(-c.opts.Lookback).UnixMilli()
	})

	importing := c.opts.ImportValue != "" && c.state.Imported(box.serial) != c.opts.ImportValue
	if importing {
		history, err := wattpilot.History(ctx, c.cloud, box.key, now, wattpilot.HistoryOptions{
			Start:    c.opts.ImportStart,
			Chunk:    c.opts.ImportChunk,
			MaxEmpty: c.opts.ImportMaxEmpty,
			Pause:    c.opts.ImportPause,
		})
		if err != nil {
			if ctx.Err() == nil {
				c.setOffline(box, err)
			}
			return fmt.Errorf("import history: %w", err)
		}
		c.logger.Info("read history", "wallbox", box.label(), "sessions", len(history))
		// the sessions of the regular window are newer than the history, they win
		sessions = append(history, sessions...)
	}

	dt, created, err := c.deviceTypes.Ensure(ctx, devicetype.AttrType, devicetype.AttrTypeValue, func() (models.DeviceType, error) {
		return devicetype.Generate(c.protocol), nil
	})
	if err != nil {
		return fmt.Errorf("device type: %w", err)
	}
	if created {
		c.logger.Info("created device type", "device_type_id", dt.Id)
	}
	box.device = Device{
		Id:           c.opts.IdPrefix + box.serial,
		Name:         "Wattpilot " + box.serial,
		DeviceTypeId: dt.Id,
		Online:       true,
	}
	if err = c.announce(box.device); err != nil {
		return err
	}

	p, err := c.plan(ctx, box, sessions, now)
	if err != nil {
		return err
	}
	if p.Counter != nil {
		value := p.Counter.Data.Energy.Value
		box.counter = &value
	}
	sum, err := c.execute(ctx, box, p)
	if err == nil {
		c.logger.Info("poll done", "wallbox", box.label(), "sessions", len(p.Sessions), "counter_sent", sum.counterSent,
			"readings_sent", sum.readingsSent, "things_created", sum.thingsCreated, "links_created", sum.linksCreated, "skipped", sum.skipped)
	}
	if err == nil && importing {
		// the device-manager registers the device a while after it was announced; until then every session
		// waits, and the import is not complete
		if waiting := box.platformDeviceId == "" || slices.ContainsFunc(p.Sessions, func(sp plan.SessionPlan) bool {
			return sp.Action == plan.Skip && sp.Reason == plan.ReasonDeviceUnknown
		}); waiting {
			c.logger.Info("history import waits for the registration of the device", "wallbox", box.label())
		} else {
			c.state.SetImported(box.serial, c.opts.ImportValue)
			c.logger.Info("history imported", "wallbox", box.label(), "sessions", len(p.Sessions))
		}
	}
	if saveErr := c.state.Save(); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("save state: %w", saveErr))
	}
	return err
}

func serialOf(sessions []wattpilot.Session) string {
	latest := ""
	var latestStart int64 = -1
	for _, s := range sessions {
		if serial, ok := s.Serial(); ok && s.StartUnix > latestStart {
			latest, latestStart = serial, s.StartUnix
		}
	}
	return latest
}

// plan reads what the platform holds and plans the sends. The vehicle things are only listed if a link is to be created.
func (c *Connector) plan(ctx context.Context, box *wallbox, sessions []wattpilot.Session, now time.Time) (plan.Plan, error) {
	in := plan.Input{
		Device:      box.device,
		Sessions:    sessions,
		Now:         now,
		LastCounter: box.counter,
		Done:        c.state.IsDone,
		Sent:        c.state.IsSent,
	}
	if box.platformDeviceId == "" {
		d, err := c.things.DeviceByLocalId(ctx, box.device.Id)
		switch {
		case errors.Is(err, platform.ErrNotFound):
			level := slog.LevelDebug
			if !box.waitingReported {
				level = slog.LevelInfo
				box.waitingReported = true
			}
			c.logger.Log(ctx, level, "device not yet registered on the platform, sessions follow with a later poll", "device_id", box.device.Id)
		case err != nil:
			return plan.Plan{}, fmt.Errorf("read device from platform: %w", err)
		default:
			box.platformDeviceId = d.Id
			if box.waitingReported {
				box.waitingReported = false
				c.logger.Info("device registered on the platform", "device_id", box.device.Id)
			}
		}
	}
	if box.platformDeviceId == "" {
		return plan.Build(in), nil
	}
	in.Snapshot.DeviceKnown = true
	things, err := c.things.ListThings(ctx, []string{box.platformDeviceId})
	if err != nil {
		return plan.Plan{}, fmt.Errorf("list things of device: %w", err)
	}
	for _, t := range things {
		for _, l := range t.DeviceLinks {
			if l.DeviceId == box.platformDeviceId {
				in.Snapshot.Links = append(in.Snapshot.Links, plan.Link{From: l.From.UTC(), Until: l.Until})
			}
		}
	}
	p := plan.Build(in)
	if p.NeedsVehicleLookup() {
		all, err := c.things.ListThings(ctx, nil)
		if err != nil {
			return plan.Plan{}, fmt.Errorf("list things: %w", err)
		}
		in.Snapshot.Vehicles = withCreated(all, c.vehicles)
		in.Snapshot.VehiclesLoaded = true
		p = plan.Build(in)
	}
	return p, nil
}

// withCreated adds the things created in this poll that the list does not show yet.
func withCreated(listed []models.Thing, created map[string]models.Thing) []models.Thing {
	result := listed
	for _, t := range created {
		found := false
		for _, l := range listed {
			if l.Id == t.Id {
				found = true
			}
		}
		if !found {
			result = append(result, t)
		}
	}
	return result
}

// pollSummary counts what one poll of a wallbox sent.
type pollSummary struct {
	counterSent   bool
	readingsSent  int
	thingsCreated int
	linksCreated  int
	skipped       int
}

// execute sends the plan. A failing session does not keep the following ones from being sent.
func (c *Connector) execute(ctx context.Context, box *wallbox, p plan.Plan) (sum pollSummary, err error) {
	var errs []error
	if p.Counter != nil {
		if err := c.send(*p.Counter); err != nil {
			errs = append(errs, err)
		} else {
			sum.counterSent = true
		}
	}
	vehicleIds := map[string]string{}
	for _, v := range p.Vehicles {
		if v.ThingId != "" {
			vehicleIds[v.Key] = v.ThingId
		}
	}
	vehicles := map[string]plan.Vehicle{}
	for _, v := range p.Vehicles {
		vehicles[v.Key] = v
	}
	for _, sp := range p.Sessions {
		if sp.Action != plan.Create {
			if sp.Action == plan.Skip {
				sum.skipped++
			}
			c.reportSkipped(box, sp)
			continue
		}
		keys := []string{plan.EventKey(sp.DoneKey, 0), plan.EventKey(sp.DoneKey, 1)}
		if sp.Vehicle == "" {
			if err := c.sendAll(sp.Events, &sum); err != nil {
				errs = append(errs, err)
				continue
			}
			c.state.Settle(sp.DoneKey, keys)
			if err := c.state.Save(); err != nil {
				errs = append(errs, fmt.Errorf("save state: %w", err))
			}
			continue
		}
		thingId, ok := vehicleIds[sp.Vehicle]
		if !ok {
			v := vehicles[sp.Vehicle]
			thing, err := c.things.CreateThing(ctx, models.Thing{
				Name:             v.Name,
				Attributes:       v.Attributes,
				ContentVariables: []models.ContentVariable{},
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("create vehicle thing: %w", err))
				continue
			}
			c.vehicles[sp.Vehicle] = thing
			sum.thingsCreated++
			thingId = thing.Id
			vehicleIds[sp.Vehicle] = thingId
			c.logger.Info("created vehicle thing", "thing_id", thingId)
		}
		// the readings first: the platform attributes the energy between them to the vehicle as soon as the link exists.
		// Each sent reading is recorded before the link is tried, so a link that fails is retried without the readings.
		if err := c.sendAll(sp.Events, &sum); err != nil {
			errs = append(errs, err)
			c.saveState(&errs)
			continue
		}
		c.saveState(&errs)
		until := sp.Until
		err := c.things.AddDeviceLink(ctx, thingId, platform.DeviceLink{DeviceId: box.platformDeviceId, From: sp.From, Until: &until})
		switch {
		case err == nil:
			c.state.Forget(keys)
			sum.linksCreated++
			c.logger.Info("linked vehicle to wallbox", "device_id", box.device.Id, "thing_id", thingId, "session", sp.Session.Identifier)
		case errors.Is(err, platform.ErrOverlap):
			c.state.Settle(sp.DoneKey, keys)
			c.logger.Warn("platform rejected the link as overlapping, session skipped", "device_id", box.device.Id, "session", sp.Session.Identifier, "error", err)
		case errors.Is(err, platform.ErrUnknownDevice):
			// the platform does not know the device id we hold, e.g. it was deleted and registered again
			box.platformDeviceId = ""
			errs = append(errs, fmt.Errorf("link session %s: %w", sp.Session.Identifier, err))
		case errors.Is(err, platform.ErrRejected):
			c.state.Settle(sp.DoneKey, keys)
			c.logger.Warn("platform rejected the link, session skipped", "device_id", box.device.Id, "session", sp.Session.Identifier, "error", err)
		default:
			errs = append(errs, fmt.Errorf("link session %s: %w", sp.Session.Identifier, err))
		}
		c.saveState(&errs)
	}
	return sum, errors.Join(errs...)
}

func (c *Connector) saveState(errs *[]error) {
	if err := c.state.Save(); err != nil {
		*errs = append(*errs, fmt.Errorf("save state: %w", err))
	}
}

// reportSkipped logs a session that is not sent. A session that can never be used is reported once at warn level,
// as it would otherwise be skipped silently on every poll.
func (c *Connector) reportSkipped(box *wallbox, sp plan.SessionPlan) {
	switch {
	case sp.Action != plan.Skip || sp.Reason == plan.ReasonRunning:
	case sp.Reason == plan.ReasonNoEnd || sp.Reason == plan.ReasonNoPeriod:
		key := sp.Session.Identifier + "|" + sp.Reason
		if !c.warned[key] {
			c.warned[key] = true
			c.logger.Warn("session can not be used and is ignored", "wallbox", box.label(), "session", sp.Session.Identifier, "reason", sp.Reason)
		}
	default:
		c.logger.Debug("session skipped", "wallbox", box.label(), "session", sp.Session.Identifier, "reason", sp.Reason)
	}
}

// sendAll sends the readings of a session and records each one as sent.
func (c *Connector) sendAll(events []plan.Event, sum *pollSummary) error {
	for _, e := range events {
		if err := c.send(e); err != nil {
			return err
		}
		sum.readingsSent++
		if e.Key != "" {
			c.state.MarkSent(e.Key)
		}
	}
	return nil
}

func (c *Connector) send(e plan.Event) error {
	if err := c.mgw.MarshalAndSendEvent(e.DeviceId, e.Service, e.Data); err != nil {
		return fmt.Errorf("send event of %s: %w", e.DeviceId, err)
	}
	return nil
}

// setOffline reports the wallbox offline and sends the reason as device error. err must not contain the export key.
func (c *Connector) setOffline(box *wallbox, err error) {
	if box.device.Id == "" {
		return
	}
	box.device.Online = false
	if announceErr := c.announce(box.device); announceErr != nil {
		c.logger.Warn("unable to announce device as offline", "device_id", box.device.Id, "error", announceErr)
	}
	c.mgw.SendDeviceError(box.device.Id, "wattpilot export not available: "+err.Error())
}

func (c *Connector) announce(d Device) error {
	info := d.GetInfo()
	if known, ok := c.announced[d.Id]; ok && reflect.DeepEqual(known, info) {
		return nil
	}
	if err := c.mgw.SetDevice(d); err != nil {
		return fmt.Errorf("set device %s: %w", d.Id, err)
	}
	c.announced[d.Id] = info
	return nil
}

// Refresh announces all known devices again, as the device-manager asks for after its restart.
func (c *Connector) Refresh() {
	c.mux.Lock()
	defer c.mux.Unlock()
	c.announced = map[string]mgw.DeviceInfo{}
	if c.mgw == nil {
		return
	}
	for _, box := range c.boxes {
		if box.device.Id == "" {
			continue
		}
		if err := c.announce(box.device); err != nil {
			c.logger.Warn("refresh failed", "error", err)
		}
	}
}
