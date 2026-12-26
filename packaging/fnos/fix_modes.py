#!/usr/bin/env python3
"""Fix Unix permission bits lost by fnpack on Windows, keeping tar structure/content."""
import io, sys, tarfile, gzip

src = sys.argv[1]
dst = sys.argv[2]

def fix_inner_apptgz(data: bytes) -> bytes:
    out = io.BytesIO()
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tin, tarfile.open(fileobj=out, mode="w:gz", compresslevel=9) as tout:
        for m in tin.getmembers():
            if m.isdir():
                m.mode = 0o755
            elif m.isfile():
                name = m.name
                if "/bin/" in ("/" + name) or name.startswith("bin/"):
                    m.mode = 0o755
                elif name.endswith("/rawgre.key"):
                    m.mode = 0o600
                else:
                    m.mode = 0o644
            tout.addfile(m, tin.extractfile(m) if m.isfile() else None)
    return out.getvalue()

with tarfile.open(src, mode="r:gz") as tin:
    members = []
    for m in tin.getmembers():
        data = tin.extractfile(m).read() if m.isfile() else None
        if m.isdir():
            m.mode = 0o755
        elif m.isfile():
            if m.name == "app.tgz":
                m.mode = 0o644
            elif m.name.startswith("cmd/"):
                m.mode = 0o755
            else:
                m.mode = 0o644
        members.append((m, data))

with tarfile.open(dst, mode="w:gz", compresslevel=9) as tout:
    for m, data in members:
        if m.name == "app.tgz" and data is not None:
            data = fix_inner_apptgz(data)
            m.size = len(data)
        tout.addfile(m, io.BytesIO(data) if data is not None else None)

print("wrote", dst)
