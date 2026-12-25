import socket, struct, sys

def checksum(data: bytes) -> int:
    if len(data) % 2:
        data += b'\x00'
    s = sum(struct.unpack('!%dH' % (len(data)//2), data))
    while s >> 16:
        s = (s & 0xffff) + (s >> 16)
    return (~s) & 0xffff

def build_ip(src: str, dst: str, payload: bytes, proto=47, ident=0x1234) -> bytes:
    hdr = struct.pack('!BBHHHBBH4s4s', 0x45, 0, 20+len(payload), ident, 0, 64, proto, 0,
                      socket.inet_aton(src), socket.inet_aton(dst))
    csum = checksum(hdr)
    hdr = struct.pack('!BBHHHBBH4s4s', 0x45, 0, 20+len(payload), ident, 0, 64, proto, csum,
                      socket.inet_aton(src), socket.inet_aton(dst))
    return hdr + payload

def local_ip():
    u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        u.connect(('223.5.5.5', 80))
        return u.getsockname()[0]
    finally:
        u.close()

local = local_ip()
print("LOCAL:", local)
try:
    s = socket.socket(socket.AF_INET, socket.SOCK_RAW, 47)
except Exception as e:
    print("raw socket create FAIL:", repr(e)); sys.exit(2)
try:
    s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
    print("IP_HDRINCL set ok")
except Exception as e:
    print("IP_HDRINCL FAIL:", repr(e))
s.settimeout(2.0)
pkt = build_ip(local, local, b'CQLAN-PROBE-LOCAL')
try:
    n = s.sendto(pkt, (local, 0)); print("sendto local ok, bytes:", n)
except Exception as e:
    print("sendto FAIL:", repr(e))
try:
    data, addr = s.recvfrom(65535)
    print("recv OK from", addr, "len", len(data), "proto", data[9] if len(data)>9 else None,
          "payload", data[20:40] if len(data)>20 else b'')
except Exception as e:
    print("recv FAIL:", repr(e))
s.close()
