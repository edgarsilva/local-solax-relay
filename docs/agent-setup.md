# Agent guide: set up Local SolaX Relay

This guide is for an AI agent that sets up this project for a user. Read `README.md` first. Do the steps in order. Stop and ask the user where a step says ASK.

## Rules

- ASK before you change anything outside this project: creating a container or VM, DNS rules, router or firewall settings, device restarts, systemd units on a host, and any step that stops the inverters from reaching the SolaX cloud.
- Make a backup of a configuration file before you edit it. Tell the user how to undo each change.
- Never print the dashboard password, the MQTT credentials of the inverters, or private keys. Do not put them in logs, commits or reports.
- Do not expose port 8080 to the internet. Do not start the dashboard on a non-loopback address without `-web-auth-file`.
- Verify every step with evidence (command output, an HTTP status, a log line). Do not report a step as done without it.
- Do not cut the cloud (local mode) until the user says so, and not before the relay has run in forward mode for at least 24 hours.

## Step 0: choose the host and collect facts

First ask where the relay will run. Offer to create the host for the user:

| Option | What you do |
|---|---|
| This computer | Install the service here. Check that the inverters can reach this computer at a fixed IP address, and that it stays on. |
| A Proxmox VE host | Offer to create a small LXC container (Debian, 1 core, 512 MB RAM, 2 GB disk) or a VM. Give it a fixed IP address on a network the inverters can reach. |
| Another Linux box, a Raspberry Pi, a NAS or a Docker host | Use it as it is. Tell the user the requirements below. |

ASK before you create a container or VM, and tell the user the name, the IP address and the resources you plan to use. Do not touch other guests on the host. Verify that you can log in to the new host (for example with ssh) before you continue.

Then ask the user, or find out with their consent:

| Fact | How |
|---|---|
| Relay host: Linux, fixed IP address, 512 MB RAM, ports 1883, 8883, 443 and 8080 free | `ss -ltn`, `ip addr` |
| Inverter IP addresses (fixed DHCP leases) | router client list; the inverters are Wi-Fi clients of a SolaX module |
| DNS server and how it rewrites one name for chosen clients | AdGuard Home, Pi-hole, dnsmasq, UniFi, other |
| Time zone of the site (IANA name, for example `Europe/Madrid`) | ask |
| Network layout: are the relay and the inverters in the same VLAN? If not, which firewall rules allow the inverters to reach the relay on 8883? | ask |
| Is the relay host allowed to reach `47.254.152.103:8883` (the SolaX cloud)? | `nc -vz 47.254.152.103 8883` |

Check that the inverters really use the SolaX cloud: their DNS lookups for `mqtt001.solaxcloud.com` show in the DNS query log.

## Step 1: build

Needs Go (see `go.mod` for the version). Build on any machine and copy the binary, or build on the host:

```
CGO_ENABLED=0 go build -trimpath -o solax-relay .
go vet ./... && go test -race -count=1 ./...
```

For another CPU, set `GOOS` and `GOARCH` (for example `GOARCH=arm64` for a Raspberry Pi). Evidence: the tests print `ok`.

## Step 2: install the service (ASK first)

Follow "Run it as a service" in `README.md`: user `solax`, binary in `/usr/local/bin`, unit from `deploy/solax-relay.service`, flags in `/etc/default/solax-relay`, a random dashboard password in `/etc/solax-relay/web-auth` (mode 640, group `solax`). Set `-tz` to the site time zone. Optional: `-names <ip>=<label>,...`.

Evidence:

```
systemctl is-active solax-relay            # active
ss -ltn | grep -E ':(1883|8883|443|8080) '  # four listeners
curl -s -o /dev/null -w '%{http_code}\n' http://<relay-ip>:8080/   # 401
curl -s -o /dev/null -w '%{http_code}\n' -u "$(cat /etc/solax-relay/web-auth)" http://<relay-ip>:8080/   # 200
```

Do not print the password. Read it into a shell variable.

## Step 3: DNS rewrite (ASK first)

Add a rewrite of `mqtt001.solaxcloud.com` to the relay IP for the inverters only. Use the client scope of the DNS server. Back up its configuration first. Examples are in `README.md`. Do not rewrite the name for other clients.

Evidence: a lookup from the inverter's network returns the relay IP. For a scoped AdGuard rule, test with `dig @<dns-ip> mqtt001.solaxcloud.com` from an inverter address if you can, and from another host, which must still get the real address.

Undo: remove the rule and reload the DNS server.

## Step 4: make the inverters reconnect (ASK first)

An inverter resolves the name only when it opens a connection. Options, from least to most disruptive: wait for the next reconnect; disconnect the inverter from Wi-Fi for a moment (router "reconnect" or "kick" for that one client); power-cycle it. Do each only for the inverters the user named, and not at night when the inverters are off anyway.

Evidence, within 5 minutes:

```
journalctl -u solax-relay --since "-10min" | grep decrypted    # conn N <inverter-ip> -> :8883 decrypted
curl -s -u "$AUTH" http://<relay-ip>:8080/api/inverters        # one entry per inverter, age_s below 600
```

An inverter appears by itself after its first live frame. No registration is needed.

## Step 5: check that the cloud still works

The relay forwards by default. Ask the user to confirm that the SolaXCloud app or portal still shows current values. Compare `total_ac_power_w` from `/api/inverters` with the cloud value; they should match within a few watts.

## Step 6: capture for 24 hours or more

Leave the relay in forward mode. Then open `/shapes` in the dashboard or query `/api/frames?publish=1`. List every message the cloud sent to the inverters (direction `down`, topic `respsynctime/...` and others). If the cloud sent a message type other than the CONNACK, SUBACK, PUBACK, PINGRESP and `respsynctime` replies that local mode already answers (`local.go`), tell the user before step 7.

## Step 7: cut the cloud (optional, ASK first)

Only if the user wants it, and only after step 6.

1. Warn the user: the cloud app stops updating for that inverter, and cloud firmware updates stop.
2. Pick one inverter. Tick **Cut the cloud** on its card (or `POST /api/inverters/<ip>/cloud-cut` with `{"cut":true}` and content type `application/json`).
3. Evidence: the card mode chip says `local only`, and new live frames arrive on schedule (every 5 minutes) for at least 15 minutes (3 frames), with no errors in `journalctl -u solax-relay`.
4. If frames stop, untick the switch and report it. Do not cut the next inverter.
5. Cut the other inverters one at a time the same way.

Undo: untick the switch. If the relay is down, remove the DNS rewrite.

## Step 8: Home Assistant (optional)

Add the REST sensor from the "Home Assistant" section of `README.md`. Put the password in `secrets.yaml`, not in the sensor. Evidence: the sensor shows a value that matches the dashboard.

## Step 9: report

Give the user: the dashboard URL, where the password file is (not its content), the DNS change and how to undo it, which inverters are forwarded or local, and what you verified with which evidence. List anything you skipped.

## Troubleshooting

| Symptom | Check |
|---|---|
| No inverter appears | Does the DNS rewrite apply to the inverter's address? Did the inverter reconnect? Is port 8883 reachable from the inverter (VLAN, firewall)? |
| Connection rows show `handshake failed` | The TLS handshake failed. Look at the stored note on the frame. Check `-tls-ports` includes 8883. |
| Card shows stale (`age_s` above 660) | The inverters sleep at night. In daylight, check the relay log and that the inverter is online. |
| Dashboard refuses to start | A non-loopback `-web` address needs `-web-auth-file`. |
| Local mode inverter drops often | Check `journalctl`; look in `/shapes` for cloud messages that local mode does not answer. |
| Time in the cloud reply is wrong | Set `-tz` to the site time zone. |
