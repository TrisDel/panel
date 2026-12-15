# Checking internal/qr against other encoders

Not part of `make check`: it needs Python packages the build does not.
Run when internal/qr changes (1.145.0 did, and matched both, 450 of 450).

    pip install qrcode qrcodegen zxing-cpp pillow
    QR_DUMP=/tmp/ours.json go test ./internal/qr -run TestDump
    python3 scripts/qr-reference/nayuki.py  /tmp/ours.json   # Nayuki's qrcodegen: every module, the mask it chose, the version
    python3 scripts/qr-reference/compare.py /tmp/ours.json   # python-qrcode for each forced mask; and zxing-cpp decodes each picture

`TestDump` writes each text of `dumpTexts()` with every mask forced and
with the mask chosen by the encoder's own penalty rule. qr_test.go keeps
SHA-256 fingerprints of the results (versions 1-13 and 32), so a change
that moves a single module fails `go test` without these scripts.
