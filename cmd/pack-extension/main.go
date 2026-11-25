package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func main() {
	origin := flag.String("pairing-origin", "", "HTTPS origin for browser pairing")
	flag.Parse()
	if err := build("extension", "dist/web/navbargo-extension.zip", *origin); err != nil {
		log.Fatal(err)
	}
}

func build(source, destination, origin string) error {
	manifest, err := os.ReadFile(filepath.Join(source, "manifest.json"))
	if err != nil {
		return err
	}
	if origin != "" {
		manifest, err = pairedManifest(manifest, origin)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return err
	}
	files, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(destination), "extension-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	archive := zip.NewWriter(out)
	copyErr := addFiles(archive, source, files, manifest)
	if err := errors.Join(copyErr, archive.Close(), out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), destination)
}

func addFiles(archive *zip.Writer, source string, files []os.DirEntry, manifest []byte) error {
	for _, entry := range files {
		if !entry.Type().IsRegular() {
			continue
		}
		to, err := archive.Create(entry.Name())
		if err != nil {
			return err
		}
		if entry.Name() == "manifest.json" {
			if _, err := to.Write(manifest); err != nil {
				return err
			}
			continue
		}
		from, err := os.Open(filepath.Join(source, entry.Name()))
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(to, from)
		if err := errors.Join(copyErr, from.Close()); err != nil {
			return err
		}
	}
	return nil
}

var dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func pairedManifest(source []byte, origin string) ([]byte, error) {
	invalid := errors.New("pairing origin must be an HTTPS origin with a literal hostname and optional port")
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || strings.ContainsAny(origin, "%?#") || strings.HasSuffix(u.Host, ":") {
		return nil, invalid
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else {
		if strings.ContainsAny(u.Host, "[]") || len(host) > 253 {
			return nil, invalid
		}
		for _, label := range strings.Split(host, ".") {
			if !dnsLabel.MatchString(label) {
				return nil, invalid
			}
		}
	}
	base := "https://" + host
	exact := base
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, invalid
		}
		if n != 443 {
			exact += ":" + strconv.FormatUint(n, 10)
		}
	}
	var manifest map[string]any
	if err := json.Unmarshal(source, &manifest); err != nil {
		return nil, err
	}
	sites := []string{base + "/*"}
	manifest["host_permissions"] = sites
	manifest["content_scripts"] = []map[string][]string{{
		"matches": sites, "include_globs": {exact + "/*"}, "js": {"pairing.js"},
	}}
	return json.MarshalIndent(manifest, "", "  ")
}
