"""Assemble the portable Windows app and its source archive without machine data."""
from pathlib import Path
import hashlib
import json
import os
import shutil
import subprocess as sp
import sys
import tempfile
from zipfile import ZipFile, ZIP_DEFLATED

ROOT = Path(__file__).resolve().parents[1]
os.chdir(ROOT)
OUT = ROOT / 'dist'
OUT.mkdir(exist_ok=True)
NAME = 'QPlay-2.0.2-windows-x64'
CACHE = Path.home() / '.cache/qplay-mpv'

def archive(path, entries):
    with ZipFile(path, 'w', compression=ZIP_DEFLATED, compresslevel=6) as z:
        for src, name in entries:
            z.write(src, name)
    with ZipFile(path) as z:
        if z.testzip() is not None:
            raise RuntimeError('Bad ZIP')
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    path.with_suffix('.zip.sha256').write_text(f'{digest}  {path.name}\n')
    print(path.name, path.stat().st_size, digest)

def collect(directory):
    return sorted(p for p in directory.rglob('*') if p.is_file() and '__pycache__' not in p.parts)

def notice(module, source, output):
    folder = Path(json.loads(sp.check_output(['go','list','-m','-json',module]))['Dir'])
    shutil.copyfile(folder / source, output)

def build():
    sp.run(['go','mod','verify'], check=True)
    sp.run([sys.executable,'packaging/mpv/prepare.py',*sys.argv[1:]],check=True)
    rc=shutil.which('x86_64-w64-mingw32-windres') or shutil.which('windres')
    if not rc:
        raise RuntimeError('MinGW windres required')
    pre=shutil.which('x86_64-w64-mingw32-cpp-posix')
    sp.run([rc,*(['--preprocessor='+pre] if pre else []),'-i','version.rc','-O','coff','-o','../resources_windows_amd64.syso'],cwd='packaging',check=True)
    with tempfile.TemporaryDirectory(dir=OUT) as tmp:
        app=Path(tmp)/'QPlay'
        app.mkdir()
        sp.run(['go','build','-trimpath','-buildvcs=false','-ldflags=-s -w -H windowsgui','-o',str(app/'QPlay.exe'),'.'],check=True,env={**os.environ,'GOOS':'windows','GOARCH':'amd64','CGO_ENABLED':'0','GOAMD64':'v1'})
        from importlib.util import spec_from_file_location, module_from_spec
        spec=spec_from_file_location('engine','packaging/mpv/prepare.py')
        mod=module_from_spec(spec)
        spec.loader.exec_module(mod)
        for file in ['mpv.exe','LICENSE.GPL','SOURCES.txt',*['licenses/'+f for f in mod.NOTICES]]:
            dest=app/'player'/file
            dest.parent.mkdir(parents=True,exist_ok=True)
            shutil.copy2(CACHE/'player'/file,dest)
        shutil.copyfile('packaging/qplay.lua',app/'player'/'qplay.lua')
        docs=app/'licenses'
        docs.mkdir()
        for m,s,d in [
            ('github.com/jchv/go-webview2','LICENSE','go-webview2'),
            ('github.com/jchv/go-webview2','webviewloader/sdk/LICENSE.txt','WebView2Loader'),
            ('github.com/jchv/go-winloader','LICENSE.md','go-winloader'),
            ('github.com/skip2/go-qrcode','LICENSE','go-qrcode'),
            ('golang.org/x/sys','LICENSE','x-sys')]:
            notice(m,s,docs/(d+'.txt'))
        shutil.copyfile(Path(sp.check_output(['go','env','GOROOT'],text=True).strip())/'LICENSE',docs/'Go.txt')
        (app/'使用说明.txt').write_bytes(Path('packaging/usage.txt').read_text().replace('\n','\r\n').encode('utf-8-sig'))
        archive(OUT/(NAME+'.zip'),[(x,x.relative_to(tmp)) for x in collect(app)])
    sources=[Path(x) for x in ['go.mod','go.sum','README.md','.gitignore']]
    sources+=sorted(Path('.').glob('*.go'))
    for directory in ['ui','internal','packaging']:
        sources+=collect(Path(directory))
    archive(OUT/'QPlay-2.0.2-source.zip',[(p,Path('quark-original-player')/p) for p in sources])

if __name__=='__main__':
    build()
