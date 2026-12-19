"""Build the per-user x64 installer from the checksummed portable ZIP."""
from pathlib import Path, PurePosixPath
import hashlib
import os
import re
import shutil
import struct
import subprocess
import tempfile
import zipfile

HERE = Path(__file__).resolve().parent
DIST = HERE.parent / 'dist'


def digest(path):
    h = hashlib.sha256()
    with path.open('rb') as f:
        for block in iter(lambda: f.read(1024 * 1024), b''):
            h.update(block)
    return h.hexdigest()


def check_x64(path):
    with path.open('rb') as f:
        if f.read(2) != b'MZ':
            raise ValueError(f'Not a PE file: {path.name}')
        f.seek(0x3c)
        f.seek(struct.unpack('<I', f.read(4))[0])
        if f.read(6) != b'PE\0\0\x64\x86':
            raise ValueError(f'Not Windows x64: {path.name}')


def stage(archive, work):
    expected = archive.with_suffix('.zip.sha256').read_text().split()
    if expected != [digest(archive), archive.name]:
        raise ValueError('Portable ZIP checksum mismatch')
    files, dirs = set(), set()
    total = 0
    with zipfile.ZipFile(archive) as z:
        for entry in z.infolist():
            name = entry.filename
            path = PurePosixPath(name)
            # Names are also compiled as NSIS quoted strings.
            if (not name.startswith('QPlay/') or str(path) != name or entry.is_dir()
                    or not all(re.fullmatch(r'[\w.-]+', p) and not p.endswith('.')
                               for p in path.parts)):
                raise ValueError(f'Unexpected ZIP entry: {name!r}')
            rel = path.relative_to('QPlay')
            if rel.name.lower() == 'uninstall.exe' or rel in files:
                raise ValueError(f'Conflicting ZIP entry: {name!r}')
            files.add(rel)
            dirs.update(p for p in rel.parents if p.parts)
            z.extract(entry, work)
            total += entry.file_size
    if len(set(str(p).casefold() for p in files)) != len(files):
        raise ValueError('Duplicate Windows path')
    for required in ['QPlay.exe', '使用说明.txt', 'player/mpv.exe', 'player/qplay.lua',
                     'licenses/Go.txt', 'player/LICENSE.GPL', 'player/SOURCES.txt',
                     'player/licenses/COPYING.GPLv3']:
        if PurePosixPath(required) not in files:
            raise ValueError(f'Missing payload file: {required}')
    for name in ['QPlay.exe', 'player/mpv.exe']:
        check_x64(work / 'QPlay' / name)
    # The same manifest drives preflight and uninstall. Never recursively
    # delete an installed directory, which may contain the user's files.
    with (work / 'payload.nsh').open('w', encoding='utf-8-sig') as f:
        for group, paths in [('Files', sorted(files)), ('Dirs', sorted(dirs, reverse=True))]:
            print('!macro Payload' + group + ' Action', file=f)
            for path in paths:
                print('  !insertmacro ${Action} "' + str(path).replace('/', '\\') + '"', file=f)
            print('!macroend', file=f)
    print(f'Verified {len(files)} files from {archive.name}', flush=True)
    return (total + 1023) // 1024


def build():
    version_info = (HERE / 'version.rc').read_text()
    version = '.'.join(re.search(r'(?m)^FILEVERSION (\d+),(\d+),(\d+),0$', version_info).groups())
    archive = DIST / f'QPlay-{version}-windows-x64.zip'
    output = DIST / f'QPlay-{version}-setup-x64.exe'
    with tempfile.TemporaryDirectory(dir=DIST) as tmp:
        work = Path(tmp)
        size = stage(archive, work)
        for name in ['installer.nsi', 'mark.ico']:
            shutil.copyfile(HERE / name, work / name)
        opt = '/' if os.name == 'nt' else '-'
        subprocess.run(['makensis', opt + 'NOCONFIG', opt + 'WX', opt + 'V3',
                        opt + 'INPUTCHARSET', 'UTF8', opt + 'DVERSION=' + version,
                        opt + 'DSIZE_KB=' + str(size), 'installer.nsi'], cwd=work, check=True)
        setup = work / output.name
        check_x64(setup)
        checksum = digest(setup)
        sha = setup.with_suffix('.exe.sha256')
        sha.write_text(f'{checksum}  {setup.name}\n', encoding='ascii')
        setup.replace(output)
        sha.replace(DIST / sha.name)
        print(output.name, output.stat().st_size, checksum)


if __name__ == '__main__':
    build()
