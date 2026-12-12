# Protocol notes

Observed on the X1-Micro-4in1-G2. The decoded fields marked *verified* were checked against the SolaXCloud values or against an independent meter. Fields marked *tentative* fit the data but have no independent check.

## Connection

- MQTT 3.1.1 over TLS to `mqtt001.solaxcloud.com:8883`. The client id is the inverter serial number. Keep-alive 120 s.
- It resolves the name only when it opens a connection.

## Topics (`SN` is the serial number)

| Direction | Topic | Content |
|---|---|---|
| inverter → cloud | `reqsynctime/SN` | `{"wifisn":"SN"}`, QoS 1, sent at connect |
| cloud → inverter | `respsynctime/SN` | time reply, QoS 0 (below) |
| inverter → cloud | `base/up/SN` | `{"type":2,"wifiSN":"SN","domain":"mqtts://mqtt001.solaxcloud.com","port":8883}`, QoS 1 |
| inverter → cloud | `loc/sup/SN` | `hello mqtt!` every 60 s, QoS 1 |
| inverter → cloud | `loc/tsp/SN` | binary live data, every 5 minutes at about :00:01 and :05:01, and at connect, QoS 0 |
| cloud → inverter | subscribed: `base/bdown/SN`, `base/down/SN`, `update/version/SN` | never seen carrying data |

Time reply payload. The date and time fields are local time of the site, `utc` is Unix time, `taskId` is 32 random hex characters. `offset` and `index` were the same in every reply observed from one site (`"197"` and `"16"`) and their meaning is unknown:

```
{"st":"0","month":"<m>","hour":"<h>","offset":"197","year":"<yyyy>","utc":"<unix>","index":"16","day":"<d>","taskId":"<32 hex>","minute":"<min>","second":"<s>"}
```

## Live frame `loc/tsp/SN` (168 bytes)

- Bytes 0-1: `24 24`. Bytes 2-3: length, little endian (`0xa8`). The serial number is at bytes 8-22, 37 and 65. The last 2 bytes are a checksum.
- From byte 87: 16-bit big-endian words `w0`, `w1`, and so on.

| Word | Meaning | Status |
|---|---|---|
| w2 | grid voltage, ×0.1 V | verified |
| w4 | AC power, W. Always 256 × n + a number from 105 to 117, so it moves in steps of about 256 W. The meaning of the low byte is unknown. | matches the SolaXCloud value; resolution about ±128 W |
| w5 | grid frequency, ×0.01 Hz | verified |
| w6-w9 | DC input voltage per channel, ×0.1 V | verified on four-panel units |
| w10-w12 | DC input current channels 1-3, ×0.1 A | verified (w14-w16 equal voltage × current) |
| w13 | channel 4, counts up to about 255 and wraps to 0 | not decoded |
| w14-w16 | DC input power channels 1-3, W. Sometimes 256 too high on one channel. | use voltage × current instead |
| w17 | constant 258 on four-panel units | not decoded |
| w18 | lifetime energy, ×0.1 kWh; `w18 - w20` is constant during a day | tentative |
| w19 | 256 × number of active channels (1024 or 512) | tentative |
| w20 | energy today, ×0.1 kWh | verified against an external energy meter (within a few percent) |
| w21, w22 | temperature, °C | plausible |
| w27-w30 | energy today per channel, ×0.1 kWh (sum equals w20) | verified |
| w31, w33, w35, w37 | lifetime energy per channel, ×0.1 kWh (sum equals w18); each is followed by `256` | verified |

A unit with fewer than four panels reports energy only on its used channels, and its DC voltage and current words follow a different pattern that is not decoded.
