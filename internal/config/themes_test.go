package config

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// mkZip baut ein In-Memory-Zip aus name→inhalt.
func mkZip(t *testing.T, files map[string]string) *zip.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()),
		int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return zr
}

func TestInstallThemeZip(t *testing.T) {
	old := DataDir
	DataDir = t.TempDir()
	defer func() { DataDir = old; ScanThemes() }()

	zr := mkZip(t, map[string]string{
		"Night Elf/theme.css":          "body.nightelf{--bg:#001}",
		"Night Elf/bg.jpg":             "jpg",
		"Night Elf/logo.png":           "png",
		"Night Elf/readme.txt":         "ignored",
		"Night Elf/deep/../escape.txt": "ignored",
		"other/nested/bg.png":          "wird ueberschrieben von bg.jpg?",
	})
	name, err := InstallThemeZip(zr, "x.zip")
	if err != nil {
		t.Fatal(err)
	}
	if name != "night-elf" {
		t.Fatalf("Name = %q, want night-elf", name)
	}
	dir := filepath.Join(ThemesDir(), name)
	for _, f := range []string{"theme.css", "bg.jpg", "logo.png", "bg.png"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s fehlt: %v", f, err)
		}
	}
	// nicht-gewhitelistete Dateien duerfen nicht landen
	if _, err := os.Stat(filepath.Join(dir, "readme.txt")); !os.IsNotExist(err) {
		t.Error("readme.txt sollte nicht installiert werden")
	}
	// nach Scan: Theme registriert, valid, in Namensliste
	ScanThemes()
	if !ValidTheme(name) {
		t.Error("Disk-Theme nicht valid")
	}
	found := false
	for _, n := range ThemeNames() {
		if n == name {
			found = true
		}
	}
	if !found {
		t.Error("Disk-Theme fehlt in ThemeNames")
	}
	if ThemeCSSURL(name) != "/static/themes/night-elf/theme.css" {
		t.Error("ThemeCSSURL falsch")
	}
	if ThemeCSSURL("fel") != "" {
		t.Error("Built-in darf kein Extra-CSS bekommen")
	}
	var c Config
	c.Web.bannerDefault, c.Web.logoDefault = true, true
	b, l := c.ThemeLook(name)
	if b != "/static/themes/night-elf/bg.jpg" {
		t.Errorf("Banner = %q", b)
	}
	if l != "/static/themes/night-elf/logo.png" {
		t.Errorf("Logo = %q", l)
	}
}

func TestInstallThemeZipNoCSS(t *testing.T) {
	old := DataDir
	DataDir = t.TempDir()
	defer func() { DataDir = old; ScanThemes() }()

	zr := mkZip(t, map[string]string{"x/bg.jpg": "jpg"})
	if _, err := InstallThemeZip(zr, "x.zip"); err == nil {
		t.Fatal("Zip ohne theme.css muss fehlschlagen")
	}
	// Name aus Zip-Dateiname, wenn kein Top-Ordner
	zr = mkZip(t, map[string]string{"theme.css": "body.x{--bg:#000}"})
	name, err := InstallThemeZip(zr, "Fancy Theme.zip")
	if err != nil {
		t.Fatal(err)
	}
	if name != "fancy-theme" {
		t.Fatalf("Name = %q, want fancy-theme", name)
	}
}

// TestValidTheme — Regression: lookupTheme liefert (banner, logo, disk, ok);
// ok wurde faelschlich als disk-Flag gelesen → eingebettete Themes galten
// als unbekannt (Config-Fallback "wow", kein Artwork, Cookie-Verwurf).
func TestValidTheme(t *testing.T) {
	old := DataDir
	DataDir = t.TempDir()
	defer func() { DataDir = old; ScanThemes() }()

	for _, emb := range []string{"wow", "fel", "horde", "xmas"} {
		if !ValidTheme(emb) {
			t.Errorf("eingebettetes Theme %q muss valide sein", emb)
		}
	}
	if ValidTheme("gibtsnicht") {
		t.Error("unbekanntes Theme darf nicht valide sein")
	}
	// Disk-Theme registrieren → valide
	zr := mkZip(t, map[string]string{"theme.css": "body.d1{--bg:#000}"})
	if _, err := InstallThemeZip(zr, "d1.zip"); err != nil {
		t.Fatal(err)
	}
	ScanThemes() // wie der Upload-Handler nach dem Install
	if !ValidTheme("d1") {
		t.Error("Disk-Theme muss valide sein")
	}
	if !IsDiskTheme("d1") || IsDiskTheme("fel") {
		t.Error("IsDiskTheme vertauscht disk/embed")
	}
}
