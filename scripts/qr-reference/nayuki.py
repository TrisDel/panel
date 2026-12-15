import json, sys
from qrcodegen import QrCode, QrSegment
ours = json.load(open(sys.argv[1]))
same = n = 0
for e in ours:
    segs = [QrSegment.make_bytes(e["text"].encode())]
    q = QrCode.encode_segments(segs, QrCode.Ecc.MEDIUM, 1, 40, e["mask"], False)
    ref = [''.join('1' if q.get_module(x, y) else '0' for x in range(q.get_size())) for y in range(q.get_size())]
    n += 1
    if ref == e["rows"] and q.get_mask() == e["chosen"] and q.get_version() == e["version"]: same += 1
    else: print("DIFFER", repr(e["text"][:24]), "mask", e["mask"], "ours v", e["version"], "m", e["chosen"], "ref v", q.get_version(), "m", q.get_mask())
print(f"same as Nayuki's (mask chosen too): {same}/{n}")
