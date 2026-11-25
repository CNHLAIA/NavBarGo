package main

import (
	"archive/zip"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
)

func TestPackagePairingScope(t *testing.T) {
	for _, origin := range []string{"", "https://nav.example.test:8443", "https://nav.example.test:443/"} {
		t.Run(origin, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "extension.zip")
			if err := build("../../extension", output, origin); err != nil {
				t.Fatal(err)
			}
			archive, err := zip.OpenReader(output)
			if err != nil {
				t.Fatal(err)
			}
			defer archive.Close()
			data, err := fs.ReadFile(archive, "manifest.json")
			if err != nil {
				t.Fatal(err)
			}
			var manifest struct {
				Hosts   []string `json:"host_permissions"`
				Scripts []struct {
					Matches []string `json:"matches"`
					Globs   []string `json:"include_globs"`
					JS      []string `json:"js"`
				} `json:"content_scripts"`
			}
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			if origin == "" {
				if len(manifest.Hosts)+len(manifest.Scripts) != 0 {
					t.Fatal("generic package contains a preset origin")
				}
				return
			}
			host := []string{"https://nav.example.test/*"}
			exact := host
			if origin == "https://nav.example.test:8443" {
				exact = []string{origin + "/*"}
			}
			if !slices.Equal(manifest.Hosts, host) || len(manifest.Scripts) != 1 {
				t.Fatal("unexpected pairing permissions")
			}
			script := manifest.Scripts[0]
			if !slices.Equal(script.Matches, host) || !slices.Equal(script.Globs, exact) || !slices.Equal(script.JS, []string{"pairing.js"}) {
				t.Fatal("unexpected content script scope")
			}
		})
	}
}
func TestInvalidPairingOrigin(t *testing.T) {
	for _, origin := range []string{"http://example.test", "https://*.example.test", "https://u:p@example.test", "https://example.test/app", "https://example.test?", "https://example.test:99999", "https://[example.test]", "https://example.test/#fragment"} {
		if _, err := pairedManifest([]byte("{}"), origin); err == nil {
			t.Errorf("accepted %q", origin)
		}
	}
}
