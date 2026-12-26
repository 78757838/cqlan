#!/usr/bin/env python3
"""Pack a fnOS application source directory into an unsigned .fpk.

Usage: pack-fpk.py <stage-dir> <out.fpk>

Produces the same container layout as `fnpack build --nosign`:
  .fpk (gzip tar): app.tgz, cmd/, config/, ICON.PNG, ICON_256.PNG, manifest, wizard/
  app.tgz (gzip tar): contents of <stage>/app plus <stage>/config
Works on Linux / macOS / Windows without fnpack (used by CI and local builds).
"""
import gzip
import io
import os
import sys
import tarfile


def norm(name):
    return name.replace(os.sep, "/")


def add_tree(tar, root, arc_prefix, mode_for):
    entries = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        filenames.sort()
        rel_dir = os.path.relpath(dirpath, root)
        if rel_dir == ".":
            rel_dir = ""
        if rel_dir:
            entries.append((rel_dir, True, os.path.join(dirpath, "")))
        for fn in filenames:
            rel = os.path.join(rel_dir, fn) if rel_dir else fn
            entries.append((rel, False, os.path.join(dirpath, fn)))
    entries.sort(key=lambda e: (e[0].count("/"), e[0]))
    for rel, is_dir, path in entries:
        name = arc_prefix + "/" + norm(rel) if arc_prefix else norm(rel)
        if is_dir:
            ti = tarfile.TarInfo(name)
            ti.type = tarfile.DIRTYPE
            ti.mode = 0o755
            ti.uid = ti.gid = 0
            ti.uname = ti.gname = "root"
            ti.mtime = int(os.path.getmtime(path))
            tar.addfile(ti)
        else:
            with open(path, "rb") as f:
                data = f.read()
            ti = tarfile.TarInfo(name)
            ti.size = len(data)
            ti.mode = mode_for(name, path)
            ti.uid = ti.gid = 0
            ti.uname = ti.gname = "root"
            ti.mtime = int(os.path.getmtime(path))
            tar.addfile(ti, io.BytesIO(data))


def inner_mode(name, path):
    if name.startswith("bin/"):
        return 0o755
    return 0o644


def build_app_tgz(stage):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz", compresslevel=9) as tar:
        appdir = os.path.join(stage, "app")
        if os.path.isdir(appdir):
            add_tree(tar, appdir, "", inner_mode)
        cfgdir = os.path.join(stage, "config")
        if os.path.isdir(cfgdir):
            # fnpack also embeds the package config/ files under config/ in app.tgz
            ti = tarfile.TarInfo("config")
            ti.type = tarfile.DIRTYPE
            ti.mode = 0o755
            ti.uid = ti.gid = 0
            ti.uname = ti.gname = "root"
            ti.mtime = int(os.path.getmtime(os.path.join(cfgdir, "privilege")))
            tar.addfile(ti)
            add_tree(tar, cfgdir, "config", lambda n, p: 0o644)
    return buf.getvalue()


def main():
    if len(sys.argv) != 3:
        print("usage: pack-fpk.py <stage-dir> <out.fpk>", file=sys.stderr)
        return 2
    stage, out = sys.argv[1], sys.argv[2]
    if not os.path.isfile(os.path.join(stage, "manifest")):
        print("stage dir missing manifest: " + stage, file=sys.stderr)
        return 1
    app_tgz = build_app_tgz(stage)

    members = []  # (name, kind, data, mode)
    members.append(("app.tgz", b"", app_tgz, 0o644))
    cmd_dir = os.path.join(stage, "cmd")
    if os.path.isdir(cmd_dir):
        members.append(("cmd", None, None, 0o755))
        for fn in sorted(os.listdir(cmd_dir)):
            p = os.path.join(cmd_dir, fn)
            if os.path.isfile(p):
                members.append(("cmd/" + fn, b"", open(p, "rb").read(), 0o755))
    cfg_dir = os.path.join(stage, "config")
    if os.path.isdir(cfg_dir):
        members.append(("config", None, None, 0o755))
        for fn in sorted(os.listdir(cfg_dir)):
            p = os.path.join(cfg_dir, fn)
            if os.path.isfile(p):
                members.append(("config/" + fn, b"", open(p, "rb").read(), 0o644))
    for icon in ("ICON.PNG", "ICON_256.PNG"):
        p = os.path.join(stage, icon)
        if os.path.isfile(p):
            members.append((icon, b"", open(p, "rb").read(), 0o644))
    for fn in ("manifest",):
        p = os.path.join(stage, fn)
        if os.path.isfile(p):
            members.append((fn, b"", open(p, "rb").read(), 0o644))
    wiz_dir = os.path.join(stage, "wizard")
    if os.path.isdir(wiz_dir):
        members.append(("wizard", None, None, 0o755))
        for fn in sorted(os.listdir(wiz_dir)):
            p = os.path.join(wiz_dir, fn)
            if os.path.isfile(p):
                members.append(("wizard/" + fn, b"", open(p, "rb").read(), 0o644))

    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    tmp = out + ".tmp"
    with open(tmp, "wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", compresslevel=9, fileobj=raw, mtime=0) as gz:
            with tarfile.open(fileobj=gz, mode="w") as tar:
                for name, kind, data, mode in members:
                    ti = tarfile.TarInfo(name)
                    ti.mode = mode
                    ti.uid = ti.gid = 0
                    ti.uname = ti.gname = "root"
                    ti.mtime = int(os.path.getmtime(os.path.join(stage, "manifest")))
                    if kind is None:
                        ti.type = tarfile.DIRTYPE
                        tar.addfile(ti)
                    else:
                        ti.size = len(data)
                        tar.addfile(ti, io.BytesIO(data))
    os.replace(tmp, out)
    print("built %s (%d bytes)" % (out, os.path.getsize(out)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
