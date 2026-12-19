#!/usr/bin/env python3
"""Prepare a pinned mpv Windows x64 player using only the Python standard library."""

import argparse
from hashlib import sha256
from pathlib import Path
import shutil
from tempfile import TemporaryDirectory
from urllib.request import urlopen
from zipfile import ZipFile


ARCHIVE = "mpv-v0.42.0-x86_64-w64-mingw32-full.zip"
URL = "https://github.com/mpv-player/mpv/releases/download/v0.42.0/" + ARCHIVE
ARCHIVE_HASH = "c7d4ff6a67dd33659f71d81efa56335fea2213c7522fd67235f3abf0d9ea1dbd"
MEMBERS = {
    "mpv.exe": "dd3e3adb8987bf88fc26d5f7d9cf9b5b096980f86b63698c3b1e2f34c654fe3b",
    "LICENSE.GPL": "edaef632cbb643e4e7a221717a6c441a4c1a7c918e6e4d56debc3d8739b233f6",
}
MPV = "https://raw.githubusercontent.com/mpv-player/mpv/b0841e8c4d156b8403dc1876c4cbd9011eb583f3/"
FFMPEG = "https://raw.githubusercontent.com/FFmpeg/FFmpeg/baa68e68b34e2de912eb7e94342cebd2545f05ed/"
NOTICES = {
    "Copyright": (MPV, "bfe9ee4cceabcb8ecbfadf208d04156f73d801e6a57369a5606bb8341e204a23"),
    "LICENSE.LGPL": (MPV, "72b672113d642cbb8ef5dcc76938db801983c56e50b1400ab930f1a64d6dc8d9"),
    "COPYING.GPLv3": (FFMPEG, "8ceb4b9ee5adedde47b31e975c1d90c73ad27b6b165a1dcd80c7c545eb65b903"),
    "COPYING.LGPLv3": (FFMPEG, "da7eabb7bafdf7d3ae5e9f223aa5bdc1eece45ac569dc21b3b037520b4464768"),
    "LICENSE.md": (FFMPEG, "e6dc72d5665a1ebd6dcc841de59278dad4ca77ecc47b03f1064a55c3e9ea8bb8"),
}


def verify(path, expected):
    digest = sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    if digest.hexdigest() != expected:
        raise SystemExit(f"SHA-256 mismatch for {path} (got {digest.hexdigest()})")


def obtain(path, url, expected, offline):
    if path.exists():
        verify(path, expected)
    else:
        if offline:
            raise SystemExit(f"Missing offline input: {path}")
        with TemporaryDirectory(dir=path.parent) as tmp:
            partial = Path(tmp) / path.name
            with urlopen(url, timeout=90) as response, partial.open("wb") as dest:
                shutil.copyfileobj(response, dest)
            verify(partial, expected)
            partial.replace(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cache", type=Path, default=Path.home() / ".cache" / "qplay-mpv")
    parser.add_argument("--offline", action="store_true", help="Only use verified cached inputs")
    args = parser.parse_args()
    cache = args.cache.expanduser().resolve()
    cache.mkdir(parents=True, exist_ok=True)
    obtain(cache / ARCHIVE, URL, ARCHIVE_HASH, args.offline)
    for name, (base, expected) in NOTICES.items():
        obtain(cache / name, base + name, expected, args.offline)

    output = cache / "player"
    with TemporaryDirectory(dir=cache) as temp:
        stage = Path(temp)
        with ZipFile(cache / ARCHIVE) as archive:
            for name, expected in MEMBERS.items():
                with archive.open(name) as source, (stage / name).open("wb") as dest:
                    shutil.copyfileobj(source, dest)
                verify(stage / name, expected)
        (stage / "mpv.exe").chmod(0o755)
        (stage / "licenses").mkdir()
        for name in NOTICES:
            shutil.copyfile(cache / name, stage / "licenses" / name)
        shutil.copyfile(Path(__file__).with_name("SOURCES.txt"), stage / "SOURCES.txt")
        output.mkdir(exist_ok=True)
        (output / "licenses").mkdir(exist_ok=True)
        for source in stage.rglob("*"):
            if source.is_file():
                source.replace(output / source.relative_to(stage))
    print(f"Verified mpv Windows x64: {output}")


if __name__ == "__main__":
    main()
