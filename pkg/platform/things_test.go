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

package platform_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/internal/testexport"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/platform"
	"github.com/SENERGY-Platform/models/go/models"
)

func TestDeviceByLocalId(t *testing.T) {
	repo := testexport.NewRepository(t)
	client := platform.New(repo.URL)
	if _, err := client.DeviceByLocalId(context.Background(), "wattpilot-1"); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("expected not found, got %v", err)
	}
	repo.Register("wattpilot-1")
	d, err := client.DeviceByLocalId(context.Background(), "wattpilot-1")
	if err != nil || d.Id != "urn:infai:ses:device:wattpilot-1" {
		t.Errorf("%+v %v", d, err)
	}
	if got := repo.Requests[len(repo.Requests)-1]; got != "GET /device-repository/local-devices/wattpilot-1" {
		t.Errorf("request %q", got)
	}
}

func TestThingsAndLinks(t *testing.T) {
	ctx := context.Background()
	repo := testexport.NewRepository(t)
	client := platform.New(repo.URL)
	for i := 0; i < 250; i++ {
		if _, err := client.CreateThing(ctx, models.Thing{Name: fmt.Sprintf("t%d", i), Attributes: []models.Attribute{{Key: "wattpilot/vehicle", Value: fmt.Sprint(i)}}}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := client.ListThings(ctx, nil)
	if err != nil || len(all) != 250 {
		t.Fatalf("%d things, %v", len(all), err)
	}
	from := time.UnixMilli(1000)
	until := time.UnixMilli(2000)
	if err = client.AddDeviceLink(ctx, all[0].Id, platform.DeviceLink{DeviceId: "dev", From: from, Until: &until}); err != nil {
		t.Fatal(err)
	}
	linked, err := client.ListThings(ctx, []string{"dev"})
	if err != nil || len(linked) != 1 || len(linked[0].DeviceLinks) != 1 || !linked[0].DeviceLinks[0].From.Equal(from) {
		t.Fatalf("%+v %v", linked, err)
	}
	// the same period on another thing is an overlap
	err = client.AddDeviceLink(ctx, all[1].Id, platform.DeviceLink{DeviceId: "dev", From: time.UnixMilli(1500), Until: &until})
	if !errors.Is(err, platform.ErrOverlap) {
		t.Errorf("expected overlap, got %v", err)
	}
	// periods that touch do not overlap
	next := time.UnixMilli(3000)
	if err = client.AddDeviceLink(ctx, all[1].Id, platform.DeviceLink{DeviceId: "dev", From: until, Until: &next}); err != nil {
		t.Errorf("touching period: %v", err)
	}
	// one thing may be linked to two devices at the same time
	if err = client.AddDeviceLink(ctx, all[0].Id, platform.DeviceLink{DeviceId: "dev2", From: from, Until: &until}); err != nil {
		t.Errorf("second device: %v", err)
	}
	repo.RejectLinks = "a graph contains thing x and device y"
	err = client.AddDeviceLink(ctx, all[2].Id, platform.DeviceLink{DeviceId: "dev3", From: from, Until: &until})
	if !errors.Is(err, platform.ErrRejected) || errors.Is(err, platform.ErrOverlap) {
		t.Errorf("expected rejected, got %v", err)
	}
}

func TestCreateThingSendsNoId(t *testing.T) {
	repo := testexport.NewRepository(t)
	thing, err := platform.New(repo.URL).CreateThing(context.Background(), models.Thing{Name: "x"})
	if err != nil || thing.Id == "" {
		t.Errorf("%+v %v", thing, err)
	}
}
