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

// Package wattpilot reads the charging sessions of a Fronius Wattpilot wallbox from the export
// of the Wattpilot cloud.
//
// The export is addressed by an export key which grants read access to the sessions of one wallbox.
// The key and every URL containing it are secrets: they are not logged and not part of any error.
package wattpilot

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Session is one charging session. Times are Unix milliseconds, energy values are kWh.
type Session struct {
	Identifier   string
	StillRunning bool
	ChipName     string
	StartUnix    int64
	// EndUnix and EtoEnd are only meaningful if Finished reports true
	EndUnix int64
	// Energy is the energy charged in this session
	Energy float64
	// EtoStart and EtoEnd are the readings of the energy counter of the wallbox at start and end
	EtoStart float64
	EtoEnd   float64

	hasEnd bool
}

// Finished reports whether the session ended and carries the data needed to use it as a link and as readings.
func (s Session) Finished() bool {
	return !s.StillRunning && s.hasEnd && s.EndUnix > s.StartUnix
}

// Start returns the start time of the session.
func (s Session) Start() time.Time { return time.UnixMilli(s.StartUnix) }

// End returns the end time of a finished session.
func (s Session) End() time.Time { return time.UnixMilli(s.EndUnix) }

// rawSession mirrors the fields of an entry of "data" that are used. Fields that may be null are
// pointers. id_chip is an integer or an empty string and is not used, the chip name decides. The export also carries a "link" field which contains the export key; it is not declared
// here, so the decoder drops it and no value of the response keeps it.
type rawSession struct {
	Identifier   string   `json:"session_identifier"`
	StillRunning bool     `json:"still_running"`
	IdChipName   string   `json:"id_chip_name"`
	StartUnix    *float64 `json:"startUnix"`
	EndUnix      *float64 `json:"endUnix"`
	Energy       *float64 `json:"energy"`
	EtoStart     *float64 `json:"eto_start"`
	EtoEnd       *float64 `json:"eto_end"`
}

type rawExport struct {
	Data []json.RawMessage `json:"data"`
}

// Invalid is an entry of the export that could not be used. It names the entry by its position and identifier only,
// never by its content, which may hold the export link.
type Invalid struct {
	Index      int
	Identifier string
	Reason     string
}

// Parse decodes an export response. Entries that can not be used are left out, see ParseEntries.
func Parse(body []byte) ([]Session, error) {
	sessions, _, err := ParseEntries(body)
	return sessions, err
}

// ParseEntries decodes an export response. An entry that is not an object of the expected shape or has no start
// time is returned as Invalid and does not keep the other entries from being used. Only a response that is
// not an export at all is an error.
func ParseEntries(body []byte) ([]Session, []Invalid, error) {
	var export rawExport
	if err := json.Unmarshal(body, &export); err != nil {
		return nil, nil, fmt.Errorf("decode export: %v", err)
	}
	sessions := make([]Session, 0, len(export.Data))
	var invalid []Invalid
	for i, entry := range export.Data {
		var r rawSession
		if err := json.Unmarshal(entry, &r); err != nil {
			// the decoder error names the offending field, not its value
			var ident struct {
				Identifier string `json:"session_identifier"`
			}
			_ = json.Unmarshal(entry, &ident)
			invalid = append(invalid, Invalid{Index: i, Identifier: clip(ident.Identifier), Reason: "unexpected field type"})
			continue
		}
		if r.StartUnix == nil || *r.StartUnix <= 0 {
			invalid = append(invalid, Invalid{Index: i, Identifier: clip(r.Identifier), Reason: "no startUnix"})
			continue
		}
		s := Session{
			Identifier:   r.Identifier,
			StillRunning: r.StillRunning,
			ChipName:     chipName(r.IdChipName),
			StartUnix:    int64(*r.StartUnix),
		}
		if r.Energy != nil {
			s.Energy = *r.Energy
		}
		if r.EtoStart != nil {
			s.EtoStart = *r.EtoStart
		}
		if r.EndUnix != nil && *r.EndUnix > 0 && r.EtoEnd != nil {
			s.hasEnd = true
			s.EndUnix = int64(*r.EndUnix)
			s.EtoEnd = *r.EtoEnd
		} else if r.EtoEnd != nil {
			s.EtoEnd = *r.EtoEnd
		}
		sessions = append(sessions, s)
	}
	return sessions, invalid, nil
}

func clip(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

var serialPattern = regexp.MustCompile(`^([A-Za-z0-9]+)_[0-9]+$`)

// Serial extracts the serial number of the wallbox from the session identifier "<serial>_<startUnix>".
func (s Session) Serial() (string, bool) {
	m := serialPattern.FindStringSubmatch(s.Identifier)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// chipName returns the chip name of a session, or "" for a session without chip. Besides the empty name, the
// export writes "n/a" for a session that was not authorised by a chip; it is no vehicle.
func chipName(raw string) string {
	name := strings.TrimSpace(raw)
	if strings.EqualFold(name, "n/a") {
		return ""
	}
	return name
}
