package query

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestHostKeyFingerprintPaddingIsCanonicalized(t *testing.T) {
	pubKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		t.Fatal(err)
	}
	fp := hostKeyFingerprintSHA256(pub)
	if !strings.HasPrefix(fp, "SHA256:") {
		t.Fatalf("Fingerprint ohne SHA256-Praefix: %q", fp)
	}
	// SHA256 ist 32 Bytes lang — Base64 endet daher immer mit einem
	// Padding-Zeichen. ssh-keygen/ssh-keyscan zeigen denselben Wert
	// ohne dieses "=" an; beide Formen muessen zum selben Pin passen.
	if !strings.HasSuffix(fp, "=") {
		t.Fatalf("Testvoraussetzung ungueltig: %q hat kein Base64-Padding", fp)
	}
	unpadded := strings.TrimSuffix(fp, "=")
	if !hostKeyEqualSHA256(fp, unpadded) {
		t.Errorf("gepaddeter Fingerprint %q matcht ungepaddeten Pin %q nicht", fp, unpadded)
	}
	if !hostKeyEqualSHA256(unpadded, fp) {
		t.Errorf("ungepaddeter Fingerprint %q matcht gepaddeten Pin %q nicht", unpadded, fp)
	}
	if !hostKeyEqualSHA256("  "+unpadded+"\n", fp) {
		t.Error("Whitespace um den konfigurierten Fingerprint muss ignoriert werden")
	}
	if hostKeyEqualSHA256(fp, "SHA256:AAAA") {
		t.Error("falscher Fingerprint darf nicht matchen")
	}
}

// dispatchNotify muss |-separierte Multi-Row-Notifies als je einen
// Aufruf pro Row ausliefern — vorher ging alles ausser Row 1
// verloren und deren letztes Feld war verstuemmelt (Raid-Join-
// Bursts haetten den Detektor blind gemacht).
func TestDispatchNotifyMultiRow(t *testing.T) {
	c := &Client{}
	got := make(chan map[string]string, 4)
	c.NotifyFunc = func(_ string, props map[string]string) { got <- props }
	c.dispatchNotify("notifyclientmoved clid=1 ctid=5|clid=2 ctid=5")
	seen := map[string]string{}
	for i := 0; i < 2; i++ {
		select {
		case p := <-got:
			seen[p["clid"]] = p["ctid"]
		case <-time.After(2 * time.Second):
			t.Fatalf("row %d fehlt — Notify-Dispatch verschluckt", i)
		}
	}
	if seen["1"] != "5" || seen["2"] != "5" {
		t.Fatalf("rows = %v, wollte clid 1+2 mit ctid=5", seen)
	}
}

// Einzel-Row-Notify ohne Props (Name-only) liefert eine leere Map.
func TestDispatchNotifyNoProps(t *testing.T) {
	c := &Client{}
	got := make(chan map[string]string, 1)
	c.NotifyFunc = func(_ string, props map[string]string) { got <- props }
	c.dispatchNotify("notifyclientupdated")
	select {
	case p := <-got:
		if len(p) != 0 {
			t.Fatalf("props = %v, wollte leer", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("kein Dispatch")
	}
}
