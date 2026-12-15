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
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Timezone is passed to the export, which formats the display columns with it. The connector only uses the Unix columns.
const Timezone = "Europe/Berlin"

const maxBody = 20 << 20

// Client reads the export. It only issues GET requests on the export endpoint ("direct_json"); no other endpoint
// of the Wattpilot cloud is used, in particular none that queries the state of the wallbox.
type Client struct {
	endpoint string
	http     *http.Client
	logger   *slog.Logger
}

// WithLogger logs the entries of a response that were left out. The logs name the entry by position and
// session identifier only.
func (c *Client) WithLogger(l *slog.Logger) *Client {
	c.logger = l
	return c
}

// New creates a client for the export endpoint, e.g. https://data.wattpilot.io/api/v1/direct_json.
func New(endpoint string) *Client {
	return &Client{
		endpoint: endpoint,
		http: &http.Client{
			Timeout: 60 * time.Second,
			// a redirect would send the export key to another location
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Sessions returns the sessions that started in [from, to]. Errors never contain the key or the URL.
func (c *Client) Sessions(ctx context.Context, key string, from, to time.Time) ([]Session, error) {
	query := url.Values{
		"e":        {key},
		"from":     {strconv.FormatInt(from.UnixMilli(), 10)},
		"to":       {strconv.FormatInt(to.UnixMilli(), 10)},
		"timezone": {Timezone},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return nil, Redact(err, key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, Redact(err, key)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("export request failed with status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, Redact(err, key)
	}
	if len(body) > maxBody {
		return nil, errors.New("export response too large")
	}
	sessions, invalid, err := ParseEntries(body)
	if err != nil {
		return nil, Redact(err, key)
	}
	if c.logger != nil {
		for _, i := range invalid {
			c.logger.Warn("export entry ignored", "index", i.Index, "session", i.Identifier, "reason", i.Reason)
		}
	}
	return sessions, nil
}

// Redact returns an error that carries the message of err without URLs and without the key. A transport
// error of net/http contains the full request URL, which holds the key as query parameter.
func Redact(err error, key string) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	msg := err.Error()
	if key != "" {
		for _, k := range []string{key, url.QueryEscape(key), url.PathEscape(key)} {
			msg = strings.ReplaceAll(msg, k, "<redacted>")
		}
	}
	msg = urlPattern.ReplaceAllString(msg, "<url>")
	return &redactedError{msg: msg, cause: errors.Is(err, context.Canceled), deadline: errors.Is(err, context.DeadlineExceeded)}
}

var urlPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`)

// redactedError keeps the message and the context state of the original, but not the original,
// so no wrapped *url.Error can be printed with %v or %+v later.
type redactedError struct {
	msg      string
	cause    bool
	deadline bool
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Is(target error) bool {
	return (target == context.Canceled && e.cause) || (target == context.DeadlineExceeded && e.deadline)
}
