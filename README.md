![Local SolaX Relay](docs/social-preview.png)

# Local SolaX Relay

Read the live data of your own SolaX micro-inverters on your own network, and decide whether the SolaX cloud may see it.

SolaX X1-Micro inverters send their data to `mqtt001.solaxcloud.com` over MQTT and TLS. They offer no local interface. This relay sits between the inverters and the cloud:

![How the data travels: inverters, your DNS server, solax-relay, the SolaX cloud, SQLite and the dashboard](docs/architecture.png)

- **Forward mode:** the relay decrypts the connection, stores every message, and forwards it to the cloud. The cloud keeps working as before.
- **Local mode:** the relay answers the inverter itself, the way the cloud does. Nothing goes to SolaX. The inverter keeps working and keeps sending data every 5 minutes.
- **Dashboard and API:** current power, a chart of today, every message with a payload viewer, and JSON for scripts.

![The dashboard with sensitive data hidden](docs/screenshots/dashboard.png)

This is an unofficial tool for your own devices on your own network. It is not affiliated with SolaX. It was built and tested on the X1-Micro-4in1-G2 only. Other models may use other frame layouts (see `docs/protocol.md`).

## Requirements

- A Linux host (a small VM or LXC is enough) in the same network as the inverters, or one they can reach. It needs 512 MB RAM and a fixed IP address.
- A DNS server that can answer one name differently for chosen clients (AdGuard Home, Pi-hole, dnsmasq, UniFi, and others).
- Go 1.27 or newer, only if you build from source (see `go.mod`). The binary has no other dependencies.
- Ports 1883, 8883 and 443 free on the host, and 8080 for the dashboard.

## Quick start

1. **Get the binary.** Download it from the [latest release](https://github.com/edgarsilva/local-solax-relay/releases/latest) (`linux-amd64` or `linux-arm64`) and check it against the checksum file:

   ```
   curl -LO https://github.com/edgarsilva/local-solax-relay/releases/latest/download/solax-relay-linux-amd64
   curl -LO https://github.com/edgarsilva/local-solax-relay/releases/latest/download/SHA256SUMS
   sha256sum --ignore-missing -c SHA256SUMS
   mv solax-relay-linux-amd64 solax-relay && chmod +x solax-relay
   ```

   Or build it from source:

   ```
   CGO_ENABLED=0 go build -trimpath -o solax-relay .
   ```

   `make release` builds both release binaries and the checksum file into `dist/`.

2. **Run** (as root, or give the binary `CAP_NET_BIND_SERVICE`). Create a login first; the dashboard shows every message your inverters send:

   ```
   (umask 077; printf 'admin:%s\n' "$(head -c 24 /dev/urandom | base64 | tr -d '/+=')" > web-auth)
   ./solax-relay -db ./relay.db -tz Europe/Madrid -web :8080 -web-auth-file ./web-auth
   ```

   Without `-web`, the dashboard listens on `127.0.0.1:8080` only. The relay refuses to listen on any other address without `-web-auth-file`.

   The relay creates a self-signed certificate next to the database on the first start.

3. **Point the inverters at the relay.** Add a DNS rewrite for `mqtt001.solaxcloud.com` that returns the relay's IP address, **only for the inverters**. Examples:

   - AdGuard Home, in *Custom filtering rules*:
     `||mqtt001.solaxcloud.com^$dnsrewrite=192.0.2.50,client=192.0.2.101|192.0.2.102`
   - dnsmasq, with the inverters on their own tag or VLAN: `address=/mqtt001.solaxcloud.com/192.0.2.50`

   Give the inverters fixed DHCP leases. The relay keys its settings by their IP address.

   The relay connects to the cloud by IP address (`-upstream`), so a rewrite of the name can never loop back to the relay. If SolaX changes that address, set the new one with `-upstream`.

4. **Make the inverters reconnect.** An inverter looks up the name only when it opens a connection. Restart it, or disconnect it from Wi-Fi for a moment. It then connects to the relay.

5. **Open the dashboard** at `http://<relay-ip>:8080/` and log in with the user and password from the file.

### Do the inverters appear by themselves?

Yes. An inverter shows up after its first live frame, which arrives within 5 minutes of connecting. You do not register it. The card shows the serial number. Give it a friendly name with `-names 192.0.2.101=Roof-East,192.0.2.102=Roof-West`.

The DNS rewrite decides which devices use the relay. An inverter without the rewrite keeps talking to the cloud directly and never appears.

## Set up with an AI agent

Give your coding agent `docs/agent-setup.md`. It lists the steps, what the agent must ask you first, and the evidence to collect.

## Cutting the cloud

Each inverter card has a **Cut the cloud** switch.

- On: the relay answers that inverter itself. The relay closes its open connection, the inverter reconnects within seconds, and from then on nothing goes to SolaX.
- Off: the relay forwards that inverter to the cloud again.

The choice is stored in the database and survives restarts. The switch is also available at start-up with `-local-clients 192.0.2.101`.

What the relay answers in local mode: CONNACK, SUBACK, PUBACK, PINGRESP and the time reply (`respsynctime`) with the current time in the `-tz` zone. In 1 hour of captured traffic the cloud sent nothing else. Capture a day in forward mode first and check the **frame shapes** page (`/shapes`) for any other message from the cloud before you cut.

The SolaXCloud app and portal stop updating for a cut inverter. Firmware updates through the cloud stop too.

To go back, switch the card off. If the relay is down, remove the DNS rewrite and the inverters talk to the cloud directly.

## Dashboard

| Part | What it shows |
|---|---|
| Right now | total AC power, energy today, chart of today in 5-minute steps |
| Inverters | power, grid voltage, frequency, temperature, energy today, mode, age of the last frame, the cloud switch |
| How the data travels | the path of the data, with the power of the forwarded and the local inverters |
| Messages | the latest 20 MQTT messages of the last 24 hours (**See all messages** opens the full history, 50 per page); **View** opens the decoded values, JSON, hex and the packet dump. Click the title to hide the list |
| Connections | the latest 20 connections of the last 24 hours (**See all connections** opens the full history, 50 per page; open by default, click the title to hide); open one to see its latest 60 frames |
| Eye button | hides IP addresses and serial numbers (and the hex dumps) in the page, for screenshots; the JSON API is not changed |
| Frame shapes (`/shapes`) | one row per kind of frame ever seen: direction, type, topic, sizes, count |

The refresh buttons (5s to 5m) set how often the page reloads. The inverters send new data every 5 minutes, so a short interval only shows the age of the data.

## Command line

| Flag | Default | Meaning |
|---|---|---|
| `-db` | `solax-relay.db` | SQLite database file |
| `-web` | `127.0.0.1:8080` | dashboard and API address; a non-loopback address needs `-web-auth-file` |
| `-web-auth-file` | none | file with `user:password`; turns on HTTP basic auth |
| `-ports` | `1883,8883,443` | listen ports, forwarded to the same port upstream |
| `-tls-ports` | `8883` | ports where TLS is decrypted (empty: no decryption, no payloads) |
| `-upstream` | `47.254.152.103` | address of the SolaX cloud broker |
| `-cert-dir` | directory of `-db` | holds the relay certificate files |
| `-names` | none | `ip=label` pairs for the dashboard |
| `-local-clients` | none | source IPs answered locally from the start |
| `-store-credentials` | off | store the MQTT user name and password of the inverters as sent (masked by default) |
| `-tz` | `Local` | time zone sent to the inverters and used for "today" |
| `-retain` | `336h` | keep non-telemetry frames this long |
| `-retain-telemetry` | `8760h` | keep live data frames this long |

## JSON API

All routes need the basic-auth login when `-web-auth-file` is set.

```
curl -u user:password http://relay:8080/api/inverters
```

| Route | Returns |
|---|---|
| `GET /api/inverters` | total power, energy today, and per inverter: `ac_power_w`, `grid_voltage_v`, `frequency_hz`, `energy_today_kwh`, `temperature_c`, `ac_current_a`, `energy_total_kwh`, `rated_power_w`, `mdsp_version`, `communication_version`, `channels` (per panel input: `voltage_v`, `current_a`, `power_w`, `energy_today_kwh`, `energy_total_kwh`), `mode`, `cloud_cut`, `age_s` and the raw `words` |
| `GET /api/series?days=n` | stored live points (time, serial, power, energy, temperature); `days` is 1 to 31 |
| `GET /api/frames?publish=1&limit=<n>&after=<id>&conn=<id>` | MQTT messages with topic and payload (hex, text, JSON). `limit` is 1 to 200 (default 100). Newest first; with `after`, oldest first |
| `GET /metrics` | Prometheus text format, see [Prometheus and Grafana](#prometheus-and-grafana) |
| `POST /api/inverters/<ip>/cloud-cut` | body `{"cut": true}` or `{"cut": false}`; content type must be `application/json` |

## Home Assistant

Home Assistant can read the relay today by polling the JSON API. Use a REST sensor in `configuration.yaml`:

```yaml
sensor:
  - platform: rest
    name: Solar power
    resource: http://relay-host:8080/api/inverters
    authentication: basic
    username: admin
    password: !secret solax_relay_password
    value_template: "{{ value_json.total_ac_power_w }}"
    unit_of_measurement: W
    device_class: power
    state_class: measurement
    scan_interval: 300
```

Use `value_json.energy_today_kwh` for the energy of the day (`device_class: energy`, `unit_of_measurement: kWh`, `state_class: total_increasing`). The inverters send new values every 5 minutes, so a shorter `scan_interval` adds nothing.

## Settings page

The cog button at the top right of every page opens `/settings`. It has one section for each way to export the data:

- **MQTT and Home Assistant:** broker, user, password and topic prefixes. The section shows if the relay is connected.
- **OpenTelemetry and Grafana:** the collector address and optional headers. The section shows the result of the last export.
- **Prometheus and JSON API:** always on, with the address to use.

![The settings page with MQTT and OpenTelemetry set up](docs/screenshots/settings.png)

A saved change starts at once, without a restart. The relay keeps the password and the headers in its database and never shows them again. Leave the field empty to keep the saved value. If you start the relay with `-mqtt` or `OTEL_EXPORTER_OTLP_ENDPOINT`, that section is read-only and says where the value comes from. If you use `-web-auth-file`, the page needs the same login as the dashboard. The dashboard uses plain HTTP, so the login and the settings you type can be read on your network. Put it behind a TLS proxy if other people use that network. Without `-web-auth-file` the relay answers only to loopback host names.

## MQTT and Home Assistant

The relay can publish every live frame to your own MQTT broker, with Home Assistant discovery. Each inverter shows up as a device with its sensors, without any YAML.

Create a separate broker user for the relay. With the Mosquitto add-on of Home Assistant, that is a Home Assistant user.

### Set it up in the dashboard

1. Click the cog button at the top right and find **MQTT and Home Assistant**.
2. Tick **Publish to MQTT**.
3. Type the **Broker address**, for example `tcp://192.0.2.10:1883`, and the **User** and **Password** of the broker user you made for the relay.
4. Leave the two prefixes empty to use `solax-relay` and `homeassistant`. Change them only if your broker or Home Assistant uses other prefixes.
5. Click **Save MQTT**. The status line shows `connecting`, then `connected`, and `connected, last publish` with the time after the next live frame. A wrong address or login shows `cannot connect:` with the reason.
6. In Home Assistant, open Settings, Devices & services, MQTT. Each inverter shows up as a device.

![The MQTT and Home Assistant settings, connected to the broker](docs/screenshots/settings-mqtt.png)

The password is saved in the relay database and is never shown again. To change another field, leave the password empty. To remove it, tick **Remove the saved password**.

### Set it up with flags

| Flag | Meaning |
|---|---|
| `-mqtt tcp://host:1883` | broker address. Setting it turns the publisher on |
| `-mqtt-auth-file` | file with `user:password`, in the same format as `-web-auth-file` |
| `-mqtt-prefix` | prefix of the state topics, default `solax-relay` |
| `-mqtt-discovery-prefix` | Home Assistant discovery prefix, default `homeassistant` |

Keep the login file readable only by root and the relay user.

### Topics

- `solax-relay/status` is `online` while the relay runs. The broker sets it to `offline` if the relay stops (last will).
- `solax-relay/<serial>/state` is the retained JSON of one inverter, sent after each live frame: AC values, temperature, energy, rated power, firmware versions, cloud-cut state and a `channels` object with the values of each panel input.
- `homeassistant/<type>/solax_<serial>_<key>/config` are the retained discovery messages: AC power, grid voltage, current and frequency, two temperatures, energy today and total, the five values of each panel input and a diagnostic "Cloud cut" sensor.

Power, voltage, current, frequency and temperature expire after 11 minutes, so Home Assistant shows them as unavailable at night. The energy sensors use `total_increasing`, so they work in the Home Assistant Energy dashboard. When the connection to the broker drops, the relay reconnects and publishes everything again. A slow or unreachable broker never blocks the inverters.

## Prometheus and Grafana

`GET /metrics` serves Prometheus text format behind the same login. Every metric has the labels `serial` and `name`. Panel inputs also have `input` (1 to 4).

| Metric | Meaning |
|---|---|
| `solax_ac_power_watts`, `solax_grid_voltage_volts`, `solax_ac_current_amps`, `solax_grid_frequency_hertz` | AC output of an inverter |
| `solax_temperature_celsius` (label `sensor`) | temperature as the inverter reports it |
| `solax_input_power_watts`, `solax_input_voltage_volts`, `solax_input_current_amps` | one panel input |
| `solax_energy_today_kwh`, `solax_input_energy_today_kwh` | energy produced today |
| `solax_energy_produced_kwh_total`, `solax_input_energy_produced_kwh_total` | lifetime energy (counters) |
| `solax_data_age_seconds` | seconds since the last live frame |
| `solax_cloud_cut` | 1 when the relay answers the inverter itself |
| `solax_rated_power_watts`, `solax_info` | rated power; firmware versions as labels |
| `solax_relay_stored_connections`, `solax_relay_stored_frames` | database size |

The live values (power, voltage, current, frequency, temperature and the per-input values) are left out when the last frame is older than 11 minutes, so graphs show a gap at night. The energy values stay. The inverters report every 5 minutes, so scrape every 30 to 60 seconds at most.

Scrape config:

```yaml
scrape_configs:
  - job_name: solax-relay
    scrape_interval: 30s
    metrics_path: /metrics
    basic_auth:
      username: admin
      password_file: /etc/prometheus/solax-relay-password
    static_configs:
      - targets: ["relay-host:8080"]
```

### Push to an OpenTelemetry collector (Grafana LGTM)

The relay can also push its metrics by itself, with OTLP over HTTP. It exports right after each live frame is stored (the inverters report every 5 minutes, and the three frames of a round arrive within seconds, so you get one export per round) and once every 5 minutes as a heartbeat. The export is off until you set it up in the dashboard or with the standard OpenTelemetry variables.

#### Set it up in the dashboard

1. Click the cog button at the top right and find **OpenTelemetry and Grafana**.
2. Tick **Push to OpenTelemetry**.
3. Type the **Collector address** (OTLP over HTTP, port 4318 by default), for example `http://192.0.2.20:4318`.
4. If the collector needs a login, type the **Headers**, for example `Authorization=Basic <base64 of user:password>`. Leave the field empty if it does not.
5. Click **Save OpenTelemetry**. The status line shows `waiting for the next frame`, then `last export ok` with the time after the next live frame. If the collector cannot be reached, it shows `export failed:` with the reason.

![The OpenTelemetry and Grafana settings after a successful export](docs/screenshots/settings-otlp.png)

The headers are saved in the relay database and are never shown again. Leave the field empty to keep them.

#### Set it up with variables


| Variable | Meaning |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | collector address, for example `http://lgtm:4318`. Setting it turns the export on |
| `OTEL_EXPORTER_OTLP_HEADERS` | optional headers, for example `Authorization=Basic <base64 of user:password>` |
| `OTEL_SERVICE_NAME` | optional, default `solax-relay`. It becomes the `job` label |
| `OTEL_METRIC_EXPORT_INTERVAL` | optional heartbeat in milliseconds, default 300000 |

With systemd, put the variables in `/etc/default/solax-relay` and run `chmod 600 /etc/default/solax-relay` if it holds a password in a header. With Docker, add them under `environment:` in `compose.yaml`. The metric names are the same as on `/metrics`. A slow or unreachable collector never blocks the inverters: the relay logs the error and tries again at the next frame.

### Grafana dashboard

`observability/grafana/dashboards/solax_relay.json` is a ready dashboard: total power, energy today and lifetime, power by inverter and by panel input, grid voltage, frequency and current, panel voltage and current, temperature, and the health of the relay. It reads a Prometheus data source with the uid `prometheus`, which is the default in `grafana/otel-lgtm`. Import it in Grafana under Dashboards, New, Import. For a stack you start yourself, `observability/grafana/provisioning/solax-relay.yaml` loads it from a mounted folder.

## Run it with Docker

The image is small (about 23 MB), runs as a non-root user and keeps the database and certificates in the `/data` volume.

```sh
echo "admin:$(openssl rand -hex 16)" > web-auth
docker compose up -d --build
```

Edit `compose.yaml` first: set `-tz` and the `-names` pairs (inverter address and label). The dashboard is on port 8080 and needs the login in `web-auth`. The inverters connect to port 8883, so point your DNS rewrite at the Docker host. Rootless Docker and Podman can hide the inverter addresses, and then names and the cloud switch do not match. Check the source addresses in the dashboard.

## Run it as a service

`deploy/solax-relay.service` is a hardened systemd unit. It reads extra flags from `/etc/default/solax-relay`:

```
useradd --system --home /var/lib/solax-relay --create-home solax
install -m 755 solax-relay /usr/local/bin/
install -m 644 deploy/solax-relay.service /etc/systemd/system/
install -d -m 755 /etc/solax-relay
(umask 027; printf 'admin:%s\n' "$(head -c 24 /dev/urandom | base64 | tr -d '/+=')" > /etc/solax-relay/web-auth)
chown root:solax /etc/solax-relay/web-auth
echo 'SOLAX_RELAY_FLAGS="-web :8080 -web-auth-file /etc/solax-relay/web-auth -tz Europe/Madrid"' > /etc/default/solax-relay
systemctl daemon-reload && systemctl enable --now solax-relay
```

After the first setup, `make deploy HOST=root@relay` (or `scripts/deploy.sh <ssh-host>`) updates the service. It builds the binary here, copies it to `/usr/local/bin/solax-relay` on the host, installs the unit file, restarts the service and prints `active`. It needs root ssh access to a Linux host with systemd. It does not create the `solax` user, the login file or `/etc/default/solax-relay`, so do the setup above once first. A restart drops the inverters for a few seconds. They reconnect by themselves. With Docker you do not need this: run `make up` on the host.

## Security notes

- The dashboard has no TLS. Turn on `-web-auth-file`, and keep the dashboard on the LAN. Do not expose port 8080 to the internet.
- The database holds every message, including the inverter serial numbers. Treat it as private. The relay overwrites the MQTT user name and password of the inverters' CONNECT packets with asterisks before it stores them (turn this off with `-store-credentials`). The real bytes still go to the cloud in forward mode, because forwarding uses the live packet, not the stored copy.
- The relay accepts connections from any address that can reach its ports and has no allowlist. Keep it on the inverters' network or behind a firewall.
- The dashboard fonts (Instrument Serif, Manrope, JetBrains Mono, SIL Open Font License 1.1) are served from the binary. The page contacts no third party.

## Development

`make help` lists the common tasks: `make build`, `make run`, `make check` (gofmt, vet and tests), `make deploy HOST=root@relay`, `make image`, `make up` and `make down`.

```
go vet ./...
go test -race -count=1 ./...
```

MIT licensed (see `LICENSE`).

Layout: `relay.go` (accept, forward, idle limits), `local.go` (cloud replies), `decode.go` (TLS and MQTT framing), `solax.go` (live frame decoder), `store.go` (SQLite), `web.go` and `web/index.html` (dashboard and API), `certs.go` (certificates). `docs/features.md` maps each feature to its test. `docs/protocol.md` describes the wire format.
