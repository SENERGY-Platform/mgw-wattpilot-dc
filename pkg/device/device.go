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

// Package device holds the mgw view of a wallbox.
package device

import (
	"github.com/SENERGY-Platform/mgw-dc-lib-go/pkg/mgw"
	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
)

// Device is the mgw view of one wallbox.
type Device struct {
	Id           string
	Name         string
	DeviceTypeId string
	Online       bool
}

func (d Device) GetInfo() mgw.DeviceInfo {
	state := mgw.Offline
	if d.Online {
		state = mgw.Online
	}
	return mgw.DeviceInfo{
		Id:         d.Id,
		Name:       d.Name,
		State:      state,
		DeviceType: d.DeviceTypeId,
		// the wallbox is the one that measures: the vehicles are linked to it, so it must not be counted as a meter of its own
		Attributes: []mgw.Attribute{{Key: devicetype.AttrNoMeter, Value: "true"}},
	}
}
