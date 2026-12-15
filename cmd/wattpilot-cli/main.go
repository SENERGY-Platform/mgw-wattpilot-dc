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

// wattpilot-cli shows what has to be created by hand on the platform before mgw-wattpilot-dc can work for
// a gateway user that may not create devices: the device type and one device per wallbox, each with the
// fields to enter in the web UI. With -details it also shows what the connector would do itself: the vehicle
// things, the links with their periods and every event with topic, time and value.
//
// It runs the planning code of the connector (package plan). The export keys come from an environment
// variable or a file, never from an argument, which every user of the machine can read in the process list.
// With -platform-url it compares the plan with the platform by GET requests only; without it nothing exists yet.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/config"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/device"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/plan"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/platform"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/state"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
	"github.com/SENERGY-Platform/models/go/models"
)

const usage = `usage: wattpilot-cli [flags]

Shows what to create by hand on the platform for mgw-wattpilot-dc, and with -details what the connector
would send for the sessions of the wallboxes. Writes nothing.

Export keys: environment variable EXPORT_KEYS (comma separated, name with -keys-env) or a file
with -keys-file (separated by commas or line breaks). Never as an argument.

flags:
`

type options struct {
	keysEnv     string
	keysFile    string
	from        string
	to          string
	asJSON      bool
	details     bool
	platformURL string
	tokenEnv    string
	stateFile   string
	apiURL      string
	idPrefix    string
	chunk       time.Duration
	emptyChunks int
	pause       time.Duration

	env func(string) string
	now func() time.Time
}

func main() {
	o := options{env: os.Getenv, now: time.Now}
	flag.StringVar(&o.keysEnv, "keys-env", "EXPORT_KEYS", "environment variable holding the export keys")
	flag.StringVar(&o.keysFile, "keys-file", "", "file holding the export keys")
	flag.StringVar(&o.from, "from", "all", "first day: \"all\", 2006-01-02 or RFC 3339")
	flag.StringVar(&o.to, "to", "", "end of the range, default now")
	flag.BoolVar(&o.asJSON, "json", false, "print JSON instead of tables")
	flag.BoolVar(&o.details, "details", false, "also print vehicles, sessions and events per wallbox")
	flag.StringVar(&o.platformURL, "platform-url", "", "platform API to compare with by GET requests, e.g. https://api.senergy.infai.org; default: nothing exists yet")
	flag.StringVar(&o.tokenEnv, "token-env", "PLATFORM_TOKEN", "environment variable holding the bearer token for -platform-url")
	flag.StringVar(&o.stateFile, "state-file", "", "state file of the connector, read only, to mark readings as sent")
	flag.StringVar(&o.apiURL, "api-url", "https://data.wattpilot.io/api/v1/direct_json", "export endpoint")
	flag.StringVar(&o.idPrefix, "device-id-prefix", "wattpilot-", "prefix of the device ids")
	flag.DurationVar(&o.chunk, "chunk", 180*24*time.Hour, "time range of one request")
	flag.IntVar(&o.emptyChunks, "empty-chunks", 1, "with -from all: stop after that many empty chunks in a row")
	flag.DurationVar(&o.pause, "pause", 500*time.Millisecond, "pause between two requests")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := run(ctx, o, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// readOnly lets GET requests pass and refuses everything else, so the CLI can not change the platform
// even by a mistake in the code behind it.
type readOnly struct {
	next  http.RoundTripper
	token string
}

func (r readOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return nil, fmt.Errorf("refusing %s request: wattpilot-cli only reads", req.Method)
	}
	if r.token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	return r.next.RoundTrip(req)
}

func readKeys(o options) ([]string, error) {
	var raw string
	switch {
	case o.keysFile != "":
		b, err := os.ReadFile(o.keysFile)
		if err != nil {
			return nil, fmt.Errorf("read keys file: %w", err)
		}
		raw = string(b)
	default:
		raw = o.env(o.keysEnv)
	}
	keys := config.SplitKeys(strings.NewReplacer("\r", ",", "\n", ",").Replace(raw))
	if len(keys) == 0 {
		return nil, fmt.Errorf("no export key: set %s or use -keys-file", o.keysEnv)
	}
	return keys, nil
}

func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

// report is the whole output.
type report struct {
	Manual     manualSteps     `json:"manual"`
	DeviceType deviceTypeItem  `json:"device_type"`
	Wallboxes  []wallboxReport `json:"wallboxes"`
	Summary    summary         `json:"summary"`
}

// manualSteps is what has to exist on the platform before the connector can send for the wallboxes.
type manualSteps struct {
	// Compared is false without -platform-url: then everything is listed as to create.
	Compared   bool           `json:"compared_with_platform"`
	DeviceType manualType     `json:"device_type"`
	Devices    []manualDevice `json:"devices"`
	// Open counts the steps still to do; 0 means the connector needs nothing more by hand.
	Open int `json:"open"`
}

type manualType struct {
	Action     plan.Action        `json:"action"`
	Id         string             `json:"id,omitempty"`
	Definition *models.DeviceType `json:"definition,omitempty"`
}

// manualDevice is the device of one wallbox. Action fix means it exists but differs in Problems.
type manualDevice struct {
	Action     plan.Action        `json:"action"`
	PlatformId string             `json:"platform_id,omitempty"`
	Name       string             `json:"name"`
	LocalId    string             `json:"local_id"`
	DeviceType string             `json:"device_type"`
	Attributes []models.Attribute `json:"attributes"`
	Problems   []string           `json:"problems,omitempty"`
}

// actionFix marks a device that exists but has to be corrected by hand.
const actionFix plan.Action = "fix"

const deviceTypePlaceholder = "(id of the device type with attribute " + devicetype.AttrType + "=" + devicetype.AttrTypeValue + ")"

type deviceTypeItem struct {
	Action     plan.Action        `json:"action"`
	Id         string             `json:"id,omitempty"`
	Definition *models.DeviceType `json:"definition,omitempty"`
}

type wallboxReport struct {
	Device   deviceItem    `json:"device"`
	Vehicles []vehicleItem `json:"vehicles"`
	Sessions []sessionItem `json:"sessions"`
	Events   []eventItem   `json:"events"`
}

type deviceItem struct {
	Action     plan.Action `json:"action"`
	Id         string      `json:"id"`
	Name       string      `json:"name"`
	State      string      `json:"state"`
	DeviceType string      `json:"device_type"`
	Note       string      `json:"note"`
	Attributes any         `json:"attributes"`
}

type vehicleItem struct {
	Action     plan.Action        `json:"action"`
	Key        string             `json:"key"`
	Name       string             `json:"name"`
	ThingId    string             `json:"thing_id,omitempty"`
	Attributes []models.Attribute `json:"attributes"`
}

type sessionItem struct {
	Session string      `json:"session"`
	Action  plan.Action `json:"action"`
	Reason  string      `json:"reason,omitempty"`
	Vehicle string      `json:"vehicle,omitempty"`
	Start   string      `json:"start"`
	End     string      `json:"end,omitempty"`
	KWh     float64     `json:"kwh"`
	From    string      `json:"link_from,omitempty"`
	Until   string      `json:"link_until,omitempty"`
}

type eventItem struct {
	Topic   string  `json:"topic"`
	Time    string  `json:"time"`
	UnixMs  int64   `json:"unix_ms"`
	KWh     float64 `json:"kwh"`
	Payload any     `json:"payload"`
}

type summary struct {
	Wallboxes int     `json:"wallboxes"`
	Sessions  int     `json:"sessions"`
	Running   int     `json:"running"`
	Devices   int     `json:"devices_to_create"`
	Things    int     `json:"things_to_create"`
	Links     int     `json:"links_to_create"`
	Events    int     `json:"events"`
	NoChip    int     `json:"sessions_without_chip"`
	NoChipKWh float64 `json:"sessions_without_chip_kwh"`
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func eventItemOf(e plan.Event) eventItem {
	return eventItem{Topic: e.Topic(), Time: ts(e.Time()), UnixMs: e.Data.Energy.Time, KWh: e.Data.Energy.Value, Payload: e.Data}
}

func run(ctx context.Context, o options, out io.Writer) error {
	keys, err := readKeys(o)
	if err != nil {
		return err
	}
	now := o.now()
	to := now
	if o.to != "" {
		if to, err = parseTime(o.to); err != nil {
			return fmt.Errorf("-to: %w", err)
		}
	}
	var start time.Time
	if !strings.EqualFold(o.from, "all") {
		if start, err = parseTime(o.from); err != nil {
			return fmt.Errorf("-from: %w", err)
		}
	}
	st, err := state.Load(o.stateFile) // never saved
	if err != nil {
		return err
	}

	var things *platform.Client
	if o.platformURL != "" {
		things = platform.NewWithHTTPClient(strings.TrimRight(o.platformURL, "/"), &http.Client{
			Timeout:   time.Minute,
			Transport: readOnly{next: http.DefaultTransport, token: o.env(o.tokenEnv)},
		})
	}

	protocol := devicetype.Protocol{Id: "urn:infai:ses:protocol:f3a63aeb-187e-4dd9-9ef5-d97a6eb6292b", SegmentId: "urn:infai:ses:protocol-segment:0d211842-cef8-41ec-ab6b-9dbc31bc3a65"}
	definition := devicetype.Generate(protocol)
	rep := report{DeviceType: deviceTypeItem{Action: plan.Create, Definition: &definition}}
	var allThings []models.Thing
	if things != nil {
		dt, found, err := things.Find(ctx, devicetype.AttrType, devicetype.AttrTypeValue)
		if err != nil {
			return fmt.Errorf("platform: %w", err)
		}
		if found {
			rep.DeviceType = deviceTypeItem{Action: plan.Exists, Id: dt.Id}
		}
		if allThings, err = things.ListThings(ctx, nil); err != nil {
			return fmt.Errorf("platform: %w", err)
		}
	}

	client := wattpilot.New(o.apiURL).WithLogger(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	// vehicles that an earlier wallbox of this run would create: the next wallbox finds them
	planned := map[string]models.Thing{}
	for i, key := range keys {
		sessions, err := wattpilot.History(ctx, client, key, to, wattpilot.HistoryOptions{Start: start, Chunk: o.chunk, MaxEmpty: o.emptyChunks, Pause: o.pause})
		if err != nil {
			return fmt.Errorf("wallbox #%d: %w", i+1, err)
		}
		serial := ""
		for _, s := range plan.Sorted(sessions) {
			if v, ok := s.Serial(); ok {
				serial = v
			}
		}
		if serial == "" {
			fmt.Fprintf(os.Stderr, "wallbox #%d: no session in the range, nothing to plan\n", i+1)
			continue
		}
		dev := device.Device{Id: o.idPrefix + serial, Name: "Wattpilot " + serial, Online: true}
		// a missing device is to be created by hand; the plan assumes it exists, so that it shows the vehicles and
		// links of the wallbox, and otherwise it would plan nothing but the counter
		snap := plan.Snapshot{DeviceKnown: true, VehiclesLoaded: true}
		deviceAction := plan.Create
		deviceNote := "not compared with the platform: device assumed created by hand"
		md := manualDevice{Action: plan.Create, Name: dev.Name, LocalId: dev.Id, DeviceType: deviceTypePlaceholder,
			Attributes: []models.Attribute{{Key: devicetype.AttrNoMeter, Value: "true"}}}
		if rep.DeviceType.Id != "" {
			md.DeviceType = rep.DeviceType.Id
		}
		if things != nil {
			platformDevice, err := things.DeviceByLocalId(ctx, dev.Id)
			switch {
			case err == nil:
				deviceAction = plan.Exists
				deviceNote = "device exists on the platform"
				md.Action, md.PlatformId = plan.Exists, platformDevice.Id
				md.Problems = deviceProblems(platformDevice, rep.DeviceType.Id)
				if len(md.Problems) > 0 {
					md.Action = actionFix
				}
				for _, t := range allThings {
					for _, l := range t.DeviceLinks {
						if l.DeviceId == platformDevice.Id {
							snap.Links = append(snap.Links, plan.Link{From: l.From.UTC(), Until: l.Until})
						}
					}
				}
			case errors.Is(err, platform.ErrNotFound):
				deviceNote = "device missing on the platform: create it by hand, the plan assumes it exists"
			default:
				return fmt.Errorf("platform: %w", err)
			}
		}
		snap.Vehicles = append(append([]models.Thing{}, allThings...), mapValues(planned)...)
		p := plan.Build(plan.Input{Device: dev, Sessions: sessions, Now: to, Snapshot: snap, Done: st.IsDone, Sent: st.IsSent})
		for _, v := range p.Vehicles {
			if v.Action == plan.Create {
				planned[v.Key] = models.Thing{Id: "(planned)", Name: v.Name, Attributes: v.Attributes}
			}
		}
		rep.Wallboxes = append(rep.Wallboxes, wallboxOf(p, deviceAction, deviceNote))
		rep.Manual.Devices = append(rep.Manual.Devices, md)
	}
	rep.Summary = summarize(rep)
	rep.Manual.Compared = things != nil
	rep.Manual.DeviceType = manualType(rep.DeviceType)
	rep.Manual.Open = openSteps(rep.Manual)

	if o.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	return printText(out, rep, o.details)
}

// deviceProblems lists what an existing device lacks for the connector and the graph-provider.
func deviceProblems(d models.Device, deviceTypeId string) []string {
	var problems []string
	if deviceTypeId != "" && d.DeviceTypeId != deviceTypeId {
		problems = append(problems, fmt.Sprintf("device type is %q, should be %q", d.DeviceTypeId, deviceTypeId))
	}
	noMeter := false
	for _, a := range d.Attributes {
		if a.Key == devicetype.AttrNoMeter && strings.TrimSpace(a.Value) == "true" {
			noMeter = true
		}
	}
	if !noMeter {
		problems = append(problems, "attribute "+devicetype.AttrNoMeter+"=true is missing")
	}
	return problems
}

func openSteps(m manualSteps) int {
	open := 0
	if m.DeviceType.Action != plan.Exists {
		open++
	}
	for _, d := range m.Devices {
		if d.Action != plan.Exists {
			open++
		}
	}
	return open
}

func mapValues(m map[string]models.Thing) []models.Thing {
	var result []models.Thing
	for _, t := range m {
		result = append(result, t)
	}
	return result
}

func wallboxOf(p plan.Plan, deviceAction plan.Action, note string) wallboxReport {
	info := p.Device.GetInfo()
	w := wallboxReport{
		Device:   deviceItem{Action: deviceAction, Id: info.Id, Name: info.Name, State: string(info.State), DeviceType: "(created or found by the connector)", Note: note, Attributes: info.Attributes},
		Vehicles: []vehicleItem{},
		Sessions: []sessionItem{},
		Events:   []eventItem{},
	}
	for _, v := range p.Vehicles {
		w.Vehicles = append(w.Vehicles, vehicleItem{Action: v.Action, Key: v.Key, Name: v.Name, ThingId: v.ThingId, Attributes: v.Attributes})
	}
	for _, s := range p.Sessions {
		item := sessionItem{Session: s.Session.Identifier, Action: s.Action, Reason: s.Reason, Vehicle: s.Vehicle, Start: ts(s.Session.Start()), KWh: s.Session.Energy}
		if s.Session.Finished() {
			item.End = ts(s.Session.End())
		}
		if !s.From.IsZero() {
			item.From, item.Until = ts(s.From), ts(s.Until)
		}
		w.Sessions = append(w.Sessions, item)
	}
	for _, e := range p.Events() {
		w.Events = append(w.Events, eventItemOf(e))
	}
	return w
}

func summarize(rep report) summary {
	sum := summary{Wallboxes: len(rep.Wallboxes)}
	for _, w := range rep.Wallboxes {
		if w.Device.Action == plan.Create {
			sum.Devices++
		}
		sum.Events += len(w.Events)
		for _, v := range w.Vehicles {
			if v.Action == plan.Create {
				sum.Things++
			}
		}
		for _, s := range w.Sessions {
			sum.Sessions++
			if s.Action == plan.Skip && s.Reason == plan.ReasonRunning {
				sum.Running++
			}
			if s.Vehicle == "" && s.End != "" {
				sum.NoChip++
				sum.NoChipKWh += s.KWh
			}
			if s.Action == plan.Create && s.Vehicle != "" {
				sum.Links++
			}
		}
	}
	return sum
}

func printText(out io.Writer, rep report, details bool) error {
	if err := printManual(out, rep.Manual); err != nil {
		return err
	}
	if !details {
		s := rep.Summary
		fmt.Fprintf(out, "\nthe connector then does itself: %d vehicle things, %d links, %d events; %d sessions without chip (%.2f kWh) get no link. -details lists them.\n",
			s.Things, s.Links, s.Events, s.NoChip, s.NoChipKWh)
		return nil
	}
	fmt.Fprintln(out, "\n\nDETAILS")
	for _, w := range rep.Wallboxes {
		fmt.Fprintf(out, "\n== device %s (%s): %s, state %s, attributes %s\n   %s\n", w.Device.Id, w.Device.Name, w.Device.Action, w.Device.State, payload(w.Device.Attributes), w.Device.Note)
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "\nvehicles\tkey\tname\tthing\tattributes")
		for _, v := range w.Vehicles {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", v.Action, v.Key, v.Name, v.ThingId, attributes(v.Attributes))
		}
		fmt.Fprintln(tw, "\nsessions\taction\tvehicle\tstart\tend\tkWh\tlink from\tlink until\treason")
		for _, s := range w.Sessions {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%.2f\t%s\t%s\t%s\n", s.Session, s.Action, s.Vehicle, s.Start, s.End, s.KWh, s.From, s.Until, s.Reason)
		}
		fmt.Fprintln(tw, "\nevents\ttime\tkWh\tpayload")
		for _, e := range w.Events {
			fmt.Fprintf(tw, "%s\t%s\t%.2f\t%s\n", e.Topic, e.Time, e.KWh, payload(e.Payload))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	s := rep.Summary
	fmt.Fprintf(out, "\nsummary: %d wallboxes, %d sessions (%d running), %d devices, %d things, %d links, %d events to create; %d sessions without chip, %.2f kWh\n",
		s.Wallboxes, s.Sessions, s.Running, s.Devices, s.Things, s.Links, s.Events, s.NoChip, s.NoChipKWh)
	return nil
}

func printManual(out io.Writer, m manualSteps) error {
	fmt.Fprintln(out, "TO CREATE BY HAND")
	if !m.Compared {
		fmt.Fprintln(out, "not compared with the platform (no -platform-url): everything is listed as to create")
	}
	if m.Open == 0 {
		fmt.Fprintln(out, "nothing: device type and devices exist")
	}
	fmt.Fprintln(out, "\n1. device type (admin only)")
	switch m.DeviceType.Action {
	case plan.Exists:
		fmt.Fprintf(out, "   exists: %s\n", m.DeviceType.Id)
	default:
		fmt.Fprintf(out, "   create as admin, unless it exists: search by attribute %s=%s\n", devicetype.AttrType, devicetype.AttrTypeValue)
		raw, err := json.MarshalIndent(m.DeviceType.Definition, "   ", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "   %s\n", raw)
	}

	fmt.Fprintln(out, "\n2. devices, one per wallbox")
	for _, d := range m.Devices {
		switch d.Action {
		case plan.Exists:
			fmt.Fprintf(out, "   exists: %s (local id %s, %s)\n", d.Name, d.LocalId, d.PlatformId)
			continue
		case actionFix:
			fmt.Fprintf(out, "   fix: %s (local id %s, %s)\n", d.Name, d.LocalId, d.PlatformId)
			for _, p := range d.Problems {
				fmt.Fprintf(out, "        - %s\n", p)
			}
			continue
		}
		fmt.Fprintf(out, "   create:\n")
		fmt.Fprintf(out, "        name         %s\n", d.Name)
		fmt.Fprintf(out, "        device type  %s\n", d.DeviceType)
		fmt.Fprintf(out, "        local id     %s   (exactly this, the connector finds the device by it)\n", d.LocalId)
		for _, a := range d.Attributes {
			fmt.Fprintf(out, "        attribute    %s = %s\n", a.Key, a.Value)
		}
	}

	fmt.Fprintln(out, "\nthe connector runs as the gateway user: it must see the devices. This run compared with the token")
	fmt.Fprintln(out, "given to it, not with the gateway user.")
	return nil
}

func attributes(attrs []models.Attribute) string {
	parts := make([]string, 0, len(attrs))
	for _, a := range attrs {
		parts = append(parts, a.Key+"="+a.Value)
	}
	return strings.Join(parts, ",")
}

func payload(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
