"""Validate the actual bundled icon source, without external imaging libraries."""
from pathlib import Path
import struct
import unittest

ROOT = Path(__file__).resolve().parents[3]


class MacIconTests(unittest.TestCase):
    def test_icns_has_standard_rgba_representations(self):
        data = (ROOT / "macos/Resources/AppIcon.icns").read_bytes()
        self.assertEqual(data[:4], b"icns")
        self.assertEqual(struct.unpack(">I", data[4:8])[0], len(data))
        offset, sizes = 8, set()
        while offset < len(data):
            length = struct.unpack(">I", data[offset+4:offset+8])[0]
            self.assertGreaterEqual(length, 8)
            payload = data[offset+8:offset+length]
            if payload.startswith(b"\x89PNG\r\n\x1a\n"):
                width, height, depth, color = struct.unpack(">IIBB", payload[16:26])
                self.assertEqual(width, height)
                self.assertEqual((depth, color), (8, 6))
                sizes.add(width)
            elif data[offset:offset+4] in (b"ic04", b"ic05"):
                # iconutil uses native lossless ARGB for the 1x small images.
                self.assertEqual(payload[:4], b"ARGB")
                sizes.add(16 if data[offset:offset+4] == b"ic04" else 32)
            offset += length
        self.assertEqual(offset, len(data))
        self.assertTrue({16, 32, 64, 128, 256, 512, 1024}.issubset(sizes))

    def test_approved_vectors_and_color_are_retained(self):
        for name in ("AgentProxy-gateway.svg", "AgentProxy-gateway-16.svg"):
            self.assertIn('fill="#277C99"', (ROOT / "macos/Artwork" / name).read_text())
