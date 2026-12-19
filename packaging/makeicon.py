"""Compile the original SVG application mark to a multi-resolution ICO file."""
import gi
import struct
from pathlib import Path
gi.require_version('Rsvg', '2.0')
from gi.repository import Rsvg

base = Path(__file__).resolve().parent
mark = (base.parent / "ui/mark.svg").read_text(encoding='utf-8')
sizes = [16, 24, 32, 48, 64, 128, 256]
offset = 6 + 16 * len(sizes)
header = bytearray(struct.pack('<HHH', 0, 1, len(sizes)))
images = bytearray()
for size in sizes:
    svg = f'<svg xmlns="http://www.w3.org/2000/svg" width="{size}" height="{size}" viewBox="0 0 60 60"><rect width="60" height="60" rx="14" fill="#11201f"/><g transform="translate(6 6)">{mark.split(">",1)[1][:-7]}</g></svg>'
    image = Rsvg.Handle.new_from_data(svg.encode()).get_pixbuf()
    png = image.save_to_bufferv('png', [], [])[1]
    header += struct.pack('<BBBBHHII', size % 256, size % 256, 0, 0, 1, 32, len(png), offset)
    images += png
    offset += len(png)
(base / "mark.ico").write_bytes(header + images)
