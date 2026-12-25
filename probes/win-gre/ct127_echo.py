import socket, struct, sys, time, select
def csum(d):
    if len(d)%2: d+=b'\0'
    s=sum(struct.unpack('!%dH'%(len(d)//2), d))
    while s>>16: s=(s&0xffff)+(s>>16)
    return (~s)&0xffff
s=socket.socket(socket.AF_INET, socket.SOCK_RAW, 47)
s.setsockopt(socket.IPPROTO_IP, socket.IP_HDRINCL, 1)
print("echo listening proto47", flush=True)
while True:
    data, addr = s.recvfrom(65535)
    if len(data)<20: continue
    ihl=(data[0]&0x0f)*4
    if data[9]!=47 or ihl<20 or len(data)<ihl: continue
    payload=data[ihl:]
    if not payload.startswith(b"CQLAN-PROBE"): continue
    src=data[12:16]; dst=data[16:20]
    print("got probe from", socket.inet_ntoa(src), "->", socket.inet_ntoa(dst), "len", len(payload), flush=True)
    if payload.startswith(b"CQLAN-PROBE-ECHO"): continue
    rp=b"CQLAN-PROBE-ECHO:"+payload
    hdr=struct.pack('!BBHHHBBH4s4s',0x45,0,20+len(rp),0x4242,0,64,47,0,src,dst)  # placeholder
    # build reply: src=dst(orig local dst), dst=src(orig src)
    hdr=struct.pack('!BBHHHBBH4s4s',0x45,0,20+len(rp),0x4242,0,64,47,0,dst,src)
    cs=csum(hdr)
    hdr=struct.pack('!BBHHHBBH4s4s',0x45,0,20+len(rp),0x4242,0,64,47,cs,dst,src)
    try:
        s.sendto(hdr+rp,(socket.inet_ntoa(src),0))
        print("echo sent to", socket.inet_ntoa(src), flush=True)
    except Exception as e:
        print("send err", repr(e), flush=True)
