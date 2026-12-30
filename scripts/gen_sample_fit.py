#!/usr/bin/env python3
"""Generates testdata/fit/sample.zip, a fully synthetic FIT activity.

Nothing in the file comes from a real recording: it is a 50-minute, 4 km walk
in four laps, on a straight track that starts near 0.01/0.01 degrees. The
numbers match testdata/api/activity.json.

Usage: python3 scripts/gen_sample_fit.py testdata/fit/sample.zip
"""
import datetime
import struct
import sys
import zipfile

FIT_EPOCH = datetime.datetime(1989, 12, 31, tzinfo=datetime.timezone.utc)
START = int((datetime.datetime(2026, 12, 9, 4, 0, tzinfo=datetime.timezone.utc) - FIT_EPOCH).total_seconds())
ACTIVITY_ID = 1000000001
DURATION_S = 3000
STEP_S = 5
LAPS = 4
DISTANCE_M = 4000
SPEED_MM_S = DISTANCE_M * 1000 // DURATION_S
WALKING = 11

# FIT base types: number -> struct format.
ENUM, UINT8, UINT16, SINT32, UINT32 = 0x00, 0x02, 0x84, 0x85, 0x86
FORMATS = {ENUM: "B", UINT8: "B", UINT16: "H", SINT32: "i", UINT32: "I"}

CRC_TABLE = [0x0000, 0xCC01, 0xD801, 0x1400, 0xF001, 0x3C00, 0x2800, 0xE401,
             0xA001, 0x6C00, 0x7800, 0xB401, 0x5000, 0x9C01, 0x8801, 0x4400]


def crc16(data):
    crc = 0
    for byte in data:
        for nibble in (byte & 0xF, byte >> 4):
            crc = (crc >> 4) ^ CRC_TABLE[crc & 0xF] ^ CRC_TABLE[nibble]
    return crc


def message(num, rows):
    """Encodes one definition and its data messages. Each row is a list of
    (field number, base type, value) with the same fields in the same order."""
    fields = rows[0]
    out = struct.pack("<BBBHB", 0x40, 0, 0, num, len(fields))
    for field, base, _ in fields:
        out += struct.pack("<BBB", field, struct.calcsize(FORMATS[base]), base)
    for row in rows:
        out += b"\0" + b"".join(struct.pack("<" + FORMATS[base], value) for _, base, value in row)
    return out


def semicircles(degrees):
    return round(degrees * 2 ** 31 / 180)


def altitude(metres):
    return round((metres + 500) * 5)


def record(t):
    position = semicircles(0.01 + t / STEP_S * 0.00001)
    return [
        (253, UINT32, START + t),
        (0, SINT32, position),
        (1, SINT32, position),
        (5, UINT32, DISTANCE_M * 100 * t // DURATION_S),
        (73, UINT32, SPEED_MM_S),
        (78, UINT32, altitude(100 + (t // 60) % 10)),
        (3, UINT8, 105 + (t // 30) % 11),
        (4, UINT8, 52),
    ]


def summary(start, duration, distance):
    """Fields shared by lap and session messages."""
    return [
        (253, UINT32, start + duration),
        (2, UINT32, start),
        (7, UINT32, duration * 1000),
        (8, UINT32, duration * 1000),
        (9, UINT32, distance * 100),
    ]


def lap(index):
    duration = DURATION_S // LAPS
    return [(254, UINT16, index)] + summary(START + index * duration, duration, DISTANCE_M // LAPS) + [
        (110, UINT32, SPEED_MM_S),
        (15, UINT8, 110),
        (16, UINT8, 115),
        (17, UINT8, 52),
        (21, UINT16, 5),
        (25, ENUM, WALKING),
    ]


def build():
    end = START + DURATION_S
    body = message(0, [[(0, ENUM, 4), (1, UINT16, 255), (2, UINT16, 0), (4, UINT32, START)]])  # file_id
    body += message(20, [record(t) for t in range(0, DURATION_S + 1, STEP_S)])
    body += message(19, [lap(i) for i in range(LAPS)])
    body += message(18, [[(254, UINT16, 0)] + summary(START, DURATION_S, DISTANCE_M) + [
        (5, ENUM, WALKING), (6, ENUM, 0), (16, UINT8, 110), (17, UINT8, 130), (25, UINT16, 0), (26, UINT16, LAPS)]])
    body += message(34, [[(253, UINT32, end), (0, UINT32, DURATION_S * 1000), (1, UINT16, 1), (2, ENUM, 0)]])  # activity
    header = struct.pack("<BBHI4s", 14, 0x20, 2132, len(body), b".FIT")
    header += struct.pack("<H", crc16(header))
    return header + body + struct.pack("<H", crc16(header + body))


def main(path):
    # A fixed timestamp keeps the archive reproducible.
    info = zipfile.ZipInfo("%d_ACTIVITY.fit" % ACTIVITY_ID, date_time=(2026, 1, 1, 0, 0, 0))
    info.compress_type = zipfile.ZIP_DEFLATED
    with zipfile.ZipFile(path, "w") as archive:
        archive.writestr(info, build())


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: gen_sample_fit.py OUT.zip")
    main(sys.argv[1])
