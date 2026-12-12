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

- Bytes 0-1: `24 24`. Bytes 2-3: length, little endian (`0xa8`). The serial number is at bytes 8-22, 37 and 65. The last 2 bytes are a CRC-16 (polynomial 0x8005, initial value 0, no reflection, big endian) of all bytes before them. Checked on all 291 stored frames (59 version frames and 232 live frames) with no failures. The relay does not reject frames with a wrong checksum.
- Bytes 58-59: rated power in W, little endian (2500 for these units; verified against the SolaXCloud "Rated Power" 2.5 kW). Bytes 60-61: MDSP version as two bytes, shown as `009.00` (tentative: one value seen).
- From byte 88: 16-bit little-endian words `w0`, `w1`, and so on, up to `w38`. Reading the same bytes as big-endian words from byte 87 gives wrong values.

| Word | Meaning | Status |
|---|---|---|
| w1 | grid voltage, ×0.1 V | verified against the SolaXCloud screen |
| w2 | AC current, ×0.1 A | verified against the SolaXCloud screen |
| w3 | AC power, W | verified against the SolaXCloud screen |
| w4 | grid frequency, ×0.01 Hz | plausible (about 60 Hz) |
| w5-w8 | DC voltage of inputs 1-4, ×0.1 V | verified against the SolaXCloud screen (all four inputs) |
| w9-w12 | DC current of inputs 1-4, ×0.1 A | verified against the SolaXCloud screen (all four inputs) |
| w13-w16 | DC power of inputs 1-4, W (about voltage × current) | verified against the SolaXCloud screen (all four inputs) |
| w18, w19 | lifetime energy, ×0.1 kWh, 32 bits (`w18` low, `w19` high) | verified against the SolaXCloud "Total Produced" |
| w20 | energy today, ×0.1 kWh | verified against the SolaXCloud "Daily Produced" |
| w21, w22 | temperature, °C | plausible |
| w27-w30 | energy today per input, ×0.1 kWh (sum equals w20) | verified |
| w31, w33, w35, w37 | lifetime energy per input, ×0.1 kWh, each a 32-bit value (sum equals w18-w19) | verified |
| w17 | 2 in every frame where the cloud shows "NormalMode" (20 of 20 report rows) | tentative: run mode; other values not seen yet |
| w0, w23, w26 | constants or flags | not decoded |

Inputs without a panel report 0 in all their words. AC power is about 0.97 × the sum of the DC input powers.

## Version frame `loc/tsp/SN` (46 bytes)

Sent after the inverter connects. Bytes 0-1: `24 24`. Bytes 2-3: length, little endian (`0x2e`). The serial number is at bytes 8-22. Bytes 38-43: the communication module version as text (`005.00`; verified against the SolaXCloud "Communication version"). The last 2 bytes are a CRC-16 (polynomial 0x8005, initial value 0, no reflection, big endian) of all bytes before them. Checked on all 291 stored frames (59 version frames and 232 live frames) with no failures. The relay does not reject frames with a wrong checksum.
