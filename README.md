# mgw-wattpilot-dc

Device connector for the MGW (multi gateway). It reads the charging sessions of Fronius Wattpilot wallboxes from the Wattpilot portal export and provides, per wallbox, the cumulative charged energy as a meter reading. Vehicles (charging chips) are linked to the wallbox for the time of each session, so the platform can attribute the energy to the vehicle.

## What it does

- One device `wattpilot-<serial>` per export key. The serial is taken from the session data. Any number of wallboxes is supported.
- The device has the attribute `graph-provider/no-meter=true`, because the wallbox itself is not a meter in a graph. It is announced only when it changes.
- The device type is created on the platform at start if it does not exist (attribute `wattpilot/type`). Service `energy` has the root output variable `energy` with `value` (kWh float) and `time` (unix ms int). The event payload is the content of that variable, `{"value":<kWh float>,"time":<unix ms int>}`; the platform puts it under `energy`, so the service attribute `senergy/time_path=energy.time` finds the time. A payload wrapped in `{"energy":...}` would end up at `energy.energy.time`, and consumers that read the time path, such as last-value-worker, reject it.
- Per poll the connector sends the current counter. For each finished session it sends the counter at session start (`eto_start` at `startUnix`) and end (`eto_end` at `endUnix`).
- Sessions with a chip name: a vehicle thing is looked up by the attribute `wattpilot/vehicle` (normalized chip name) or created, then a device link to the wallbox is added for `[start-1ms, end+1ms)`. The link is clipped against the neighbouring sessions of the same wallbox, with identical bounds on every poll. A running session waits until it is finished.
- Sessions without a chip name get readings only. The export writes an empty name or `n/a` for them.
- A wallbox that fails is set offline with a device error. The other wallboxes are not affected. Each wallbox has its own schedule and backoff (interval doubled per failure, at most one hour).
- A vehicle that charges at several wallboxes is one thing with one link per wallbox. device-repository checks overlapping links per device only, so one thing may hold links to two devices at the same time. If the platform still refuses a link (HTTP 400), the connector logs it and skips the session.
- The export endpoint is only called with GET `direct_json`. The export key and the `link` field of the export are never logged and never part of an error message. `link` is dropped right after decoding.

## Configuration

| Variable | Default | Description |
|---|---|---|
| `EXPORT_KEYS` | | Export keys, comma separated, one per wallbox. Required. |
| `WATTPILOT_API_URL` | `https://data.wattpilot.io/api/v1/direct_json` | Export endpoint. |
| `POLL_INTERVAL` | `15m` | Poll interval per wallbox. Minimum 1 minute. |
| `LOOKBACK` | `7d` | How far back each poll reads sessions. Accepts Go durations and a `d` suffix. |
| `DEVICE_ID_PREFIX` | `wattpilot-` | Prefix of the local device id. |
| `IMPORT_FROM` | empty | History import: empty (off), `all`, a date `2026-01-31` or RFC 3339. |
| `IMPORT_CHUNK` | `180d` | Time range of one export request during the import. |
| `IMPORT_EMPTY_CHUNKS` | `1` | With `all`: stop after that many empty chunks in a row. |
| `STATE_FILE` | empty | State file, see below. Empty keeps the state in memory only. The Modfile sets `/data/state.json` on a volume. |
| `MGW_MQTT_BROKER` | | MQTT broker of the gateway. |
| `MGW_MQTT_USER`, `MGW_MQTT_PW` | | MQTT credentials, if the broker needs them. |
| `PLATFORM_API_URL` | | Base URL of the platform API, via the gateway `/device-repository` and `/device-manager`. |
| `PLATFORM_PROTOCOL_ID`, `PLATFORM_PROTOCOL_SEGMENT_ID` | | Protocol and segment used in the device type. |
| `CONNECTOR_ID` | | Connector id for the MGW library. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. |

The export keys are configuration of type secret and are masked when the configuration is printed. In the Modfile they are a plain list config, because the Modfile schema has no secret config type.

## History import

With `IMPORT_FROM` set, the connector reads the portal history once per wallbox and value of `IMPORT_FROM`, then continues with the regular poll.

- Chunking: the history is read backwards from now in ranges of `IMPORT_CHUNK`. With a date the walk stops when the date is reached. With `all` it stops after `IMPORT_EMPTY_CHUNKS` empty chunks in a row, at the latest at 2020-01-01. Only after the walk is complete the sessions are deduplicated by session identifier and planned once. A failing request fails the whole import for that wallbox, which is retried with the backoff.
- The code does not rely on a range limit of the export. The samples in `testdata` and the code give no information about one, so chunking keeps every request small whatever the API does.
- The import uses the same planning code as the regular poll, so it is idempotent for sessions with a chip: the link is the marker. A session whose link exists gets no readings and no second link.
- Readings (events) are not deduplicated by the platform. Sending them twice creates duplicate rows.
- Every reading (start and end of a session) is recorded in the state file right after it was sent, before the link is tried. A link that fails (HTTP 500, 403, 404, 409, timeout) is retried by the next poll without sending the readings again; the same holds if the end reading fails after the start reading was sent. The markers are dropped when the link exists or the session is settled. The rule is: a reading is sent if its marker is missing, and a session with a link needs no markers.
- Sessions without a chip never get a link, so they need another marker: the state file. It lists the session identifiers whose readings were sent, the sessions whose link the platform refused (400 because of an overlap or another rule such as a graph), the reading markers of sessions that wait for their link, and per wallbox the `IMPORT_FROM` value already imported. The file is JSON and written atomically. A link gives the marker on the platform for free and survives the loss of the container. A state file for chipless sessions is the smallest local state that does this. If the file is lost, readings of chipless sessions and of sessions without a link are sent again, which duplicates rows.
- A 400 with "unknown device" does not settle the session: the connector forgets its cached platform device id, looks the device up again in the next poll and retries.
- The import is recorded only if the platform has registered the device (the device-manager does that some time after the announcement) and no session waited for it. Until then every poll repeats the import walk.
- Without a state file the connector keeps the state in memory only. Every restart then repeats the readings of chipless sessions inside `LOOKBACK`. Run with the volume.
- Without a registered platform device only the counter is sent, otherwise readings of the session would be lost.

## Sessions that are ignored

- An entry of the export that is not an object of the expected shape or has no usable start time is left out and logged once per response with its position and session identifier (never its content, key or link). The other entries are used.
- A finished-looking session without `endUnix` or `eto_end`, or with an end that is not after the start, is ignored for good and reported once per run at warn level. Neither readings nor a link are made for it. A session that is still running waits silently until it has an end.

## CLI

`cmd/wattpilot-cli` prints what has to be created by hand before the connector can work, and with `-details` what the connector would do, without sending anything to the MGW. It uses the same planning code as the connector. On a platform where the gateway user may not create devices, the devices of the wallboxes are created by hand in the web UI with exactly the fields the CLI lists.

    go run ./cmd/wattpilot-cli -from all
    EXPORT_KEYS=... go run ./cmd/wattpilot-cli -from 2026-01-01 -to 2026-06-30 -json

- Keys come from the environment variable named by `-keys-env` (default `EXPORT_KEYS`) or from a file with `-keys-file`. Never as an argument.
- `-from` (`all`, a date or RFC 3339, default `all`) and `-to` set the range.
- Output: first `TO CREATE BY HAND`: the device type (created by an admin, with its JSON if missing) and per wallbox the device with name, device type, local id `wattpilot-<serial>` and attribute `graph-provider/no-meter=true`. An existing device lacking the device type or the attribute is listed as `fix`. Below it one line with what the connector then does itself. With `-details` follow per wallbox the device with attributes, device type JSON, vehicle things, links after clipping, all events in order with topic, payload and time, and a summary line with devices, things, links, events, sessions and chipless sessions with their kWh. Text by default, `-json` for JSON.
- Platform state: by default nothing exists on the platform, so everything is planned as create. With `-platform-url` and the bearer token in `PLATFORM_TOKEN` (`-token-env` changes the name) it compares read-only by GET requests and marks each entry as exists, create, fix or skip. Other HTTP methods are refused in code and by a test. The comparison uses the given token, not the gateway user's, so it does not prove that the gateway user sees the devices. A device missing on the platform is listed to create by hand, and the plan for its sessions assumes it exists. Without `-platform-url` everything is listed to create. The counter event carries the time of `-to`, default now. `-state-file` marks readings of chipless sessions as sent.

## Known limitations

- The connector polls all wallboxes one after the other under one lock. A long history import of one wallbox delays the polls of the others until it is finished.

## Build and test

    gofmt -l .
    go vet ./...
    go test -race ./...

The tests use the standard library only: fake export server, fake device-repository and the fixtures `testdata/wallbox-a.json` and `testdata/wallbox-b.json`.


The platform paths (`/device-repository/...`, `/device-manager/device-types`) were checked against the code of device-repository. They were not tried against the platform through the gateway.
