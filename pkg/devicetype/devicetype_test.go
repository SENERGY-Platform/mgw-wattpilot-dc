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

package devicetype_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SENERGY-Platform/mgw-wattpilot-dc/pkg/devicetype"
	"github.com/SENERGY-Platform/models/go/models"
)

var protocol = devicetype.Protocol{Id: "urn:infai:ses:protocol:p", SegmentId: "urn:infai:ses:protocol-segment:s"}

func TestDeviceTypeJSON(t *testing.T) {
	raw, err := json.Marshal(devicetype.Generate(protocol))
	if err != nil {
		t.Fatal(err)
	}
	var dt map[string]any
	if err = json.Unmarshal(raw, &dt); err != nil {
		t.Fatal(err)
	}
	if dt["name"] != "Fronius Wattpilot (MGW)" {
		t.Errorf("name %v", dt["name"])
	}
	attrs := dt["attributes"].([]any)
	if len(attrs) != 1 || attrs[0].(map[string]any)["key"] != "wattpilot/type" || attrs[0].(map[string]any)["value"] != "wattpilot" {
		t.Errorf("attributes %v", attrs)
	}
	services := dt["services"].([]any)
	if len(services) != 1 {
		t.Fatalf("%d services", len(services))
	}
	service := services[0].(map[string]any)
	if service["local_id"] != "energy" || service["interaction"] != "event" || service["protocol_id"] != protocol.Id {
		t.Errorf("service %v", service)
	}
	sattrs := service["attributes"].([]any)
	if len(sattrs) != 1 || sattrs[0].(map[string]any)["key"] != "senergy/time_path" || sattrs[0].(map[string]any)["value"] != "energy.time" {
		t.Errorf("service attributes %v", sattrs)
	}
	outputs := service["outputs"].([]any)
	if len(outputs) != 1 {
		t.Fatalf("%d outputs", len(outputs))
	}
	out := outputs[0].(map[string]any)
	if out["serialization"] != "json" || out["protocol_segment_id"] != protocol.SegmentId {
		t.Errorf("output %v", out)
	}
	root := out["content_variable"].(map[string]any)
	if root["name"] != "energy" || root["type"] != "https://schema.org/StructuredValue" {
		t.Errorf("root %v", root)
	}
	subs := root["sub_content_variables"].([]any)
	value, timeVar := subs[0].(map[string]any), subs[1].(map[string]any)
	expect := func(v map[string]any, name, typ, char, fn string) {
		t.Helper()
		if v["name"] != name || v["type"] != typ || v["characteristic_id"] != char || v["function_id"] != fn || v["aspect_id"] != "urn:infai:ses:aspect:412a48ad-3a80-46f7-8b99-408c4b9c3528" {
			t.Errorf("%s: %v", name, v)
		}
	}
	expect(value, "value", "https://schema.org/Float", "urn:infai:ses:characteristic:3febed55-ba9b-43dc-8709-9c73bae3716e", "urn:infai:ses:measuring-function:474471c3-e401-4b54-8963-53739a3b1de4")
	expect(timeVar, "time", "https://schema.org/Integer", "urn:infai:ses:characteristic:64691f8d-4909-470f-a1fa-e977ebe28684", "urn:infai:ses:measuring-function:3b4e0766-0d67-4658-b249-295902cd3290")
}

func TestEventPayloadMatchesDeviceTypeAndTimePath(t *testing.T) {
	raw, err := json.Marshal(devicetype.NewEvent(417.78, 1793597085000))
	if err != nil {
		t.Fatal(err)
	}
	// the payload is the content of the root variable, not an object holding it
	if string(raw) != `{"value":417.78,"time":1793597085000}` {
		t.Errorf("payload %s", raw)
	}
	var payload map[string]any
	if err = json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	// the platform puts the payload under the name of the root variable; consumers such as last-value-worker and
	// kafka-2-timescale then walk senergy/time_path through that message
	content := devicetype.Generate(protocol).Services[0].Outputs[0].ContentVariable
	message := map[string]any{content.Name: payload}
	var value any = message
	for _, part := range strings.Split(devicetype.TimePath, ".") {
		m, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("time path %s ends before %q in %v", devicetype.TimePath, part, message)
		}
		value = m[part]
	}
	// the time must be a number: kafka-2-timescale quotes strings before it casts them
	if _, ok := value.(float64); !ok {
		t.Errorf("time path %s finds %v in %v", devicetype.TimePath, value, message)
	}
	// the time path names the time variable of the device type
	path := strings.Split(devicetype.TimePath, ".")
	var found *models.ContentVariable
	for i := range content.SubContentVariables {
		if content.SubContentVariables[i].Name == path[1] {
			found = &content.SubContentVariables[i]
		}
	}
	if content.Name != path[0] || found == nil || found.CharacteristicId != devicetype.CharacteristicUnixMs {
		t.Errorf("time variable %+v", found)
	}
	// the payload holds exactly the variables of the device type
	if len(payload) != len(content.SubContentVariables) {
		t.Errorf("payload %v, variables %d", payload, len(content.SubContentVariables))
	}
	for _, sub := range content.SubContentVariables {
		if _, ok := payload[sub.Name]; !ok {
			t.Errorf("payload lacks %q", sub.Name)
		}
	}
}
