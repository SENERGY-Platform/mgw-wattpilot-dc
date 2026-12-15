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

// Package state keeps what the connector must remember across restarts in one small JSON file.
//
// The platform has no marker for a charging session without chip name, which gets no link: its readings
// would be sent again on every start and the platform does not deduplicate readings. The file holds
// the sessions whose readings were sent, the sessions the platform rejected a link for, and which
// history imports are complete. Without a path the state lives in memory only.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

type State struct {
	path string

	mux      sync.Mutex
	done     map[string]bool
	sent     map[string]bool
	imported map[string]string
	dirty    bool
}

type file struct {
	Done     []string          `json:"done"`
	Sent     []string          `json:"sent,omitempty"`
	Imported map[string]string `json:"imported"`
}

// Load reads the file; a missing file is an empty state. A file that can not be read is an error, as ignoring
// it would send all readings again.
func Load(path string) (*State, error) {
	s := &State{path: path, done: map[string]bool{}, sent: map[string]bool{}, imported: map[string]string{}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var f file
	if err = json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("decode state %s: %w", path, err)
	}
	for _, k := range f.Done {
		s.done[k] = true
	}
	for _, k := range f.Sent {
		s.sent[k] = true
	}
	for k, v := range f.Imported {
		s.imported[k] = v
	}
	return s, nil
}

func (s *State) IsDone(key string) bool {
	s.mux.Lock()
	defer s.mux.Unlock()
	return s.done[key]
}

func (s *State) MarkDone(key string) {
	s.mux.Lock()
	defer s.mux.Unlock()
	if !s.done[key] {
		s.done[key] = true
		s.dirty = true
	}
}

// IsSent tells whether the reading with this key was sent.
func (s *State) IsSent(key string) bool {
	s.mux.Lock()
	defer s.mux.Unlock()
	return s.sent[key]
}

// MarkSent records a reading as sent. It is kept until the session is settled, see Settle, so that a retry of
// the link does not send the readings of the session again.
func (s *State) MarkSent(key string) {
	s.mux.Lock()
	defer s.mux.Unlock()
	if !s.sent[key] {
		s.sent[key] = true
		s.dirty = true
	}
}

// Settle marks the session as done and drops the reading markers of it, which the done marker replaces.
func (s *State) Settle(doneKey string, readingKeys []string) {
	s.mux.Lock()
	defer s.mux.Unlock()
	if !s.done[doneKey] {
		s.done[doneKey] = true
		s.dirty = true
	}
	for _, k := range readingKeys {
		if s.sent[k] {
			delete(s.sent, k)
			s.dirty = true
		}
	}
}

// Forget drops the reading markers of a session whose link exists now.
func (s *State) Forget(readingKeys []string) {
	s.mux.Lock()
	defer s.mux.Unlock()
	for _, k := range readingKeys {
		if s.sent[k] {
			delete(s.sent, k)
			s.dirty = true
		}
	}
}

// Imported returns the import setting the history of the wallbox was last imported completely with, or "".
func (s *State) Imported(serial string) string {
	s.mux.Lock()
	defer s.mux.Unlock()
	return s.imported[serial]
}

func (s *State) SetImported(serial, value string) {
	s.mux.Lock()
	defer s.mux.Unlock()
	if s.imported[serial] != value {
		s.imported[serial] = value
		s.dirty = true
	}
}

// Save writes the file if something changed, by writing a temporary file next to it and renaming it.
func (s *State) Save() error {
	s.mux.Lock()
	defer s.mux.Unlock()
	if s.path == "" || !s.dirty {
		return nil
	}
	f := file{Done: make([]string, 0, len(s.done)), Imported: s.imported}
	for k := range s.done {
		f.Done = append(f.Done, k)
	}
	sort.Strings(f.Done)
	for k := range s.sent {
		f.Sent = append(f.Sent, k)
	}
	sort.Strings(f.Sent)
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err = os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err = os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.dirty = false
	return nil
}
