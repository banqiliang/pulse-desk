#!/usr/bin/env python3
"""Generate PulseDesk native icon assets (PNG, Apple ICNS, Windows AMD64 COFF .syso)."""
import io
import struct
import sys
from pathlib import Path
from PIL import Image, ImageDraw

ROOT = Path(__file__).resolve().parent.parent


def align4(buf: bytearray) -> None:
    rem = len(buf) % 4
    if rem:
        buf.extend(b"\x00" * (4 - rem))


def png_bytes(img: Image.Image) -> bytes:
    out = io.BytesIO()
    img.save(out, format="PNG", optimize=True)
    return out.getvalue()


def make_squircle_mask(size: int, radius_ratio: float = 0.22) -> Image.Image:
    scale = 4
    hi = size * scale
    mask = Image.new("L", (hi, hi), 0)
    draw = ImageDraw.Draw(mask)
    r = int(hi * radius_ratio)
    draw.rounded_rectangle((0, 0, hi - 1, hi - 1), radius=r, fill=255)
    return mask.resize((size, size), Image.Resampling.LANCZOS)


def build_icns(master_rgba: Image.Image) -> bytes:
    chunks = [
        (b"icp4", 16),
        (b"icp5", 32),
        (b"icp6", 64),
        (b"ic07", 128),
        (b"ic08", 256),
        (b"ic09", 512),
        (b"ic10", 1024),
    ]
    body = bytearray()
    for tag, sz in chunks:
        data = png_bytes(master_rgba.resize((sz, sz), Image.Resampling.LANCZOS))
        body.extend(tag)
        body.extend(struct.pack(">I", 8 + len(data)))
        body.extend(data)
    return b"icns" + struct.pack(">I", 8 + len(body)) + bytes(body)


def build_windows_syso_amd64(master_rgba: Image.Image) -> bytes:
    sizes = [16, 32, 48, 256]
    icon_pngs = [
        (sz, png_bytes(master_rgba.resize((sz, sz), Image.Resampling.LANCZOS)))
        for sz in sizes
    ]
    grp = bytearray(struct.pack("<HHH", 0, 1, len(icon_pngs)))
    for idx, (sz, data) in enumerate(icon_pngs, start=1):
        b_dim = 0 if sz >= 256 else sz
        grp.extend(struct.pack("<BBBBHHIH", b_dim, b_dim, 0, 0, 1, 32, len(data), idx))

    off_root = 0
    off_icon_dir = off_root + 16 + 2 * 8
    off_group_dir = off_icon_dir + 16 + len(icon_pngs) * 8
    off_icon_lang_dirs = []
    cur = off_group_dir + 16 + 8
    for _ in icon_pngs:
        off_icon_lang_dirs.append(cur)
        cur += 24
    off_group_lang_dir = cur
    cur += 24
    off_icon_data_entries = []
    for _ in icon_pngs:
        off_icon_data_entries.append(cur)
        cur += 16
    off_group_data_entry = cur
    cur += 16

    payload_buf = bytearray()
    icon_payload_offs = []
    for _, data in icon_pngs:
        while (cur + len(payload_buf)) % 4 != 0:
            payload_buf.append(0)
        icon_payload_offs.append(cur + len(payload_buf))
        payload_buf.extend(data)
    while (cur + len(payload_buf)) % 4 != 0:
        payload_buf.append(0)
    group_payload_off = cur + len(payload_buf)
    payload_buf.extend(grp)
    align4(payload_buf)

    def dir_hdr(num_id: int) -> bytes:
        return struct.pack("<IIHHHH", 0, 0, 0, 0, 0, num_id)

    def dir_entry(res_id: int, offset: int, is_dir: bool) -> bytes:
        return struct.pack("<II", res_id, (0x80000000 | offset) if is_dir else offset)

    rsrc = bytearray()
    rsrc.extend(dir_hdr(2))
    rsrc.extend(dir_entry(3, off_icon_dir, True))
    rsrc.extend(dir_entry(14, off_group_dir, True))
    rsrc.extend(dir_hdr(len(icon_pngs)))
    for i in range(len(icon_pngs)):
        rsrc.extend(dir_entry(i + 1, off_icon_lang_dirs[i], True))
    rsrc.extend(dir_hdr(1))
    rsrc.extend(dir_entry(1, off_group_lang_dir, True))
    for i in range(len(icon_pngs)):
        rsrc.extend(dir_hdr(1))
        rsrc.extend(dir_entry(0x0409, off_icon_data_entries[i], False))
    rsrc.extend(dir_hdr(1))
    rsrc.extend(dir_entry(0x0409, off_group_data_entry, False))

    relocs = []
    for i, (_, data) in enumerate(icon_pngs):
        relocs.append((len(rsrc), 0, 3))
        rsrc.extend(struct.pack("<IIII", icon_payload_offs[i], len(data), 0, 0))
    relocs.append((len(rsrc), 0, 3))
    rsrc.extend(struct.pack("<IIII", group_payload_off, len(grp), 0, 0))
    assert len(rsrc) == cur
    rsrc.extend(payload_buf)

    reloc_buf = bytearray()
    for va, sym_idx, rtype in relocs:
        reloc_buf.extend(struct.pack("<IIH", va, sym_idx, rtype))

    ptr_raw = 60
    ptr_reloc = ptr_raw + len(rsrc)
    ptr_symtab = ptr_reloc + len(reloc_buf)
    coff_hdr = struct.pack("<HHIIIHH", 0x8664, 1, 0, ptr_symtab, 1, 0, 0)
    sec_hdr = struct.pack("<8sIIIIIIHHI", b".rsrc\x00\x00\x00", 0, 0, len(rsrc), ptr_raw, ptr_reloc, 0, len(relocs), 0, 0x40000040)
    sym = struct.pack("<8sIhHBB", b".rsrc\x00\x00\x00", 0, 1, 0, 3, 0)
    strtab = struct.pack("<I", 4)
    return coff_hdr + sec_hdr + bytes(rsrc) + bytes(reloc_buf) + sym + strtab


def main() -> None:
    src = Path(sys.argv[1])
    im = Image.open(src).convert("RGB")
    tile = im.crop((164, 168, 856, 860)).resize((1024, 1024), Image.Resampling.LANCZOS)
    master = tile.convert("RGBA")
    master.putalpha(make_squircle_mask(1024, 0.22))

    ui_dir = ROOT / "internal/client/ui"
    assets_dir = ROOT / "assets"
    win_dir = ROOT / "cmd/pulsedesk"
    ui_dir.mkdir(parents=True, exist_ok=True)
    assets_dir.mkdir(parents=True, exist_ok=True)
    win_dir.mkdir(parents=True, exist_ok=True)

    master.resize((192, 192), Image.Resampling.LANCZOS).save(ui_dir / "icon-192.png", optimize=True)
    master.resize((256, 256), Image.Resampling.LANCZOS).save(assets_dir / "pulsedesk-icon.png", optimize=True)
    (assets_dir / "AppIcon.icns").write_bytes(build_icns(master))
    (win_dir / "rsrc_windows_amd64.syso").write_bytes(build_windows_syso_amd64(master))
    print("PulseDesk icons generated cleanly!")


if __name__ == "__main__":
    main()
