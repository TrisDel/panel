import json, sys, qrcode, zxingcpp
from qrcode.util import QRData, MODE_8BIT_BYTE
from PIL import Image
ours = json.load(open(sys.argv[1]))
bad = 0; decoded = 0; same = 0; chosen_same = 0; n = 0
for e in ours:
    text, mask, rows = e["text"], e["mask"], e["rows"]
    data = QRData(text.encode('utf-8'), mode=MODE_8BIT_BYTE)
    if mask >= 0:
        q = qrcode.QRCode(error_correction=qrcode.constants.ERROR_CORRECT_M, border=0, mask_pattern=mask)
        q.add_data(data); q.make(fit=True)
        ref = [''.join('1' if c else '0' for c in r) for r in q.get_matrix()]
        n += 1
        if ref == rows: same += 1
        else:
            bad += 1; print("DIFFER", repr(text[:20]), "mask", mask, "versions", e["version"], q.version, len(ref), len(rows))
    # decode our picture
    size = len(rows); scale = 6; img = Image.new('L', ((size+8)*scale,)*2, 255)
    px = img.load()
    for y, r in enumerate(rows):
        for x, ch in enumerate(r):
            if ch == '1':
                for dy in range(scale):
                    for dx in range(scale):
                        px[(x+4)*scale+dx, (y+4)*scale+dy] = 0
    res = zxingcpp.read_barcodes(img)
    if len(res) == 1 and res[0].text == text: decoded += 1
    else: bad += 1; print("NOT DECODED", repr(text[:20]), mask, [r.text[:20] for r in res])
print(f"same as qrcode: {same}/{n}; decoded: {decoded}/{len(ours)}; problems: {bad}")
