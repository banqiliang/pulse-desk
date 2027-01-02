#!/usr/bin/env python3
"""Generate compact binary Mainland China (APNIC CN) IPv4 and IPv6 lookup tables."""
import ipaddress
import struct
import sys
import urllib.request
from pathlib import Path

APNIC_URL = "https://ftp.apnic.net/stats/apnic/delegated-apnic-latest"
ROOT = Path(__file__).resolve().parent.parent
OUT_DIR = ROOT / "internal" / "protocol"


def load_apnic_lines(src_path: str | None) -> list[str]:
    if src_path and Path(src_path).exists():
        return Path(src_path).read_text(encoding="utf-8", errors="replace").splitlines()
    with urllib.request.urlopen(APNIC_URL, timeout=30) as resp:
        return resp.read().decode("utf-8", errors="replace").splitlines()


def merge_intervals(intervals: list[tuple[int, int]]) -> list[tuple[int, int]]:
    if not intervals:
        return []
    intervals.sort()
    merged = [intervals[0]]
    for s, e in intervals[1:]:
        ps, pe = merged[-1]
        if s <= pe + 1:
            merged[-1] = (ps, max(pe, e))
        else:
            merged.append((s, e))
    return merged


def main() -> None:
    src = sys.argv[1] if len(sys.argv) > 1 else "/tmp/apnic.txt"
    lines = load_apnic_lines(src)

    v4_raw: list[tuple[int, int]] = []
    v6_raw: list[tuple[int, int]] = []

    for line in lines:
        if not line.startswith("apnic|CN|"):
            continue
        parts = line.strip().split("|")
        if len(parts) < 5:
            continue
        proto, start_str, val_str = parts[2], parts[3], parts[4]
        if proto == "ipv4":
            start = int(ipaddress.IPv4Address(start_str))
            count = int(val_str)
            v4_raw.append((start, start + count - 1))
        elif proto == "ipv6":
            prefix_len = int(val_str)
            net = ipaddress.IPv6Network(f"{start_str}/{prefix_len}", strict=False)
            hi_start = int(net.network_address) >> 64
            hi_end = int(net.broadcast_address) >> 64
            v6_raw.append((hi_start, hi_end))

    v4_merged = merge_intervals(v4_raw)
    v6_merged = merge_intervals(v6_raw)

    OUT_DIR.mkdir(parents=True, exist_ok=True)
    v4_buf = bytearray()
    for s, e in v4_merged:
        v4_buf.extend(struct.pack(">II", s, e))
    (OUT_DIR / "cn_ipv4.bin").write_bytes(bytes(v4_buf))

    v6_buf = bytearray()
    for s, e in v6_merged:
        v6_buf.extend(struct.pack(">QQ", s, e))
    (OUT_DIR / "cn_ipv6.bin").write_bytes(bytes(v6_buf))

    print(
        f"Generated CN GeoIP tables: IPv4={len(v4_merged)} ranges ({len(v4_buf)} B), "
        f"IPv6={len(v6_merged)} ranges ({len(v6_buf)} B)"
    )


if __name__ == "__main__":
    main()
