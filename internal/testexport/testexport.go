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

// Package testexport provides fakes of the two HTTP services the connector talks to, for tests:
// the export of the Wattpilot cloud and the device-repository behind the gateway.
package testexport

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SENERGY-Platform/models/go/models"
)

func root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

// Fixture reads testdata/<name>.json, the sessions of a wallbox.
func Fixture(t testing.TB, name string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root(), "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Data []map[string]any `json:"data"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Data
}

// FixtureBytes returns the file as it is.
func FixtureBytes(t testing.TB, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root(), "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Export fakes the export endpoint. The sessions of a key are served by start time within [from, to], as the real
// export is assumed to do. Like the real export it adds a "link" field to every session that contains the key.
type Export struct {
	*httptest.Server
	mux      sync.Mutex
	sessions map[string][]map[string]any
	mode     map[string]string
	counts   map[string]int
	// Requests records method, path and query of every request, with the key replaced by "KEY"
	Requests []string
}

// NewExport serves the given sessions per export key.
func NewExport(t testing.TB, sessions map[string][]map[string]any) *Export {
	e := &Export{sessions: sessions, mode: map[string]string{}, counts: map[string]int{}}
	e.Server = httptest.NewServer(http.HandlerFunc(e.handle))
	t.Cleanup(e.Server.Close)
	return e
}

// URL of the export endpoint
func (e *Export) Endpoint() string { return e.Server.URL + "/api/v1/direct_json" }

// Mode makes the export misbehave for a key: "status" answers 500, "drop" closes the connection, "" is normal.
func (e *Export) Mode(key, mode string) {
	e.mux.Lock()
	defer e.mux.Unlock()
	e.mode[key] = mode
}

// Count returns how many requests the key made.
func (e *Export) Count(key string) int {
	e.mux.Lock()
	defer e.mux.Unlock()
	return e.counts[key]
}

// Set replaces the sessions of a key.
func (e *Export) Set(key string, sessions []map[string]any) {
	e.mux.Lock()
	defer e.mux.Unlock()
	e.sessions[key] = sessions
}

func (e *Export) handle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("e")
	e.mux.Lock()
	e.Requests = append(e.Requests, r.Method+" "+r.URL.Path+" "+strings.ReplaceAll(r.URL.RawQuery, key, "KEY"))
	e.counts[key]++
	mode := e.mode[key]
	data, known := e.sessions[key]
	e.mux.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/api/v1/direct_json" {
		http.Error(w, "unexpected request", http.StatusTeapot)
		return
	}
	switch {
	case mode == "drop":
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
		return
	case mode == "status" || !known:
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
	to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
	rows := []map[string]any{}
	for _, s := range data {
		// an entry without a numeric start is malformed on purpose and is served on every request
		startF, numeric := s["startUnix"].(float64)
		start := int64(startF)
		if !numeric || (start >= from && start <= to) {
			row := map[string]any{}
			for k, v := range s {
				row[k] = v
			}
			row["link"] = "https://export.invalid/?e=" + key
			rows = append(rows, row)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"columns": []any{}, "data": rows})
}

// Repository fakes the device-repository, the device-manager route for device types and the rules of the
// device-repository for links: periods of one device never overlap, not even across things; one thing may be linked
// to several devices at the same time.
type Repository struct {
	*httptest.Server
	mux         sync.Mutex
	Devices     map[string]models.Device // by local id
	Things      []models.Thing
	DeviceTypes []models.DeviceType
	nextId      int
	// Requests records "METHOD path" of every request
	Requests []string
	// Stale makes the list of things answer with the state at the time Freeze was called
	frozen []models.Thing
	Stale  bool
	// RejectLinks answers 400 with this text on every link request, if not empty
	RejectLinks string
	// LinkStatus answers every link request with this status (500, 403, ...), if not 0
	LinkStatus int
	// FailThings answers the list of things with 500
	FailThings bool
}

func NewRepository(t testing.TB) *Repository {
	r := &Repository{Devices: map[string]models.Device{}}
	r.Server = httptest.NewServer(http.HandlerFunc(r.handle))
	t.Cleanup(r.Server.Close)
	return r
}

// Register makes the device known like the device-manager does after the connector announced it.
func (r *Repository) Register(localId string) models.Device {
	r.mux.Lock()
	defer r.mux.Unlock()
	d := models.Device{Id: "urn:infai:ses:device:" + localId, LocalId: localId}
	r.Devices[localId] = d
	return d
}

// Freeze makes the list of things answer as it is now until Unfreeze, to test a list that lags behind.
func (r *Repository) Freeze() {
	r.mux.Lock()
	defer r.mux.Unlock()
	r.frozen = slices.Clone(r.Things)
	r.Stale = true
}

func (r *Repository) Unfreeze() {
	r.mux.Lock()
	defer r.mux.Unlock()
	r.Stale = false
}

// Snapshot returns a copy of the things.
func (r *Repository) Snapshot() []models.Thing {
	r.mux.Lock()
	defer r.mux.Unlock()
	return slices.Clone(r.Things)
}

// Methods returns the set of methods the repository has seen.
func (r *Repository) Methods() map[string]bool {
	r.mux.Lock()
	defer r.mux.Unlock()
	m := map[string]bool{}
	for _, req := range r.Requests {
		m[strings.Fields(req)[0]] = true
	}
	return m
}

func (r *Repository) handle(w http.ResponseWriter, req *http.Request) {
	r.mux.Lock()
	defer r.mux.Unlock()
	r.Requests = append(r.Requests, req.Method+" "+req.URL.Path)
	path := req.URL.Path
	switch {
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/device-repository/local-devices/"):
		d, ok := r.Devices[strings.TrimPrefix(path, "/device-repository/local-devices/")]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		write(w, d)
	case req.Method == http.MethodGet && path == "/device-repository/things" && r.FailThings:
		http.Error(w, "boom", http.StatusInternalServerError)
	case req.Method == http.MethodGet && path == "/device-repository/things":
		things := r.Things
		if r.Stale {
			things = r.frozen
		}
		if ids := req.URL.Query().Get("device_ids"); ids != "" {
			var filtered []models.Thing
			for _, t := range things {
				for _, l := range t.DeviceLinks {
					if slices.Contains(strings.Split(ids, ","), l.DeviceId) {
						filtered = append(filtered, t)
						break
					}
				}
			}
			things = filtered
		}
		limit, _ := strconv.Atoi(req.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(req.URL.Query().Get("offset"))
		if limit == 0 {
			limit = 100
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(len(things)))
		offset = min(offset, len(things))
		write(w, things[offset:min(offset+limit, len(things))])
	case req.Method == http.MethodPost && path == "/device-repository/things":
		var t models.Thing
		if err := json.NewDecoder(req.Body).Decode(&t); err != nil || t.Id != "" || t.Name == "" {
			http.Error(w, "bad thing", http.StatusBadRequest)
			return
		}
		r.nextId++
		t.Id = fmt.Sprintf("urn:infai:ses:thing:%04d", r.nextId)
		t.DeviceLinks = []models.ThingDeviceLink{}
		r.Things = append(r.Things, t)
		write(w, t)
	case req.Method == http.MethodPost && strings.HasPrefix(path, "/device-repository/things/") && strings.HasSuffix(path, "/device-links"):
		r.addLink(w, req, strings.TrimSuffix(strings.TrimPrefix(path, "/device-repository/things/"), "/device-links"))
	case req.Method == http.MethodGet && path == "/device-repository/v3/device-types":
		var result []models.DeviceType
		for _, dt := range r.DeviceTypes {
			for _, a := range dt.Attributes {
				if a.Key == req.URL.Query().Get("attr-keys") && a.Value == req.URL.Query().Get("attr-values") {
					result = append(result, dt)
				}
			}
		}
		write(w, result)
	case req.Method == http.MethodPost && path == "/device-manager/device-types":
		var dt models.DeviceType
		if err := json.NewDecoder(req.Body).Decode(&dt); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		dt.Id = "urn:infai:ses:device-type:test"
		r.DeviceTypes = append(r.DeviceTypes, dt)
		write(w, dt)
	default:
		http.Error(w, "unexpected "+req.Method+" "+path, http.StatusNotFound)
	}
}

func (r *Repository) addLink(w http.ResponseWriter, req *http.Request, thingId string) {
	var body struct {
		DeviceId string     `json:"device_id"`
		From     time.Time  `json:"from"`
		Until    *time.Time `json:"until"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.LinkStatus != 0 {
		http.Error(w, "link failed", r.LinkStatus)
		return
	}
	if r.RejectLinks != "" {
		http.Error(w, r.RejectLinks, http.StatusBadRequest)
		return
	}
	index := slices.IndexFunc(r.Things, func(t models.Thing) bool { return t.Id == thingId })
	if index < 0 {
		http.Error(w, "thing not found", http.StatusNotFound)
		return
	}
	if body.Until != nil && !body.Until.After(body.From) {
		http.Error(w, "until must be after from", http.StatusBadRequest)
		return
	}
	link := models.ThingDeviceLink{Id: fmt.Sprintf("link-%d", len(r.Things)*1000+r.nextId), DeviceId: body.DeviceId, From: body.From, Until: body.Until}
	for _, t := range r.Things {
		for _, l := range t.DeviceLinks {
			if l.DeviceId == body.DeviceId && l.Overlaps(link) {
				http.Error(w, "time range overlaps with a link of device "+body.DeviceId+" to another thing", http.StatusBadRequest)
				return
			}
		}
	}
	link.Id = fmt.Sprintf("link-%d", len(r.Requests))
	r.Things[index].DeviceLinks = append(r.Things[index].DeviceLinks, link)
	write(w, r.Things[index])
}

func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
