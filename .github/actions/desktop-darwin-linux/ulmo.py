"""Convert only the unsigned, single-table HFS+ images from the pinned mkdmg.

Zapp v1.7.1 pkg/udif/udif.go defines the block table and trailer layout.
Keep its sector map and volume checksums. Only the data fork, its CRC and
the offsets into the new file change. Native Mac builds already use ULMO.
"""
import lzma
import plistlib
import struct
import zlib

from verify import require

ZERO, RAW, ZLIB, XZ, END = 0, 1, 0x80000005, 0x80000008, 0xFFFFFFFF
RUN = struct.Struct(">IIQQQQ")
HEADER = 204


def convert_to_ulmo(source, destination):
    image = source.read_bytes()
    trailer = bytearray(image[-512:])
    require(trailer[:4] == b"koly" and not any(trailer[296:312]), "Expected unsigned DMG")
    start, size = struct.unpack_from(">QQ", trailer, 216)
    require(start + size == len(image) - 512 and
            struct.unpack_from(">QQ", trailer, 24) == (0, start), "Unexpected DMG data fork")
    data = memoryview(image)[:start]
    require(struct.unpack_from(">III", trailer, 80) == (2, 32, zlib.crc32(data)), "Bad DMG data CRC")

    plist = plistlib.loads(image[start:start + size])
    entry, = plist["resource-fork"]["blkx"]
    table = bytearray(entry["Data"])
    sectors, = struct.unpack_from(">Q", trailer, 492)
    count, = struct.unpack_from(">I", table, 200)
    require(table[:4] == b"mish" and struct.unpack_from(">QQQ", table, 8) == (0, sectors, 0)
            and len(table) == HEADER + count * RUN.size, "Expected one whole-disk block table")
    require(struct.unpack_from(">III", trailer, 352) == (2, 32, zlib.crc32(table[72:76])),
            "Bad DMG master CRC")

    result = bytearray()
    offset = sector = crc = 0
    for i in range(count):
        pos = HEADER + i * RUN.size
        kind, _, first, length, src, size = RUN.unpack_from(table, pos)
        require((first, src) == (sector, offset), "Noncontiguous DMG run")
        if i == count - 1:
            require((kind, length, size) == (END, 0, 0), "Missing DMG terminator")
            RUN.pack_into(table, pos, END, 0, sector, 0, len(result), 0)
            break
        require(0 < length <= 2048 and kind in (ZERO, RAW, ZLIB), "Unexpected mkdmg block")
        payload = data[src:src + size]
        if kind == ZLIB:
            raw = zlib.decompress(payload)
            # Apple stores one independent XZ stream per 1 MiB run, without an XZ check.
            payload = lzma.compress(raw, check=lzma.CHECK_NONE, filters=[
                {"id": lzma.FILTER_LZMA2, "dict_size": 1 << 20},
            ])
            require(lzma.decompress(payload) == raw, "ULMO block failed round trip")
            kind = XZ
        elif kind == ZERO:
            require(size == 0, "Unexpected zero-fill data")
            raw = bytes(length * 512)
        else:
            raw = payload
        require(len(raw) == length * 512, "Wrong DMG block size")
        crc = zlib.crc32(raw, crc)
        RUN.pack_into(table, pos, kind, 0, first, length, len(result), len(payload))
        result.extend(payload)
        offset += size
        sector += length

    require(sector == sectors and offset == start and
            struct.unpack_from(">III", table, 64) == (2, 32, crc), "Bad DMG volume or CRC")
    entry["Data"] = bytes(table)
    xml = plistlib.dumps(plist, sort_keys=False)
    struct.pack_into(">Q", trailer, 32, len(result))
    struct.pack_into(">I", trailer, 88, zlib.crc32(result))
    struct.pack_into(">QQ", trailer, 216, len(result), len(xml))
    result.extend(xml)
    result.extend(trailer)
    destination.write_bytes(result)
    print(f"DMG UDZO -> ULMO: {len(image)} -> {len(result)} bytes")
