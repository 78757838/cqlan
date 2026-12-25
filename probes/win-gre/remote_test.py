import socket, struct, sys, time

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
    hdr = struct.pack('!BBHHHBBH4s4s', 0x45, 0, 20+len(payload), ident, 0, 64, proto, checksum(hdr),
                      socket.inet_aton(src), socket.inet_aton(dst))
    return hdr + payload

u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.connect(('223.5.5.5', 80)); local = u.getsockname()[0]; u.close()
target = sys.argv[1] if len(sys.argv) > 1 else '192.168.88.61'
print("LOCAL", local, "-> TARGET", target)
s = socket.socket(socket.AF_INET, socket.SOCK_RAW, 47)
s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
s.settimeout(0.5)
tag = ("CQLAN-PROBE-%d" % int(time.time())).encode()
pkt = build_ip(local, target, tag)
try:
    n = s.sendto(pkt, (target, 0)); print("sent", n, "bytes, payload", tag)
except Exception as e:
    print("sendto FAIL:", repr(e)); sys.exit(2)
deadline = time.time() + 6
echoes, seen = 0, 0
while time.time() < deadline:
    try:
        data, addr = s.recvfrom(65535)
    except socket.timeout:
        continue
    if len(data) < 20 or data[9] != 47: continue
    seen += 1
    ihl = (data[0] & 0x0f) * 4
    payload = data[ihl:]
    src = socket.inet_ntoa(data[12:16]); dst = socket.inet_ntoa(data[16:20])
    print("recv proto47", src, "->", dst, "payload", payload[:48])
    if payload.startswith(b"CQLAN-PROBE-ECHO"):
        echoes += 1
        print("ECHO MATCH len", len(payload))
        break
print("RESULT echoes=%d seen_proto47=%d" % (echoes, seen))
s.close()
