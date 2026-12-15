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

package state_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/state"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	s, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.IsDone("a") || s.Imported("1") != "" {
		t.Error("new state must be empty")
	}
	s.MarkDone("a")
	s.SetImported("1", "all")
	if err = s.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !again.IsDone("a") || again.IsDone("b") || again.Imported("1") != "all" {
		t.Error("state lost")
	}
	if _, err = os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Error("temporary file left")
	}
}

func TestSaveWithoutChangeWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, _ := state.Load(path)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("file written without change")
	}
}

func TestMemoryOnly(t *testing.T) {
	s, err := state.Load("")
	if err != nil {
		t.Fatal(err)
	}
	s.MarkDone("a")
	if err = s.Save(); err != nil || !s.IsDone("a") {
		t.Errorf("%v", err)
	}
}

func TestCorruptFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := state.Load(path); err == nil {
		t.Error("a corrupt state must not be taken for an empty one")
	}
}

func TestSentMarkersSurviveARestartUntilSettled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, _ := state.Load(path)
	s.MarkSent("d/1#0")
	s.MarkSent("d/1#1")
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	again, _ := state.Load(path)
	if !again.IsSent("d/1#0") || !again.IsSent("d/1#1") || again.IsSent("d/2#0") {
		t.Fatal("markers lost")
	}
	again.Settle("d/1", []string{"d/1#0", "d/1#1"})
	if err := again.Save(); err != nil {
		t.Fatal(err)
	}
	last, _ := state.Load(path)
	if last.IsSent("d/1#0") || !last.IsDone("d/1") {
		t.Error("settling must drop the markers and keep the done marker")
	}
}
