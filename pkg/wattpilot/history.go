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

package wattpilot

import (
	"context"
	"errors"
	"time"
)

// Fetcher is the part of Client that History needs.
type Fetcher interface {
	Sessions(ctx context.Context, key string, from, to time.Time) ([]Session, error)
}

// EarliestHistory is where a walk through the full history stops; the Wattpilot does not exist before.
var EarliestHistory = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

type HistoryOptions struct {
	// Start is the beginning of the history; zero means all of it, down to EarliestHistory
	Start time.Time
	// Chunk is the length of the time range of one request
	Chunk time.Duration
	// MaxEmpty ends a walk through the full history after that many empty chunks in a row. It does not apply
	// if Start is set, as the walk then runs down to Start.
	MaxEmpty int
	// Pause is waited between two requests
	Pause time.Duration
}

// History reads the sessions that started before now in chunks, newest chunk first, so one request never asks
// for more than Chunk. Whether the export limits the range of a request is not known; the chunking
// keeps the connector independent of that. The result has no duplicates by session identifier.
// An error in any chunk is an error of the whole walk, as a partial history would be planned like a complete one.
func History(ctx context.Context, f Fetcher, key string, now time.Time, o HistoryOptions) ([]Session, error) {
	if o.Chunk <= 0 {
		return nil, errors.New("history chunk must be positive")
	}
	floor := o.Start
	all := floor.IsZero()
	if all {
		floor = EarliestHistory
	}
	var result []Session
	seen := map[string]bool{}
	empty := 0
	first := true
	for to := now; to.After(floor); {
		from := to.Add(-o.Chunk)
		if from.Before(floor) {
			from = floor
		}
		if !first && o.Pause > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(o.Pause):
			}
		}
		first = false
		sessions, err := f.Sessions(ctx, key, from, to)
		if err != nil {
			return nil, err
		}
		for _, s := range sessions {
			k := s.Identifier
			if k == "" {
				k = time.UnixMilli(s.StartUnix).String()
			}
			if !seen[k] {
				seen[k] = true
				result = append(result, s)
			}
		}
		if len(sessions) == 0 {
			empty++
			if all && o.MaxEmpty > 0 && empty >= o.MaxEmpty {
				break
			}
		} else {
			empty = 0
		}
		to = from
	}
	return result, nil
}
