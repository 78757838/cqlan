#!/usr/bin/env python3
"""Build the opkg .ipk package for the CQ-LAN LuCI app (pure Python, no SDK).

Produces packaging/openwrt/dist/luci-app-cqlan_<VER>_all.ipk, an ar archive with
debian-binary / control.tar.gz / data.tar.gz, installable via LuCI
"System > Software > Upload Package..." on opkg-based OpenWrt releases.

The apk-tools 3 (.apk, v3 ADB) package cannot be produced with a plain tar:
apk-tools 3 only reads the ADB container and checks signatures. Build it with
the official `apk mkpkg` applet:

    sh packaging/openwrt/luci-app-cqlan/mkpkg-apk.sh \
        --apk-bin /path/to/apk --key /path/to/cqlan-apk-sign.key \
        --output packaging/openwrt/dist/luci-app-cqlan-0.10.0-r1.apk

and place dist/cqlan.rsa.pub in the router's /etc/apk/keys/ once.

Usage:
  python packaging/openwrt/build_packages.py [--version VER] [--output FILE]

The package revision (default 0.10.0-r1) can be overridden with --version so
the release workflow can derive it from the git tag, e.g. --version 0.11.0-r1.
"""
import argparse
import gzip
import hashlib
import io
import os
import tarfile

HERE = os.path.dirname(os.path.abspath(__file__))
APP = os.path.join(HERE, "luci-app-cqlan")
DIST = os.path.join(HERE, "dist")
PKG = "luci-app-cqlan"
VER = "0.10.0-r1"
ARCH = "all"
DESC = "CQ-LAN gateway LuCI status and configuration page (Services > CQ-LAN)"

FILES = [
    ("usr/share/luci/menu.d/luci-app-cqlan.json", os.path.join(APP, "menu.d", "luci-app-cqlan.json"), 0o644),
    ("usr/share/rpcd/acl.d/luci-app-cqlan.json", os.path.join(APP, "acl.d", "luci-app-cqlan.json"), 0o644),
    ("www/luci-static/resources/view/cqlan/index.js", os.path.join(APP, "view", "index.js"), 0o644),
]


def tar_bytes(entries):
    """entries: list of (name, bytes|None, mode, is_dir)"""
    buf = io.BytesIO()
    tf = tarfile.open(fileobj=buf, mode="w", format=tarfile.USTAR_FORMAT)
    seen = set()
    for name, data, mode, is_dir in entries:
        parts = name.rstrip("/").split("/")
        for i in range(1, len(parts)):
            d = "/".join(parts[:i]) + "/"
            if d in seen:
                continue
            seen.add(d)
            ti = tarfile.TarInfo(d)
            ti.type = tarfile.DIRTYPE
            ti.mode = 0o755
            ti.uid = ti.gid = 0
            ti.mtime = 0
            ti.uname = ti.gname = "root"
            tf.addfile(ti)
        ti = tarfile.TarInfo(name)
        ti.uid = ti.gid = 0
        ti.mtime = 0
        ti.uname = ti.gname = "root"
        ti.mode = mode
        if is_dir:
            ti.type = tarfile.DIRTYPE
            tf.addfile(ti)
        else:
            ti.size = len(data)
            tf.addfile(ti, io.BytesIO(data))
    tf.close()
    return buf.getvalue()


def gzip_bytes(data):
    buf = io.BytesIO()
    with gzip.GzipFile(fileobj=buf, mode="wb", mtime=0, compresslevel=9) as f:
        f.write(data)
    return buf.getvalue()


def payload():
    return [(remote, open(local, "rb").read(), mode, False) for remote, local, mode in FILES]


def ar_member(name, data):
    hdr = "%-16s%-12d%-6d%-6d%-8s%-10d`\n" % (name + "/", 0, 0, 0, "100644", len(data))
    assert len(hdr) == 60
    return hdr.encode("ascii") + data + (b"\n" if len(data) % 2 else b"")


def build_ipk(output, ver=VER):
    entries = payload()
    data_gz = gzip_bytes(tar_bytes(entries))
    installed = sum(len(d) for _, d, _, isdir in entries if not isdir)
    control = (
        "Package: %s\n"
        "Version: %s\n"
        "Depends: luci-base\n"
        "Section: luci\n"
        "Architecture: %s\n"
        "Installed-Size: %d\n"
        "Description: %s\n" % (PKG, ver, ARCH, installed, DESC)
    ).encode("utf-8")
    control_gz = gzip_bytes(tar_bytes([
        ("./", b"", 0o755, True),
        ("./control", control, 0o644, False),
        ("./postinst", open(os.path.join(APP, "apk-post-install.sh"), "rb").read(), 0o755, False),
        ("./prerm", open(os.path.join(APP, "apk-pre-deinstall.sh"), "rb").read(), 0o755, False),
    ]))
    blob = b"!<arch>\n"
    blob += ar_member("debian-binary", b"2.0\n")
    blob += ar_member("control.tar.gz", control_gz)
    blob += ar_member("data.tar.gz", data_gz)
    with open(output, "wb") as f:
        f.write(blob)
    return blob


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", default=VER)
    ap.add_argument("--output")
    args = ap.parse_args()
    output = args.output or os.path.join(DIST, "%s_%s_%s.ipk" % (PKG, args.version, ARCH))
    os.makedirs(os.path.dirname(os.path.abspath(output)), exist_ok=True)
    blob = build_ipk(output, args.version)
    print("%-70s %7d bytes  sha256=%s" % (
        os.path.basename(output), len(blob), hashlib.sha256(blob).hexdigest()[:16]))
    print("For the apk-tools 3 .apk package use luci-app-cqlan/mkpkg-apk.sh (see --help).")


if __name__ == "__main__":
    main()
