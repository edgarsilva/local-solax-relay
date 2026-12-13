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
| cloud → inverter | `base/bdown/SN` | commands from the SolaXCloud app: a settings read or a register write, only when a person uses the app (see Settings frames) |
| inverter → cloud | `loc/safety/SN`, `base/bup/SN` | answers to a settings read; `base/bup` also acknowledges a register write, and the inverter sends it on its own after it connects (see Settings frames) |
| cloud → inverter | subscribed: `base/down/SN`, `update/version/SN` | never seen carrying data |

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
| w17 | run mode: 0 = WaitMode, 1 = CheckMode, 2 = NormalMode; other values not seen | verified against the "Inverter status" column of the SolaXCloud daily report (3 inverters on one morning: the wait period at about 07:20-07:30 and, on one inverter, the check period at 07:30-07:35 match the frames; CheckMode was seen once) |
| w0, w23, w26 | constants or flags | not decoded |

Inputs without a panel report 0 in all their words. AC power is about 0.97 × the sum of the DC input powers.

## Version frame `loc/tsp/SN` (46 bytes)

Sent after the inverter connects. Bytes 0-1: `24 24`. Bytes 2-3: length, little endian (`0x2e`). The serial number is at bytes 8-22. Bytes 38-43: the communication module version as text (`005.00`; verified against the SolaXCloud "Communication version"). The last 2 bytes are a CRC-16 (polynomial 0x8005, initial value 0, no reflection, big endian) of all bytes before them. Checked on all 291 stored frames (59 version frames and 232 live frames) with no failures. The relay does not reject frames with a wrong checksum.

## Settings frames (`base/bdown/SN`, `base/bup/SN`, `loc/safety/SN`)

The cloud sends these only when a person opens a settings page in the SolaXCloud app. The inverter answers in less than 0.1 s. Pages that stay inside the cloud (device list, reports, rename, refresh) send nothing to the inverter. Every frame starts with `24 24`, has its total length at bytes 2-3 (little endian), and ends with the same CRC-16 as the live frame (checked on every frame listed here).

### Cloud to inverter (`base/bdown/SN`)

| Bytes | Content |
|---|---|
| 0-1 | `24 24` |
| 2-3 | total length, little endian (69 for a read, 76 for a write) |
| 4-7 | `08 03 01 30` |
| 8-21 | serial number as text |
| 22-29 | `00 00 00 00 00 00 00 04` |
| 30-61 | request token: 32 hex characters, new for every request, repeated by the inverter in its answer |
| 62- | command block (below) |
| last 2 | CRC-16, big endian |

Command block of a settings read (69 bytes in total): `03 00 01 00 00`.

Command block of a register write (76 bytes in total): `0a 00 02 07 00 01`, then the register address (16 bits), the byte count (`02 00`) and the value (16 bits), all little endian.

Example frames with a made-up serial number and token (the checksum is valid):

```
read   24 24 45 00 08 03 01 30 | SX0000TEST001A | 00 00 00 00 00 00 00 04 | 0123456789abcdef0123456789abcdef | 03 00 01 00 00 | bd 42
write  24 24 4c 00 08 03 01 30 | SX0000TEST001A | 00 00 00 00 00 00 00 04 | 0123456789abcdef0123456789abcdef | 0a 00 02 07 00 01 64 00 02 00 d2 04 | 66 d9
```

The write example sets register `0x0064` to 1234.

### What each page sends

| Page in the app | Frames |
|---|---|
| Base settings (open) | one settings read |
| Advanced settings, super settings (open and enter the password) | a write of the password to register `0x0000`, then a settings read 1.4 s later |
| Save of a field | one register write |
| Remote settings, safety, reports, manage, refresh, edit device | none |

A second kind of request went to all inverters of the site at once on some page changes. Its payload is 47 bytes and has no serial number: `24 24 2f 00 01 03`, a 32-character token, `00 00 00 00 09 01 xx`, and the CRC. The byte `xx` was `01` in the first two rounds and `00` in the next two. Its page and meaning are not known. The inverters mostly did not answer it.

The pages with only commands show a "Confirm" button and no stored values: Reset INV Energy and WIFI/PLC Reset (advanced settings) and Reset ExtFlash (super settings). These commands were not tried.

### Registers written by the app

| Register | Field | Value |
|---|---|---|
| `0x0000` | unlock: the password of the advanced and super pages | 16 bits, sent before the page is read |
| `0x0061` | Inverter Output Switch | `1` = Startup (the other value was not tried) |
| `0x0064` | New Password | 0000-9999 |

Every write was answered by a 72-byte `base/bup` frame. Its end is `05 00 82 00 00 00 00` and the CRC; this was the same for all three registers, so it probably means "done". Writes to the grid parameters were not tried. Wrong values there can stop the inverter or break the rules of your grid operator, so test them only on your own inverter and with care.

### Settings read: `base/bup/SN` (406 bytes)

The answer to a settings read. The token starts at byte 31. From byte 64 the data is a table of 16-bit little-endian words (`w0`, `w1`, and so on). Word `n` is at byte `64 + 2n`. After a settings read, the frame is the same on every read apart from the token and the CRC. The values below were compared with the "Advanced Settings" page of the app on three inverters set to the "User Defined" safety profile (the 30 numeric fields on each unit with no difference, and the password on one unit; the password word w103 is the same on all three). The three inverters have 2, 4 and 4 panels and different outputs, and their tables are identical word for word, so panel count and output are not stored in this table. The ranges that the page prints do not limit the stored values: for example the unit used here stores UnderVoltage L3 = 90 V (range 0-44) and an upper voltage of 285 V (range 220-280).

Status: *verified* means the value occurs once in the table, so only that word can be the field. *tentative* means the value occurs in other words too, and the field is placed by the order of the page and by the groups of words that go together.

| Words | Field on the app page | Scale | Status |
|---|---|---|---|
| w15-w16 | OverVoltage L1, L2 | ×0.1 V | tentative |
| w17 | OverVoltage L3 | ×0.1 V | verified |
| w18-w20 | UnderVoltage L1, L2, L3 | ×0.1 V | tentative |
| w26-w28 | OvpTime L1, L2, L3 | ×0.01 s | tentative |
| w29-w31 | UvpTime L1, L2, L3 | ×0.01 s | tentative |
| w32-w35 | OverFreq L1, L2, UnderFreq L1, L2 | ×0.01 Hz | verified |
| w40-w43 | OfpTime L1, L2, UfpTime L1, L2 | ×0.01 s | tentative |
| w22-w25 | upper voltage, lower voltage of the reconnect group and of the connection group | ×0.1 V | tentative |
| w36-w39 | upper frequency, lower frequency of the reconnect group and of the connection group | ×0.01 Hz | tentative (the words are frequencies, see below; their group is not known) |
| w7, w8 | Reconnect Time, Checking Time | s | tentative |
| w103 | New Password | plain 16-bit number | verified |

The inverter also sends this frame on its own, without a request from the cloud. 246 of 257 frames seen in one day came this way, from all three inverters, in two bursts at the time the inverters connected (one frame about every 16 s). All of them have the same body, and it differs from the table above only in w32-w39 and w82-w84. Those words hold other frequency values (for example 54.60 Hz and 55.10 Hz in w32-w33, where the app page shows 64.60 Hz and 65.10 Hz). This shows that w32-w39 are frequency limits. Why the inverter sends other values then is not known; the cloud sent no request before these frames.

Not known:

- Which of the duplicated words belongs to the reconnect group and which to the connection group (w7 and w8, w22-w25, w36-w39). The three units used here had the same value in both groups.
- The two ObservationTime fields (value 0 on the unit used here) and the switches: Gradient Enable (twice), Island_Ctrl and Ctrl_PRatio (Disable or Enable), Mode Select (off, Over Excited, Under Excited, Fixed Q Power), and TriPhaseACMasterSet (Off or On). Every switch was in its off state, so its word is one of the many words with value 0. TripPhaseACAbnEn and FvrtHoldUpEn are shown by the app and cannot be changed. Please compare two inverters with different settings to place them.
- w21 (value 2900, that is 290.0 V on the unit used here), and all words after w43 except w103.

### Safety profile: `loc/safety/SN` (114 bytes)

Seen only after a settings read, together with `base/bup`. The data is small numbers. It is the same on every read of one inverter, and the same on all three inverters used here, apart from the serial number (at bytes 6-19 and 27-40) and the CRC. It is probably the safety profile (the app lists countries and "User Defined"), but no field is decoded.

