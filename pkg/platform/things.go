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

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/SENERGY-Platform/models/go/models"
)

// Routes of the device-repository behind the gateway, taken from its lib/api (localdevices.go, things.go):
//
//	GET  /local-devices/{local_id}
//	GET  /things?limit&offset&device_ids        (answers X-Total-Count)
//	POST /things                                (id assigned by the server)
//	POST /things/{id}/device-links              ({device_id, from, until}, half-open [from, until))
const repository = "/device-repository"

const pageSize = 100

// maxPages bounds the pagination; 1000 pages of 100 things are far more than a gateway owns.
const maxPages = 1000

var (
	ErrNotFound = errors.New("not found")
	// ErrOverlap is returned if the device-repository rejects a link because its period overlaps another link of the device.
	ErrOverlap = errors.New("device link overlaps another link of the device")
	// ErrUnknownDevice is returned if the device-repository does not know the device of a link; the id held for the
	// device is stale and the device must be looked up again.
	ErrUnknownDevice = errors.New("device unknown to the platform")
	// ErrRejected is returned for any other 400 on a link, e.g. a graph rule. The request is not repeated with the same result.
	ErrRejected = errors.New("device link rejected")
)

// StatusError is an unexpected answer of the device-repository.
type StatusError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: status %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// DeviceByLocalId reads a device of the owner of the gateway by its local id. ErrNotFound means the
// device-manager has not registered it yet.
func (c *Client) DeviceByLocalId(ctx context.Context, localId string) (models.Device, error) {
	var device models.Device
	err := c.request(ctx, http.MethodGet, repository+"/local-devices/"+url.PathEscape(localId), nil, &device, nil)
	if err == nil && device.Id == "" {
		return device, errors.New("device without id in response")
	}
	return device, err
}

// ListThings returns all things, or with deviceIds only those with a link, open or ended, to one of the devices.
// Pagination is followed until the page is short.
func (c *Client) ListThings(ctx context.Context, deviceIds []string) ([]models.Thing, error) {
	var all []models.Thing
	for page := 0; page < maxPages; page++ {
		query := url.Values{
			"limit":  {strconv.Itoa(pageSize)},
			"offset": {strconv.Itoa(page * pageSize)},
			"sort":   {"id.asc"},
		}
		if len(deviceIds) > 0 {
			query.Set("device_ids", strings.Join(deviceIds, ","))
		}
		var things []models.Thing
		var total int64 = -1
		err := c.request(ctx, http.MethodGet, repository+"/things?"+query.Encode(), nil, &things, func(h http.Header) {
			if v, err := strconv.ParseInt(h.Get("X-Total-Count"), 10, 64); err == nil {
				total = v
			}
		})
		if err != nil {
			return nil, err
		}
		all = append(all, things...)
		if len(things) < pageSize || (total >= 0 && int64(len(all)) >= total) {
			return all, nil
		}
	}
	return nil, errors.New("list things: too many pages")
}

// CreateThing creates a thing; the id of the argument must be empty. The owner is the owner of the gateway.
func (c *Client) CreateThing(ctx context.Context, thing models.Thing) (models.Thing, error) {
	var result models.Thing
	if err := c.request(ctx, http.MethodPost, repository+"/things", thing, &result, nil); err != nil {
		return thing, err
	}
	if result.Id == "" {
		return thing, errors.New("create thing: response without id")
	}
	return result, nil
}

// DeviceLink is the body of a link request.
type DeviceLink struct {
	DeviceId string     `json:"device_id"`
	From     time.Time  `json:"from"`
	Until    *time.Time `json:"until"`
}

// AddDeviceLink links the device to the thing for [From, Until). ErrOverlap is returned for the 400 the
// device-repository answers if the period overlaps another link of the device, also on another thing. "unknown device" is ErrUnknownDevice. Any other
// 400 is ErrRejected.
func (c *Client) AddDeviceLink(ctx context.Context, thingId string, link DeviceLink) error {
	err := c.request(ctx, http.MethodPost, repository+"/things/"+url.PathEscape(thingId)+"/device-links", link, nil, nil)
	var statusErr *StatusError
	if errors.As(err, &statusErr) && statusErr.Status == http.StatusBadRequest {
		if strings.Contains(statusErr.Body, "unknown device") {
			return fmt.Errorf("%w: %s", ErrUnknownDevice, statusErr.Body)
		}
		if strings.Contains(statusErr.Body, "overlap") {
			return fmt.Errorf("%w: %s", ErrOverlap, statusErr.Body)
		}
		return fmt.Errorf("%w: %s", ErrRejected, statusErr.Body)
	}
	return err
}

// request sends the request and decodes the answer; result may be nil. 404 becomes ErrNotFound.
func (c *Client) request(ctx context.Context, method, path string, body any, result any, header func(http.Header)) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseUrl+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		p, _, _ := strings.Cut(path, "?")
		return &StatusError{Method: method, Path: p, Status: resp.StatusCode, Body: string(bytes.TrimSpace(raw))}
	}
	if header != nil {
		header(resp.Header)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(raw, result)
}
