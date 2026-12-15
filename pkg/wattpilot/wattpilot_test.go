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

package wattpilot_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/internal/testexport"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/wattpilot"
)

const secretKey = "SECRETKEY0123456789abcdef"

func TestFixturesHoldNoKeyAndNoUrl(t *testing.T) {
	for _, name := range []string{"wallbox-a", "wallbox-b"} {
		raw := string(testexport.FixtureBytes(t, name))
		for _, forbidden := range []string{"go-e.io", "http://", "https://", "\"link\""} {
			if strings.Contains(raw, forbidden) {
				t.Errorf("%s contains %q", name, forbidden)
			}
		}
	}
}

func TestParseFixtures(t *testing.T) {
	for name, expected := range map[string]struct {
		sessions, running int
		serial            string
	}{
		"wallbox-a": {37, 1, "91143234"},
		"wallbox-b": {44, 0, "91142528"},
	} {
		sessions, err := wattpilot.Parse(testexport.FixtureBytes(t, name))
		if err != nil {
			t.Fatal(err)
		}
		if len(sessions) != expected.sessions {
			t.Errorf("%s: %d sessions", name, len(sessions))
		}
		running := 0
		for _, s := range sessions {
			if s.StillRunning {
				running++
			}
			if serial, ok := s.Serial(); !ok || serial != expected.serial {
				t.Errorf("%s: serial of %q is %q", name, s.Identifier, serial)
			}
			if s.StartUnix <= 0 || s.EtoStart <= 0 {
				t.Errorf("%s: incomplete %+v", name, s)
			}
		}
		if running != expected.running {
			t.Errorf("%s: %d running", name, running)
		}
	}
}

func TestParseFirstSession(t *testing.T) {
	sessions, err := wattpilot.Parse(testexport.FixtureBytes(t, "wallbox-a"))
	if err != nil {
		t.Fatal(err)
	}
	s := sessions[0]
	if s.Identifier != "91143234_1793597085" || s.StartUnix != 1793597085000 || s.EndUnix != 1793614025000 ||
		s.EtoStart != 417.78 || s.EtoEnd != 427.72 || s.Energy != 9.94 || s.ChipName != "" || !s.Finished() {
		t.Errorf("unexpected %+v", s)
	}
}

func TestParseDropsLink(t *testing.T) {
	body := fmt.Sprintf(`{"data":[{"session_identifier":"1_1000","startUnix":1000,"endUnix":2000,"eto_start":1,"eto_end":2,"energy":1,"id_chip":3,"id_chip_name":" A- B ","link":"https://x.invalid/?e=%s"}]}`, secretKey)
	sessions, err := wattpilot.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprintf("%+v %#v", sessions, sessions); strings.Contains(text, secretKey) || strings.Contains(text, "x.invalid") {
		t.Errorf("link kept: %s", text)
	}
	if sessions[0].ChipName != "A- B" {
		t.Errorf("chip name %q", sessions[0].ChipName)
	}
}

func TestParseSkipsInvalidEntriesIndividually(t *testing.T) {
	body := `{"data":[
		{"session_identifier":"1_1"},
		{"session_identifier":"1_2000","startUnix":"soon","link":"https://export.invalid/?e=SECRETKEY"},
		{"session_identifier":"1_3000","startUnix":3000,"endUnix":4000,"eto_start":1,"eto_end":2,"energy":1},
		"not an object"
	]}`
	sessions, invalid, err := wattpilot.ParseEntries([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Identifier != "1_3000" {
		t.Errorf("sessions %+v", sessions)
	}
	if len(invalid) != 3 || invalid[0].Identifier != "1_1" || invalid[1].Identifier != "1_2000" || invalid[2].Index != 3 {
		t.Errorf("invalid %+v", invalid)
	}
	for _, i := range invalid {
		if strings.Contains(fmt.Sprintf("%+v", i), "SECRETKEY") || strings.Contains(fmt.Sprintf("%+v", i), "export.invalid") {
			t.Errorf("link in %+v", i)
		}
	}
	if _, err := wattpilot.Parse([]byte(`{"data":"x"}`)); err == nil {
		t.Error("a response that is no export is an error")
	}
}

func TestClientLogsIgnoredEntriesWithoutKeyAndLink(t *testing.T) {
	export := testexport.NewExport(t, map[string][]map[string]any{secretKey: {
		{"session_identifier": "1_1", "startUnix": "soon"},
		{"session_identifier": "1_5", "startUnix": 5.0, "endUnix": 6.0, "eto_start": 1.0, "eto_end": 2.0, "energy": 1.0},
	}})
	var logs bytes.Buffer
	client := wattpilot.New(export.Endpoint()).WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	sessions, err := client.Sessions(context.Background(), secretKey, time.UnixMilli(0), time.UnixMilli(10))
	if err != nil || len(sessions) != 1 {
		t.Fatalf("%v %+v", err, sessions)
	}
	out := logs.String()
	if !strings.Contains(out, "export entry ignored") || !strings.Contains(out, "1_1") {
		t.Errorf("not logged: %s", out)
	}
	if strings.Contains(out, secretKey) || strings.Contains(out, "export.invalid") {
		t.Errorf("key or link logged: %s", out)
	}
}

func TestParseNullEnd(t *testing.T) {
	sessions, err := wattpilot.Parse([]byte(`{"data":[{"session_identifier":"1_1000","still_running":true,"startUnix":1000,"endUnix":null,"eto_start":5,"eto_end":null,"energy":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if sessions[0].Finished() || sessions[0].EtoStart != 5 {
		t.Errorf("unexpected %+v", sessions[0])
	}
}

func TestParseTreatsPlaceholderChipNameAsNoChip(t *testing.T) {
	for _, name := range []string{"n/a", "N/A", " n/a "} {
		sessions, err := wattpilot.Parse([]byte(`{"data":[{"session_identifier":"1_1000","startUnix":1000,"id_chip_name":"` + name + `"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if sessions[0].ChipName != "" {
			t.Errorf("%q: chip name %q, want none", name, sessions[0].ChipName)
		}
	}
}

func TestClientRequest(t *testing.T) {
	export := testexport.NewExport(t, map[string][]map[string]any{secretKey: testexport.Fixture(t, "wallbox-a")})
	client := wattpilot.New(export.Endpoint())
	from := time.UnixMilli(1793597085000)
	to := time.UnixMilli(1793631711000)
	sessions, err := client.Sessions(context.Background(), secretKey, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Errorf("%d sessions", len(sessions))
	}
	if len(export.Requests) != 1 {
		t.Fatalf("requests %v", export.Requests)
	}
	expected := "GET /api/v1/direct_json e=KEY&from=1793597085000&timezone=Europe%2FBerlin&to=1793631711000"
	if export.Requests[0] != expected {
		t.Errorf("request %q, expected %q", export.Requests[0], expected)
	}
	if text := fmt.Sprintf("%+v", sessions); strings.Contains(text, secretKey) {
		t.Error("key in sessions")
	}
}

func TestClientErrorsNeverContainKeyOrUrl(t *testing.T) {
	export := testexport.NewExport(t, map[string][]map[string]any{secretKey: nil})
	client := wattpilot.New(export.Endpoint())
	for _, mode := range []string{"status", "drop"} {
		export.Mode(secretKey, mode)
		_, err := client.Sessions(context.Background(), secretKey, time.UnixMilli(0), time.UnixMilli(10))
		if err == nil {
			t.Fatalf("%s: expected error", mode)
		}
		for _, text := range []string{err.Error(), fmt.Sprintf("%v|%+v|%#v", err, err, err)} {
			if strings.Contains(text, secretKey) || strings.Contains(text, "http://") || strings.Contains(text, export.URL) {
				t.Errorf("%s: error leaks: %s", mode, text)
			}
		}
	}
	// the server is gone: net/http reports the URL in its error
	export.Close()
	_, err := client.Sessions(context.Background(), secretKey, time.UnixMilli(0), time.UnixMilli(10))
	if err == nil || strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "http://") {
		t.Errorf("unexpected error %v", err)
	}
}

func TestRedactKeepsContextState(t *testing.T) {
	err := wattpilot.Redact(fmt.Errorf("Get \"https://x.invalid/?e=%s\": %w", secretKey, context.Canceled), secretKey)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), secretKey) {
		t.Errorf("unexpected %v", err)
	}
	if wattpilot.Redact(nil, secretKey) != nil {
		t.Error("nil must stay nil")
	}
	err = wattpilot.Redact(errors.New("failure with "+secretKey+" inside https://a.b/c?d=e end"), secretKey)
	if strings.Contains(err.Error(), secretKey) || strings.Contains(err.Error(), "a.b") {
		t.Errorf("not redacted: %v", err)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	var mux sync.Mutex
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.Lock()
		hits++
		mux.Unlock()
	}))
	defer other.Close()
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	defer redirecting.Close()
	_, err := wattpilot.New(redirecting.URL).Sessions(context.Background(), secretKey, time.UnixMilli(0), time.UnixMilli(1))
	if err == nil || strings.Contains(err.Error(), secretKey) {
		t.Errorf("unexpected %v", err)
	}
	if hits != 0 {
		t.Error("redirect followed, the key was sent to another location")
	}
}

type fakeFetcher struct {
	sessions []wattpilot.Session
	calls    [][2]time.Time
	failAt   int
}

func (f *fakeFetcher) Sessions(_ context.Context, _ string, from, to time.Time) ([]wattpilot.Session, error) {
	f.calls = append(f.calls, [2]time.Time{from, to})
	if f.failAt > 0 && len(f.calls) == f.failAt {
		return nil, errors.New("boom")
	}
	var result []wattpilot.Session
	for _, s := range f.sessions {
		if s.StartUnix >= from.UnixMilli() && s.StartUnix <= to.UnixMilli() {
			result = append(result, s)
		}
	}
	return result, nil
}

func session(id string, start time.Time) wattpilot.Session {
	return wattpilot.Session{Identifier: id, StartUnix: start.UnixMilli()}
}

func TestHistoryChunksNewestFirstWithoutGaps(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	f := &fakeFetcher{sessions: []wattpilot.Session{
		session("1_a", now.Add(-5*24*time.Hour)),
		session("1_b", now.Add(-65*24*time.Hour)),
	}}
	got, err := wattpilot.History(context.Background(), f, "k", now, wattpilot.HistoryOptions{Start: now.Add(-100 * 24 * time.Hour), Chunk: 30 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("%d sessions", len(got))
	}
	if len(f.calls) != 4 {
		t.Fatalf("%d requests: %v", len(f.calls), f.calls)
	}
	for i, c := range f.calls {
		if c[1].Sub(c[0]) > 30*24*time.Hour {
			t.Errorf("request %d spans more than a chunk", i)
		}
		if i > 0 && !c[1].Equal(f.calls[i-1][0]) {
			t.Errorf("gap between request %d and %d", i-1, i)
		}
	}
	if !f.calls[3][0].Equal(now.Add(-100 * 24 * time.Hour)) {
		t.Errorf("walk does not end at start: %v", f.calls[3])
	}
}

func TestHistoryAllStopsAfterEmptyChunks(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	f := &fakeFetcher{sessions: []wattpilot.Session{session("1_a", now.Add(-40*24*time.Hour))}}
	_, err := wattpilot.History(context.Background(), f, "k", now, wattpilot.HistoryOptions{Chunk: 30 * 24 * time.Hour, MaxEmpty: 3})
	if err != nil {
		t.Fatal(err)
	}
	// chunk 1 empty, chunk 2 holds the session, then 3 empty chunks end the walk
	if len(f.calls) != 5 {
		t.Errorf("%d requests", len(f.calls))
	}
}

func TestHistoryAllEndsAtEarliest(t *testing.T) {
	now := time.Date(2020, 3, 1, 0, 0, 0, 0, time.UTC)
	f := &fakeFetcher{}
	if _, err := wattpilot.History(context.Background(), f, "k", now, wattpilot.HistoryOptions{Chunk: 30 * 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	if last := f.calls[len(f.calls)-1]; !last[0].Equal(wattpilot.EarliestHistory) {
		t.Errorf("last request %v", last)
	}
}

func TestHistoryDeduplicatesAndFailsAsWhole(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	boundary := now.Add(-30 * 24 * time.Hour) // inside both neighbouring chunks, as the ranges touch
	f := &fakeFetcher{sessions: []wattpilot.Session{session("1_a", boundary)}}
	got, err := wattpilot.History(context.Background(), f, "k", now, wattpilot.HistoryOptions{Start: now.Add(-60 * 24 * time.Hour), Chunk: 30 * 24 * time.Hour})
	if err != nil || len(got) != 1 {
		t.Errorf("got %d sessions, %v", len(got), err)
	}
	f = &fakeFetcher{failAt: 2}
	if got, err = wattpilot.History(context.Background(), f, "k", now, wattpilot.HistoryOptions{Start: now.Add(-90 * 24 * time.Hour), Chunk: 30 * 24 * time.Hour}); err == nil || got != nil {
		t.Errorf("expected failure without partial result, got %v %v", got, err)
	}
	if _, err = wattpilot.History(context.Background(), f, "k", now, wattpilot.HistoryOptions{}); err == nil {
		t.Error("expected error for chunk 0")
	}
}
