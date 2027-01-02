"""Bundle the signed Mac app and the Windows analysis folder after build.sh."""
from pathlib import Path
from zipfile import ZipFile, ZipInfo, ZIP_STORED, ZIP_DEFLATED
import hashlib
import os
import shutil

ROOT = Path(__file__).resolve().parents[1]
VERSION = '1.11.0'
WEIGHTS = {
    'car.onnx': 'c5c2d13e59ae883e6af3b45daea64af4833a4951c92d116ec270d9ddbe998063',
    'v_asm_model.onnx': '00247ede5159dff9a0768c171095711d40f1ee109ac7b5e24adce344fe4ba6f9',
}
TARGETS = {
    'mac': (f'C4-Vault-{VERSION}', 'Mac-arm64', 'C4 Vault.app/Contents/Resources/engine'),
    'windows': (f'C4-Vault-Windows-{VERSION}', 'Windows-x64', 'engine'),
}

def digest(p):
    with p.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()

def filename(target):
    return f'C4-Vault-{VERSION}-{TARGETS[target][1]}.zip'

def make_base(target, destination):
    prefix, _, engine = TARGETS[target]
    build = ROOT/'build'/target
    project = ROOT if target=='mac' else ROOT/'win'
    main = 'C4 Vault.app/Contents/MacOS/C4Vault' if target=='mac' else 'C4Vault-Analysis.exe'
    assert (build/main).is_file()
    with ZipFile(destination, 'w', compression=ZIP_DEFLATED, compresslevel=7) as out:
        def write(p, relative):
            if not p.is_file() or p.is_symlink():
                raise ValueError(f'Unexpected path {p}')
            out.write(p, f'{prefix}/{relative}')
        write(ROOT/'guide.txt','使用說明.txt')
        for p in sorted(project.iterdir()):
            if p.suffix in ('.go','.mod','.html') or p.name in ('uv.json', 'Go-LICENSE.txt'):
                write(p, 'Source/'+p.name)
        if target=='mac':
            write(ROOT/'docs'/'phone-settings.png','手機調速預覽.png')
            write(ROOT/'docs'/'trips.png','手機行程包預覽.png')
            for part in ('Info.plist','_CodeSignature/CodeResources'):
                rel='C4 Vault.app/Contents/'+part
                write(build/rel,rel)
        write(build/main, main)
        for p in sorted((ROOT/'engine').iterdir()):
            if not p.is_file() or p.name in WEIGHTS:
                continue
            if p.suffix not in {'.py','.capnp','.txt'}:
                raise ValueError(p)
            rel=engine+'/'+p.name
            if digest(p)!=digest(build/rel):
                raise ValueError(f'Outdated build: {rel}')
            write(build/rel,rel)
        for name,h in WEIGHTS.items():
            if digest(build/engine/name)!=h:
                raise ValueError(f'Outdated model: {name}')

def assemble(target, base, destination):
    prefix, _, engine = TARGETS[target]
    tmp=destination.with_suffix('.new')
    shutil.copyfile(base,tmp)
    try:
        with ZipFile(tmp,'a') as out:
            for name,h in WEIGHTS.items():
                path=f'{prefix}/{engine}/{name}'
                data=(ROOT/'engine'/name).read_bytes()
                if hashlib.sha256(data).hexdigest()!=h or path in out.namelist():
                    raise ValueError(name)
                meta=ZipInfo(path, (2027,1,2,0,0,0))
                meta.create_system=3
                meta.external_attr=0o100644 << 16
                out.writestr(meta,data,compress_type=ZIP_STORED)
        with ZipFile(tmp) as z:
            if z.testzip() or len(z.namelist())!=len(set(z.namelist())):
                raise ValueError('Damaged archive')
        os.replace(tmp,destination)
    finally:
        tmp.unlink(missing_ok=True)

if __name__=='__main__':
    dest=ROOT/'dist'
    dest.mkdir(exist_ok=True)
    for target in TARGETS:
        base=ROOT/'build'/(filename(target)+'.base')
        make_base(target,base)
        assemble(target,base,dest/filename(target))
    with (dest/'SHA256SUMS').open('w',encoding='utf-8',newline='\n') as f:
        for path in sorted(dest.glob('C4-Vault-*.zip')):
            print(digest(path),path.name,sep='  ',file=f)
