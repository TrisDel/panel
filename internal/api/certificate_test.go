package api

import "testing"

/* The certificate as the Panels page shows it (1.130.1; decision 173):
 * the whole fingerprint, and its first 16 digits in fours -- the form the
 * app shows, to be compared by eye. None when the panel serves no TLS. */
func TestTheCertificateRow(t *testing.T) {
	full := "3F:9A:12:C0:77:DE:B4:12:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11"
	row := certificateRow(full)
	if row["sha256"] != full || row["short"] != "3F9A-12C0-77DE-B412" {
		t.Errorf("shown as %v", row)
	}
	if certificateRow("") != nil {
		t.Error("a panel without TLS shows a certificate")
	}
}
